package middleware

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/volcasset"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const (
	testVolcAssetRegion  = "cn-beijing"
	testVolcAssetVersion = "2026-01-12"
)

func setupVolcAssetAuthTest(t *testing.T) *model.Token {
	t.Helper()
	gin.SetMode(gin.TestMode)
	require.NoError(t, i18n.Init())
	previousDB := model.DB
	previousRedis := common.RedisEnabled
	previousDatabaseType := common.MainDatabaseType()
	previousLogDatabaseType := common.LogDatabaseType()
	previousSQLitePath := common.SQLitePath
	previousMasterNode := common.IsMasterNode
	common.SQLitePath = t.TempDir() + "/volc-asset-auth.db"
	common.RedisEnabled = false
	common.IsMasterNode = false
	t.Setenv("SQL_DSN", "")
	bootstrapDB, err := gorm.Open(sqlite.Open(common.SQLitePath), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, bootstrapDB.AutoMigrate(&model.Option{}))
	bootstrapSQLDB, err := bootstrapDB.DB()
	require.NoError(t, err)
	require.NoError(t, bootstrapSQLDB.Close())
	require.NoError(t, model.InitDB())
	db := model.DB
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}))
	t.Cleanup(func() {
		sqlDB, closeErr := db.DB()
		require.NoError(t, closeErr)
		require.NoError(t, sqlDB.Close())
		model.DB = previousDB
		common.RedisEnabled = previousRedis
		common.SetDatabaseTypes(previousDatabaseType, previousLogDatabaseType)
		common.SQLitePath = previousSQLitePath
		common.IsMasterNode = previousMasterNode
	})

	require.NoError(t, db.Create(&model.User{
		Id: 4101, Username: "volc-asset-user", Role: common.RoleCommonUser,
		Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1,
	}).Error)
	accessKey := model.VolcAccessKeyPrefix + "test-access-key"
	secretKey := "test-secret-key"
	token := &model.Token{
		Id: 4101, UserId: 4101, Key: "ordinaryapikey", Name: "volc asset",
		VolcAccessKey: &accessKey, VolcSecretKey: &secretKey,
		Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true,
	}
	require.NoError(t, db.Create(token).Error)
	return token
}

func signedVolcAssetRequest(t *testing.T, accessKey, secretKey, target string, body []byte) *http.Request {
	t.Helper()
	return signedVolcAssetRequestWithProfile(t, accessKey, secretKey, "dramart", testVolcAssetVersion, target, body)
}

func signedVolcAssetRequestWithProfile(t *testing.T, accessKey, secretKey, service, version, target string, body []byte) *http.Request {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	require.NoError(t, volcasset.SignRequest(request, body, volcasset.SignConfig{
		AccessKey: accessKey, SecretKey: secretKey, Region: testVolcAssetRegion,
		Service: service, Version: version, Now: time.Now().UTC(),
	}))
	return request
}

func TestVolcAssetTokenAuthRequiresSignature(t *testing.T) {
	setupVolcAssetAuthTest(t)
	downstreamCalls := 0
	engine := gin.New()
	engine.POST("/", VolcAssetTokenAuth(), func(c *gin.Context) {
		downstreamCalls++
		c.Status(http.StatusNoContent)
	})
	request := httptest.NewRequest(http.MethodPost, "/?Action=ArkCreateAsset&Version=2026-01-12", bytes.NewReader([]byte(`{"Name":"asset"}`)))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"InvalidCredential"`)
	assert.Zero(t, downstreamCalls)
}

func TestVolcAssetTokenAuthSetsBearerEquivalentContext(t *testing.T) {
	token := setupVolcAssetAuthTest(t)
	downstreamCalls := 0
	engine := gin.New()
	engine.POST("/", VolcAssetTokenAuth(), func(c *gin.Context) {
		downstreamCalls++
		assert.Equal(t, token.UserId, c.GetInt("id"))
		assert.Equal(t, token.Id, c.GetInt("token_id"))
		assert.Equal(t, token.Key, c.GetString("token_key"))
		assert.Equal(t, "default", common.GetContextKeyString(c, constant.ContextKeyUsingGroup))
		assert.False(t, common.GetContextKeyBool(c, constant.ContextKeyTokenModelLimitEnabled))
		c.Status(http.StatusNoContent)
	})
	body := []byte(`{"Name":"asset"}`)
	request := signedVolcAssetRequest(t, *token.VolcAccessKey, *token.VolcSecretKey, "/?Action=ArkCreateAsset&Version=2026-01-12", body)
	response := httptest.NewRecorder()

	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
	assert.Equal(t, 1, downstreamCalls)
}

func TestVolcAssetTokenAuthEnforcesTokenIPRestrictions(t *testing.T) {
	token := setupVolcAssetAuthTest(t)
	allowIPs := "10.0.0.0/8"
	require.NoError(t, model.DB.Model(token).Update("allow_ips", &allowIPs).Error)
	downstreamCalls := 0
	engine := gin.New()
	engine.POST("/", VolcAssetTokenAuth(), func(c *gin.Context) {
		downstreamCalls++
		c.Status(http.StatusNoContent)
	})
	body := []byte(`{"Name":"asset"}`)
	request := signedVolcAssetRequest(t, *token.VolcAccessKey, *token.VolcSecretKey, "/?Action=ArkCreateAsset&Version=2026-01-12", body)
	response := httptest.NewRecorder()

	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
	assert.Zero(t, downstreamCalls)
}

func TestVolcAssetTokenAuthEnforcesTokenGroupRestrictions(t *testing.T) {
	token := setupVolcAssetAuthTest(t)
	require.NoError(t, model.DB.Model(token).Update("group", "not-user-usable").Error)
	downstreamCalls := 0
	engine := gin.New()
	engine.POST("/", VolcAssetTokenAuth(), func(c *gin.Context) {
		downstreamCalls++
		c.Status(http.StatusNoContent)
	})
	body := []byte(`{"Name":"asset"}`)
	request := signedVolcAssetRequest(t, *token.VolcAccessKey, *token.VolcSecretKey, "/?Action=ArkCreateAsset&Version=2026-01-12", body)
	response := httptest.NewRecorder()

	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
	assert.Zero(t, downstreamCalls)
}

func TestVolcAssetTokenAuthRejectsDisabledUser(t *testing.T) {
	token := setupVolcAssetAuthTest(t)
	require.NoError(t, model.DB.Model(&model.User{}).Where("id = ?", token.UserId).Update("status", common.UserStatusDisabled).Error)
	downstreamCalls := 0
	engine := gin.New()
	engine.POST("/", VolcAssetTokenAuth(), func(c *gin.Context) {
		downstreamCalls++
		c.Status(http.StatusNoContent)
	})
	body := []byte(`{"Name":"asset"}`)
	request := signedVolcAssetRequest(t, *token.VolcAccessKey, *token.VolcSecretKey, "/?Action=ArkCreateAsset&Version=2026-01-12", body)
	response := httptest.NewRecorder()

	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
	assert.Zero(t, downstreamCalls)
}

func TestVolcAssetTokenAuthRejectsDisabledToken(t *testing.T) {
	token := setupVolcAssetAuthTest(t)
	require.NoError(t, model.DB.Model(token).Update("status", common.TokenStatusDisabled).Error)
	downstreamCalls := 0
	engine := gin.New()
	engine.POST("/", VolcAssetTokenAuth(), func(c *gin.Context) {
		downstreamCalls++
		c.Status(http.StatusNoContent)
	})
	body := []byte(`{"Name":"asset"}`)
	request := signedVolcAssetRequest(t, *token.VolcAccessKey, *token.VolcSecretKey, "/?Action=ArkCreateAsset&Version=2026-01-12", body)
	response := httptest.NewRecorder()

	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusUnauthorized, response.Code, response.Body.String())
	assert.Zero(t, downstreamCalls)
}

func TestVolcAssetTokenAuthRejectsWrongSecret(t *testing.T) {
	token := setupVolcAssetAuthTest(t)
	downstreamCalls := 0
	engine := gin.New()
	engine.POST("/", VolcAssetTokenAuth(), func(c *gin.Context) {
		downstreamCalls++
		c.Status(http.StatusNoContent)
	})
	body := []byte(`{"Name":"asset"}`)
	request := signedVolcAssetRequest(t, *token.VolcAccessKey, "wrong-secret", "/?Action=ArkCreateAsset&Version=2026-01-12", body)
	response := httptest.NewRecorder()

	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusUnauthorized, response.Code, response.Body.String())
	assert.Zero(t, downstreamCalls)
}

func TestVolcAssetTokenAuthRejectsOrdinaryAPIKeyAsVirtualAccessKey(t *testing.T) {
	token := setupVolcAssetAuthTest(t)
	downstreamCalls := 0
	engine := gin.New()
	engine.POST("/", VolcAssetTokenAuth(), func(c *gin.Context) {
		downstreamCalls++
		c.Status(http.StatusNoContent)
	})
	body := []byte(`{"Name":"asset"}`)
	request := signedVolcAssetRequest(t, token.Key, "ordinary-api-key-secret", "/?Action=ArkCreateAsset&Version=2026-01-12", body)
	response := httptest.NewRecorder()

	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusUnauthorized, response.Code, response.Body.String())
	assert.Zero(t, downstreamCalls)
}

func TestVolcAssetTokenAuthRejectsSignedContractViolations(t *testing.T) {
	token := setupVolcAssetAuthTest(t)
	downstreamCalls := 0
	engine := gin.New()
	engine.POST("/", VolcAssetTokenAuth(), func(c *gin.Context) {
		downstreamCalls++
		c.Status(http.StatusNoContent)
	})
	body := []byte(`{"Name":"asset"}`)
	target := "/?Action=ArkCreateAsset&Version=2026-01-12"

	for _, tc := range []struct {
		name           string
		expectedStatus int
		expectedCode   string
		request        func(*testing.T) *http.Request
	}{
		{name: "tampered body", expectedStatus: http.StatusUnauthorized, expectedCode: "SignatureDoesNotMatch", request: func(t *testing.T) *http.Request {
			request := signedVolcAssetRequest(t, *token.VolcAccessKey, *token.VolcSecretKey, target, body)
			tampered := []byte(`{"Name":"Asset"}`)
			require.NotEqual(t, body, tampered)
			require.Len(t, tampered, len(body))
			request.Body = io.NopCloser(bytes.NewReader(tampered))
			return request
		}},
		{name: "wrong credential service", expectedStatus: http.StatusNotFound, expectedCode: "InvalidActionOrVersion", request: func(t *testing.T) *http.Request {
			return signedVolcAssetRequestWithProfile(t, *token.VolcAccessKey, *token.VolcSecretKey, "ark", testVolcAssetVersion, target, body)
		}},
		{name: "wrong profile version", expectedStatus: http.StatusNotFound, expectedCode: "InvalidActionOrVersion", request: func(t *testing.T) *http.Request {
			wrongTarget := "/?Action=ArkCreateAsset&Version=2024-01-01"
			return signedVolcAssetRequestWithProfile(t, *token.VolcAccessKey, *token.VolcSecretKey, "dramart", "2024-01-01", wrongTarget, body)
		}},
		{name: "malformed query", expectedStatus: http.StatusUnauthorized, expectedCode: "SignatureDoesNotMatch", request: func(t *testing.T) *http.Request {
			request := signedVolcAssetRequest(t, *token.VolcAccessKey, *token.VolcSecretKey, target, body)
			request.URL.RawQuery += "&bad=%zz"
			request.RequestURI += "&bad=%zz"
			require.Contains(t, request.URL.RawQuery, "bad=%zz")
			return request
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, tc.request(t))
			assert.Equal(t, tc.expectedStatus, response.Code, response.Body.String())
			assert.Contains(t, response.Body.String(), `"`+tc.expectedCode+`"`)
		})
	}
	assert.Zero(t, downstreamCalls)
}

func TestPrepareVolcAssetRequestInjectsModelWithoutRewritingSignedRequest(t *testing.T) {
	token := setupVolcAssetAuthTest(t)
	body := []byte(`{"Name":"asset","Nested":{"model":"client-value"}}`)
	target := "/?Version=2026-01-12&Action=ArkCreateAsset"
	downstreamCalls := 0
	engine := gin.New()
	engine.POST("/", VolcAssetTokenAuth(), PrepareVolcAssetRequest(), func(c *gin.Context) {
		downstreamCalls++
		assert.Equal(t, volcasset.ProtocolDramart, c.GetString(VolcAssetProtocolContextKey))
		assert.Equal(t, volcasset.ActionCreateAsset, c.GetString(VolcAssetActionContextKey))
		modelRequest, err := getModelFromRequest(c)
		require.NoError(t, err)
		assert.Equal(t, VolcAssetRoutingModel, modelRequest.Model)
		originalBody, ok := GetVolcAssetOriginalBody(c)
		require.True(t, ok)
		assert.Equal(t, body, originalBody)
		requestBody, err := io.ReadAll(c.Request.Body)
		require.NoError(t, err)
		assert.Equal(t, body, requestBody)
		storage, err := common.GetBodyStorage(c)
		require.NoError(t, err)
		storedBody, err := storage.Bytes()
		require.NoError(t, err)
		assert.Equal(t, body, storedBody)
		assert.NotContains(t, string(storedBody), "seedance-assets")
		assert.Equal(t, "sdk.gateway.example", c.Request.Host)
		assert.Equal(t, target, c.Request.RequestURI)
		c.Status(http.StatusNoContent)
	})
	request := signedVolcAssetRequest(t, *token.VolcAccessKey, *token.VolcSecretKey, "http://sdk.gateway.example"+target, body)
	request.RequestURI = target
	response := httptest.NewRecorder()

	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
	assert.Equal(t, 1, downstreamCalls)
}
