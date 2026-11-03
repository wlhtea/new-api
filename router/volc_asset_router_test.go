package router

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
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/volcasset"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupVolcAssetRouterTest(t *testing.T) (*model.Token, *model.Channel) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	require.NoError(t, i18n.Init())
	previousDB := model.DB
	previousDatabaseType := common.MainDatabaseType()
	previousLogDatabaseType := common.LogDatabaseType()
	previousSQLitePath := common.SQLitePath
	previousMasterNode := common.IsMasterNode
	previousRedisEnabled := common.RedisEnabled
	common.SQLitePath = t.TempDir() + "/volc-asset-router.db"
	common.IsMasterNode = false
	common.RedisEnabled = false
	t.Setenv("SQL_DSN", "")
	bootstrapDB, err := gorm.Open(sqlite.Open(common.SQLitePath), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, bootstrapDB.AutoMigrate(&model.Option{}))
	bootstrapSQLDB, err := bootstrapDB.DB()
	require.NoError(t, err)
	require.NoError(t, bootstrapSQLDB.Close())
	require.NoError(t, model.InitDB())
	database := model.DB
	require.NoError(t, database.AutoMigrate(&model.User{}, &model.Token{}, &model.Channel{}, &model.Ability{}))
	t.Cleanup(func() {
		sqlDB, closeErr := database.DB()
		require.NoError(t, closeErr)
		require.NoError(t, sqlDB.Close())
		model.DB = previousDB
		common.SetDatabaseTypes(previousDatabaseType, previousLogDatabaseType)
		common.SQLitePath = previousSQLitePath
		common.IsMasterNode = previousMasterNode
		common.RedisEnabled = previousRedisEnabled
	})

	require.NoError(t, database.Create(&model.User{
		Id: 4201, Username: "volc-asset-router-user", Role: common.RoleCommonUser,
		Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1,
	}).Error)
	accessKey := model.VolcAccessKeyPrefix + "router-access-key"
	secretKey := "router-secret-key"
	token := &model.Token{
		Id: 4201, UserId: 4201, Key: "routerapikey", Name: "volc asset router",
		VolcAccessKey: &accessKey, VolcSecretKey: &secretKey,
		Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true,
		ModelLimitsEnabled: true, ModelLimits: middleware.VolcAssetRoutingModel,
	}
	require.NoError(t, database.Create(token).Error)
	channel := &model.Channel{
		Id: 4201, Type: constant.ChannelTypeVolcAssets, Key: "fake-upstream-key",
		Status: common.ChannelStatusEnabled, Name: "volc assets", Models: middleware.VolcAssetRoutingModel,
		Group: "default",
	}
	require.NoError(t, database.Create(channel).Error)
	require.NoError(t, channel.AddAbilities(database))
	return token, channel
}

func signedVolcAssetRouterRequest(t *testing.T, token *model.Token, target string, body []byte) *http.Request {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-SDK-Client", "official-go-sdk")
	require.NoError(t, volcasset.SignRequest(request, body, volcasset.SignConfig{
		AccessKey: *token.VolcAccessKey, SecretKey: *token.VolcSecretKey,
		Region: "cn-beijing", Service: "dramart", Version: "2026-01-12", Now: time.Now().UTC(),
		SignedHeaders: []string{"content-type", "host", "x-content-sha256", "x-date", "x-sdk-client"},
	}))
	return request
}

func TestVolcAssetRootRouteUsesRelayAuthPreparationAndDistribution(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	body := []byte(`{"Name":"asset"}`)
	target := "/?Action=ArkCreateAsset&Version=2026-01-12"
	downstreamCalls := 0
	engine := gin.New()
	engine.Use(middleware.BodyStorageCleanup())
	SetVolcAssetRouter(engine, func(c *gin.Context) {
		downstreamCalls++
		assert.Equal(t, "relay", c.GetString(middleware.RouteTagKey))
		assert.Equal(t, volcasset.ActionCreateAsset, c.GetString(middleware.VolcAssetActionContextKey))
		assert.Equal(t, channel.Id, common.GetContextKeyInt(c, constant.ContextKeyChannelId))
		assert.Equal(t, middleware.VolcAssetRoutingModel, common.GetContextKeyString(c, constant.ContextKeyOriginalModel))
		requestBody, err := io.ReadAll(c.Request.Body)
		require.NoError(t, err)
		assert.Equal(t, body, requestBody)
		c.Status(http.StatusNoContent)
	})
	request := signedVolcAssetRouterRequest(t, token, target, body)
	response := httptest.NewRecorder()

	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
	assert.Equal(t, 1, downstreamCalls)
}

func TestVolcAssetRootRouteEnforcesPseudoModelTokenLimitsBeforeScheduling(t *testing.T) {
	token, _ := setupVolcAssetRouterTest(t)
	require.NoError(t, model.DB.Model(token).Updates(map[string]any{
		"model_limits_enabled": true,
		"model_limits":         "a-different-model",
	}).Error)
	downstreamCalls := 0
	engine := gin.New()
	SetVolcAssetRouter(engine, func(c *gin.Context) {
		downstreamCalls++
		c.Status(http.StatusNoContent)
	})
	body := []byte(`{"Name":"asset"}`)
	request := signedVolcAssetRouterRequest(t, token, "/?Action=ArkCreateAsset&Version=2026-01-12", body)
	response := httptest.NewRecorder()

	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), middleware.VolcAssetRoutingModel)
	assert.Zero(t, downstreamCalls)
}

func TestVolcAssetRootRouteFailsClosedWithoutSwallowingOtherRoutes(t *testing.T) {
	_, _ = setupVolcAssetRouterTest(t)
	relayCalls := 0
	fallbackCalls := 0
	apiCalls := 0
	engine := gin.New()
	engine.NoRoute(func(c *gin.Context) {
		fallbackCalls++
		c.Status(http.StatusTeapot)
	})
	engine.POST("/v1/custom", func(c *gin.Context) {
		apiCalls++
		c.Status(http.StatusNoContent)
	})
	SetVolcAssetRouter(engine, func(c *gin.Context) {
		relayCalls++
		c.Status(http.StatusNoContent)
	})

	for _, tc := range []struct {
		name         string
		method       string
		target       string
		wantStatus   int
		wantFallback int
		wantAPICalls int
	}{
		{name: "GET root remains on web fallback", method: http.MethodGet, target: "/", wantStatus: http.StatusTeapot, wantFallback: 1},
		{name: "ordinary POST root is not proxied", method: http.MethodPost, target: "/", wantStatus: http.StatusNotFound},
		{name: "unknown action fails closed", method: http.MethodPost, target: "/?Action=ArkUnknown&Version=2026-01-12", wantStatus: http.StatusNotFound},
		{name: "existing API route is unchanged", method: http.MethodPost, target: "/v1/custom", wantStatus: http.StatusNoContent, wantAPICalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			beforeFallback, beforeAPI := fallbackCalls, apiCalls
			request := httptest.NewRequest(tc.method, tc.target, nil)
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			assert.Equal(t, tc.wantStatus, response.Code, response.Body.String())
			assert.Equal(t, tc.wantFallback, fallbackCalls-beforeFallback)
			assert.Equal(t, tc.wantAPICalls, apiCalls-beforeAPI)
			assert.Zero(t, relayCalls)
		})
	}
}
