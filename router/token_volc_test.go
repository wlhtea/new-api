package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type tokenVolcRouterFixture struct {
	db       *gorm.DB
	engine   *gin.Engine
	owner    *model.User
	other    *model.User
	ownerJWT string
	otherJWT string
}

type tokenVolcCredentialResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Data    struct {
		AccessKey string `json:"access_key"`
		SecretKey string `json:"secret_key"`
	} `json:"data"`
}

func setupTokenVolcRouter(t *testing.T) *tokenVolcRouterFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	previousDB, previousLogDB := model.DB, model.LOG_DB
	previousMain, previousLog := common.MainDatabaseType(), common.LogDatabaseType()
	previousRedis, previousMaster, previousSecret := common.RedisEnabled, common.IsMasterNode, common.SessionSecret
	t.Cleanup(func() {
		model.DB, model.LOG_DB = previousDB, previousLogDB
		common.SetDatabaseTypes(previousMain, previousLog)
		common.RedisEnabled, common.IsMasterNode, common.SessionSecret = previousRedis, previousMaster, previousSecret
	})
	common.RedisEnabled = false
	common.IsMasterNode = false
	common.SessionSecret = "token-volc-router-test-secret"
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	model.DB, model.LOG_DB = db, db
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.UserSession{}, &model.Token{}, &model.AuditLog{}))
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(16)
	t.Cleanup(func() { _ = sqlDB.Close() })

	owner := &model.User{Username: "volc-owner", Password: "placeholder", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: "volc-owner"}
	other := &model.User{Username: "volc-other", Password: "placeholder", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: "volc-other"}
	require.NoError(t, db.Create(owner).Error)
	require.NoError(t, db.Create(other).Error)
	issueJWT := func(user *model.User, sid string) string {
		now := time.Now().Unix()
		require.NoError(t, model.CreateUserSession(&model.UserSession{
			SID: sid, UserID: user.Id, Version: 1, UserAuthVersion: 1,
			Status: model.UserSessionStatusActive, RefreshHash: "refresh-" + sid,
			LoginMethod: "password", LastActiveAt: now, ExpiresAt: now + 3600,
		}))
		jwt, _, err := service.IssueAccessToken(service.AuthIdentity{UserID: user.Id, SessionID: sid, UserAuthVersion: 1, SessionVersion: 1})
		require.NoError(t, err)
		return jwt
	}

	engine := gin.New()
	engine.Use(middleware.RequestId())
	SetApiRouter(engine)
	return &tokenVolcRouterFixture{
		db: db, engine: engine, owner: owner, other: other,
		ownerJWT: issueJWT(owner, "volc-owner-session"),
		otherJWT: issueJWT(other, "volc-other-session"),
	}
}

func (fixture *tokenVolcRouterFixture) seedLegacyToken(userID int, name string) *model.Token {
	token := &model.Token{UserId: userID, Name: name, Key: name + "-ordinary-key", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}
	if err := fixture.db.Create(token).Error; err != nil {
		panic(err)
	}
	return token
}

func postTokenVolc(engine http.Handler, tokenID int, suffix string, jwt string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/token/%d/volc-key%s", tokenID, suffix), nil)
	request.Header.Set("Authorization", "Bearer "+jwt)
	request.Header.Set("Content-Type", "application/json")
	request.RemoteAddr = "192.0.2.40:4321"
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	return response
}

func decodeTokenVolcCredentials(t *testing.T, response *httptest.ResponseRecorder) tokenVolcCredentialResponse {
	t.Helper()
	var decoded tokenVolcCredentialResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &decoded), response.Body.String())
	return decoded
}

func requireTokenVolcCredentialShape(t *testing.T, credential tokenVolcCredentialResponse) {
	t.Helper()
	require.True(t, credential.Success, credential.Message)
	assert.True(t, strings.HasPrefix(credential.Data.AccessKey, model.VolcAccessKeyPrefix), credential.Data.AccessKey)
	assert.GreaterOrEqual(t, len(credential.Data.SecretKey), 43)
}

func TestTokenVolcIssueIsIdempotentAndOwnerOnly(t *testing.T) {
	fixture := setupTokenVolcRouter(t)
	token := fixture.seedLegacyToken(fixture.owner.Id, "volc-idempotent")

	first := postTokenVolc(fixture.engine, token.Id, "", fixture.ownerJWT)
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	firstCredential := decodeTokenVolcCredentials(t, first)
	requireTokenVolcCredentialShape(t, firstCredential)

	second := postTokenVolc(fixture.engine, token.Id, "", fixture.ownerJWT)
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())
	secondCredential := decodeTokenVolcCredentials(t, second)
	assert.Equal(t, firstCredential.Data, secondCredential.Data, "a read must not rotate the credential")

	foreign := postTokenVolc(fixture.engine, token.Id, "", fixture.otherJWT)
	assert.Equal(t, http.StatusNotFound, foreign.Code, foreign.Body.String())
	assert.NotContains(t, foreign.Body.String(), firstCredential.Data.AccessKey)
	assert.NotContains(t, foreign.Body.String(), firstCredential.Data.SecretKey)
	var stored model.Token
	require.NoError(t, fixture.db.First(&stored, token.Id).Error)
	require.NotNil(t, stored.VolcAccessKey)
	require.NotNil(t, stored.VolcSecretKey)
	assert.Equal(t, firstCredential.Data.AccessKey, *stored.VolcAccessKey)
	assert.Equal(t, firstCredential.Data.SecretKey, *stored.VolcSecretKey)
}

func TestTokenVolcConcurrentFirstIssueHasSingleWinner(t *testing.T) {
	fixture := setupTokenVolcRouter(t)
	token := fixture.seedLegacyToken(fixture.owner.Id, "volc-concurrent")

	const callers = 6
	responses := make(chan *httptest.ResponseRecorder, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Go(func() {
			responses <- postTokenVolc(fixture.engine, token.Id, "", fixture.ownerJWT)
		})
	}
	wg.Wait()
	close(responses)

	var winning tokenVolcCredentialResponse
	for index := 0; index < callers; index++ {
		response := <-responses
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		credential := decodeTokenVolcCredentials(t, response)
		requireTokenVolcCredentialShape(t, credential)
		if index == 0 {
			winning = credential
		} else {
			assert.Equal(t, winning.Data, credential.Data)
		}
	}
	var stored model.Token
	require.NoError(t, fixture.db.First(&stored, token.Id).Error)
	require.NotNil(t, stored.VolcAccessKey)
	assert.Equal(t, winning.Data.AccessKey, *stored.VolcAccessKey)
}

func TestTokenVolcAuditContainsOnlySafeMetadata(t *testing.T) {
	fixture := setupTokenVolcRouter(t)
	token := fixture.seedLegacyToken(fixture.owner.Id, "volc-audit")
	response := postTokenVolc(fixture.engine, token.Id, "", fixture.ownerJWT)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	credential := decodeTokenVolcCredentials(t, response)
	requireTokenVolcCredentialShape(t, credential)

	var event model.AuditLog
	require.NoError(t, fixture.db.Where("request_id = ?", response.Header().Get(common.RequestIdKey)).First(&event).Error)
	assert.Equal(t, "token.volc_key_view", event.Action)
	assert.True(t, event.Success)
	require.NotNil(t, event.Other.Op)
	params, err := json.Marshal(event.Other.Op.Params)
	require.NoError(t, err)
	assert.JSONEq(t, fmt.Sprintf(`{"id":%d,"name":"volc-audit"}`, token.Id), string(params))
	encoded, err := json.Marshal(event)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), credential.Data.AccessKey)
	assert.NotContains(t, string(encoded), credential.Data.SecretKey)
	assert.NotContains(t, string(encoded), "access_key")
	assert.NotContains(t, string(encoded), "secret_key")
}

func TestTokenVolcRegenerateRotatesAndRevokesOldAccessKey(t *testing.T) {
	fixture := setupTokenVolcRouter(t)
	token := fixture.seedLegacyToken(fixture.owner.Id, "volc-regenerate")
	issuedResponse := postTokenVolc(fixture.engine, token.Id, "", fixture.ownerJWT)
	require.Equal(t, http.StatusOK, issuedResponse.Code, issuedResponse.Body.String())
	issued := decodeTokenVolcCredentials(t, issuedResponse)
	requireTokenVolcCredentialShape(t, issued)
	_, err := model.GetTokenByVolcAccessKey(issued.Data.AccessKey)
	require.NoError(t, err)

	regeneratedResponse := postTokenVolc(fixture.engine, token.Id, "/regenerate", fixture.ownerJWT)
	require.Equal(t, http.StatusOK, regeneratedResponse.Code, regeneratedResponse.Body.String())
	regenerated := decodeTokenVolcCredentials(t, regeneratedResponse)
	requireTokenVolcCredentialShape(t, regenerated)
	assert.NotEqual(t, issued.Data.AccessKey, regenerated.Data.AccessKey)
	assert.NotEqual(t, issued.Data.SecretKey, regenerated.Data.SecretKey)
	assert.NotContains(t, regeneratedResponse.Body.String(), issued.Data.AccessKey)
	assert.NotContains(t, regeneratedResponse.Body.String(), issued.Data.SecretKey)

	_, err = model.GetTokenByVolcAccessKey(issued.Data.AccessKey)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound, "the old virtual AK must stop resolving immediately")
	current, err := model.GetTokenByVolcAccessKey(regenerated.Data.AccessKey)
	require.NoError(t, err)
	assert.Equal(t, token.Id, current.Id)
	require.NotNil(t, current.VolcSecretKey)
	assert.Equal(t, regenerated.Data.SecretKey, *current.VolcSecretKey)

	foreign := postTokenVolc(fixture.engine, token.Id, "/regenerate", fixture.otherJWT)
	assert.Equal(t, http.StatusNotFound, foreign.Code, foreign.Body.String())
	stored, err := model.GetTokenByVolcAccessKey(regenerated.Data.AccessKey)
	require.NoError(t, err)
	assert.Equal(t, regenerated.Data.SecretKey, *stored.VolcSecretKey, "a foreign rotation attempt must not change the owner's credential")
}

func TestTokenVolcRegenerateAuditContainsOnlySafeMetadata(t *testing.T) {
	fixture := setupTokenVolcRouter(t)
	token := fixture.seedLegacyToken(fixture.owner.Id, "volc-regenerate-audit")
	response := postTokenVolc(fixture.engine, token.Id, "/regenerate", fixture.ownerJWT)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	credential := decodeTokenVolcCredentials(t, response)
	requireTokenVolcCredentialShape(t, credential)

	var event model.AuditLog
	require.NoError(t, fixture.db.Where("request_id = ?", response.Header().Get(common.RequestIdKey)).First(&event).Error)
	assert.Equal(t, "token.volc_key_regenerate", event.Action)
	assert.True(t, event.Success)
	require.NotNil(t, event.Other.Op)
	params, err := json.Marshal(event.Other.Op.Params)
	require.NoError(t, err)
	assert.JSONEq(t, fmt.Sprintf(`{"id":%d,"name":"volc-regenerate-audit"}`, token.Id), string(params))
	encoded, err := json.Marshal(event)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), credential.Data.AccessKey)
	assert.NotContains(t, string(encoded), credential.Data.SecretKey)
}
