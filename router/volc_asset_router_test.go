package router

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/volcasset"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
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
	previousLogDB := model.LOG_DB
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
	model.LOG_DB = database
	require.NoError(t, database.AutoMigrate(&model.User{}, &model.Token{}, &model.Channel{}, &model.Ability{}, &model.Log{}, &model.AssetResource{}, &model.AuditLog{}))
	t.Cleanup(func() {
		sqlDB, closeErr := database.DB()
		require.NoError(t, closeErr)
		require.NoError(t, sqlDB.Close())
		model.DB = previousDB
		model.LOG_DB = previousLogDB
		common.SetDatabaseTypes(previousDatabaseType, previousLogDatabaseType)
		common.SQLitePath = previousSQLitePath
		common.IsMasterNode = previousMasterNode
		common.RedisEnabled = previousRedisEnabled
	})

	require.NoError(t, database.Create(&model.User{
		Id: 4201, Username: "volc-asset-router-user", Role: common.RoleCommonUser,
		Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, Quota: 1000000,
		Setting: `{"billing_preference":"wallet_only"}`,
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
		Group: "default", OtherInfo: `{"protocol":"ark","project_name":"router-project","backend_id":"router-backend"}`,
	}
	require.NoError(t, database.Create(channel).Error)
	require.NoError(t, channel.AddAbilities(database))
	require.NoError(t, model.RecordAssetResourceWithTx(database, &model.AssetResource{
		UserID: token.UserId, CreatorTokenID: token.Id, ChannelID: channel.Id,
		BackendID: "router-backend", ProjectName: "router-project",
		ResourceType: model.AssetResourceTypeGroup, ResourceID: "group-20990101120000-g0001",
	}))
	require.NoError(t, model.RecordAssetResourceWithTx(database, &model.AssetResource{
		UserID: token.UserId, CreatorTokenID: token.Id, ChannelID: channel.Id,
		BackendID: "router-backend", ProjectName: "router-project",
		ResourceType: model.AssetResourceTypeAsset, ResourceID: "asset-20990101120000-a0001", GroupID: "group-20990101120000-g0001",
	}))
	return token, channel
}

func resetVolcAssetChannelResources(t *testing.T, channelID int) {
	t.Helper()
	require.NoError(t, model.DB.Where("channel_id = ? AND resource_type = ?", channelID, model.AssetResourceTypeAsset).Delete(&model.AssetResource{}).Error)
	require.NoError(t, model.DB.Where("channel_id = ?", channelID).Delete(&model.AssetResource{}).Error)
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

func TestVolcAssetBearerRouteRelaysWithChannelProfileAndFreshSignature(t *testing.T) {
	_, channel := setupVolcAssetRouterTest(t)
	previousModelPrice := ratio_setting.ModelPrice2JSONString()
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"seedance-assets":0}`))
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(previousModelPrice)) })

	upstreamCalls := 0
	upstreamBody := []byte(`{"ResponseMetadata":{"Error":{"Code":"UpstreamDenied","Message":"keep-me"},"RequestId":"request-id"}}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, volcasset.ActionListAssets, r.URL.Query().Get("Action"))
		assert.Equal(t, "2024-01-01", r.URL.Query().Get("Version"))
		var payload map[string]any
		assert.NoError(t, json.Unmarshal(body, &payload))
		assert.NotContains(t, payload, "model")
		assert.Equal(t, "router-project", payload["ProjectName"])
		assert.Equal(t, float64(1), payload["PageSize"])
		auth, err := volcasset.ParseAuthorization(r.Header.Get("Authorization"))
		if assert.NoError(t, err) {
			assert.Equal(t, "router-upstream-ak", auth.AccessKey)
			assert.Equal(t, "ark", auth.Scope.Service)
			assert.NoError(t, volcasset.VerifyRequest(r, body, auth, "router-upstream-sk", volcasset.VerifyConfig{
				AccessKey: "router-upstream-ak", Region: "cn-beijing", Service: "ark", Version: "2024-01-01", Now: time.Now(),
			}))
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write(upstreamBody)
	}))
	defer upstream.Close()
	baseURL := upstream.URL
	channel.BaseURL = &baseURL
	channel.Key = "router-upstream-ak|router-upstream-sk"
	channel.OtherInfo = `{"protocol":"ark","project_name":"router-project","backend_id":"router-backend"}`
	require.NoError(t, model.DB.Save(channel).Error)

	engine := gin.New()
	engine.Use(middleware.BodyStorageCleanup())
	SetRelayRouter(engine)
	request := httptest.NewRequest(http.MethodPost, "/v1/assets/ListAssets", bytes.NewReader([]byte(`{"model":"seedance-assets","Filter":{"GroupType":"AIGC"},"PageSize":1,"ProjectName":""}`)))
	request.Header.Set("Authorization", "Bearer sk-routerapikey")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusUnprocessableEntity, response.Code, response.Body.String())
	assert.Equal(t, []byte(`{"ResponseMetadata":{"RequestId":"request-id","Action":"ListAssets","Version":"2024-01-01","Service":"ark","Region":"cn-beijing","Error":{"Code":"UpstreamDenied","Message":"upstream asset list request failed"}}}`), response.Body.Bytes())
	assert.Equal(t, 1, upstreamCalls)
	assert.NotContains(t, response.Body.String(), "router-upstream-sk")
	assert.NotContains(t, response.Body.String(), "keep-me")
}

func TestVolcAssetBearerRouteRejectsUnknownActionWithVolcError(t *testing.T) {
	_, _ = setupVolcAssetRouterTest(t)
	engine := gin.New()
	engine.Use(middleware.BodyStorageCleanup())
	SetRelayRouter(engine)
	request := httptest.NewRequest(http.MethodPost, "/v1/assets/UploadAsset", bytes.NewReader([]byte(`{"model":"seedance-assets","Filter":{"GroupType":"AIGC"}}`)))
	request.Header.Set("Authorization", "Bearer sk-routerapikey")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	engine.ServeHTTP(response, request)

	// Official gateway rejects an unknown action with 404
	// InvalidActionOrVersion (probe18-aligned contract behaviour).
	assert.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
	var payload struct {
		ResponseMetadata struct {
			Error struct {
				Code string `json:"Code"`
			} `json:"Error"`
		} `json:"ResponseMetadata"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	assert.Equal(t, "InvalidActionOrVersion", payload.ResponseMetadata.Error.Code)
}

func TestVolcAssetAuthenticationErrorsUseVolcResponseMetadata(t *testing.T) {
	for _, entry := range []string{"bearer", "root"} {
		t.Run(entry, func(t *testing.T) {
			token, _ := setupVolcAssetRouterTest(t)
			engine := gin.New()
			engine.Use(middleware.BodyStorageCleanup())
			var request *http.Request
			if entry == "root" {
				SetVideoRouter(engine)
				request = signedVolcAssetRouterRequest(t, token, "/?Action=ArkListAssets&Version=2026-01-12", []byte(`{"PageSize":1}`))
				request.Header.Set("X-Date", "20000101T000000Z")
			} else {
				SetRelayRouter(engine)
				request = httptest.NewRequest(http.MethodPost, "/v1/assets/ListAssets", bytes.NewReader([]byte(`{"model":"seedance-assets","Filter":{"GroupType":"AIGC"}}`)))
				request.Header.Set("Authorization", "Bearer sk-not-a-token")
				request.Header.Set("Content-Type", "application/json")
			}
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)

			wantStatus := http.StatusUnauthorized
			wantCode := ""
			if entry == "root" {
				// Official gateway ladder: a stale X-Date is rejected with the
				// InvalidTimestamp shape (probe13 k08), HTTP 400.
				wantStatus = http.StatusBadRequest
				wantCode = "InvalidTimestamp"
			}
			assert.Equal(t, wantStatus, response.Code, response.Body.String())
			var payload map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
			assert.NotContains(t, payload, "error")
			var metadata struct {
				Error struct {
					Code string `json:"Code"`
				} `json:"Error"`
			}
			require.NoError(t, json.Unmarshal(payload["ResponseMetadata"], &metadata))
			assert.NotEmpty(t, metadata.Error.Code)
			if wantCode != "" {
				assert.Equal(t, wantCode, metadata.Error.Code)
			}
		})
	}
}

func TestVolcAssetUpdateDeletePermissionsUseChannelSetting(t *testing.T) {
	for _, tc := range []struct {
		action      string
		settingJSON string
	}{
		{action: volcasset.ActionUpdateAsset, settingJSON: `{"allow_asset_update":true}`},
		{action: volcasset.ActionDeleteAsset, settingJSON: `{"allow_asset_delete":true}`},
	} {
		t.Run(tc.action, func(t *testing.T) {
			for _, allowed := range []bool{false, true} {
				t.Run(fmt.Sprintf("allowed=%t", allowed), func(t *testing.T) {
					_, channel := setupVolcAssetRouterTest(t)
					previousModelPrice := ratio_setting.ModelPrice2JSONString()
					require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"seedance-assets":0}`))
					t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(previousModelPrice)) })
					upstreamCalls := 0
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						upstreamCalls++
						_, _ = w.Write([]byte(`{"Result":{}}`))
					}))
					defer upstream.Close()
					baseURL := upstream.URL
					channel.BaseURL = &baseURL
					channel.Key = "permission-ak|permission-sk"
					if allowed {
						channel.Setting = common.GetPointer[string](tc.settingJSON)
					}
					require.NoError(t, model.DB.Save(channel).Error)

					engine := gin.New()
					engine.Use(middleware.BodyStorageCleanup())
					SetRelayRouter(engine)
					request := httptest.NewRequest(http.MethodPost, "/v1/assets/"+tc.action, bytes.NewReader([]byte(`{"model":"seedance-assets","Id":"asset-20990101120000-a0001"}`)))
					request.Header.Set("Authorization", "Bearer sk-routerapikey")
					request.Header.Set("Content-Type", "application/json")
					response := httptest.NewRecorder()
					engine.ServeHTTP(response, request)

					if !allowed {
						assert.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
						assert.Contains(t, response.Body.String(), `"Code":"AccessDenied"`)
						assert.Zero(t, upstreamCalls)
						var logCount int64
						require.NoError(t, model.LOG_DB.Model(&model.Log{}).Count(&logCount).Error)
						assert.Zero(t, logCount, "locally denied requests must not emit consumption logs")
						return
					}
					assert.Equal(t, http.StatusOK, response.Code, response.Body.String())
					assert.Equal(t, 1, upstreamCalls)
				})
			}
		})
	}
}

func TestVolcAssetDramartUnconfirmedWriteFailsClosed(t *testing.T) {
	_, channel := setupVolcAssetRouterTest(t)
	channel.OtherInfo = `{"protocol":"dramart"}`
	require.NoError(t, model.DB.Save(channel).Error)
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls++
		_, _ = w.Write([]byte(`{"Result":{}}`))
	}))
	defer upstream.Close()
	baseURL := upstream.URL
	channel.BaseURL = &baseURL
	require.NoError(t, model.DB.Save(channel).Error)

	engine := gin.New()
	engine.Use(middleware.BodyStorageCleanup())
	SetRelayRouter(engine)
	request := httptest.NewRequest(http.MethodPost, "/v1/assets/UpdateAsset", bytes.NewReader([]byte(`{"model":"seedance-assets","Id":"asset-20990101120000-mnu01"}`)))
	request.Header.Set("Authorization", "Bearer sk-routerapikey")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"Code":"AccessDenied"`)
	assert.Zero(t, upstreamCalls)
}

func TestVolcAssetCreateAssetRecordsOwnership(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	previousModelPrice := ratio_setting.ModelPrice2JSONString()
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"seedance-assets":0}`))
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(previousModelPrice)) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var forwarded map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&forwarded))
		assert.Equal(t, "group-20990101120000-g0001", forwarded["GroupId"])
		_, _ = w.Write([]byte(`{"Result":{"Id":"asset-20990101120000-own01"}}`))
	}))
	defer upstream.Close()
	baseURL := upstream.URL
	channel.BaseURL = &baseURL
	channel.Key = "ownership-ak|ownership-sk"
	channel.OtherInfo = `{"protocol":"ark","project_name":"ownership-project","backend_id":"ownership-backend"}`
	require.NoError(t, model.DB.Save(channel).Error)
	resetVolcAssetChannelResources(t, channel.Id)
	require.NoError(t, model.RecordAssetResourceWithTx(model.DB, &model.AssetResource{
		UserID: token.UserId, CreatorTokenID: token.Id, ChannelID: channel.Id,
		BackendID: "ownership-backend", ProjectName: "ownership-project",
		ResourceType: model.AssetResourceTypeGroup, ResourceID: "group-20990101120000-g0001",
	}))

	engine := gin.New()
	engine.Use(middleware.BodyStorageCleanup())
	SetRelayRouter(engine)
	request := httptest.NewRequest(http.MethodPost, "/v1/assets/CreateAsset", bytes.NewReader([]byte(`{"model":"seedance-assets","GroupId":"group-20990101120000-g0001","Name":"owned-asset","URL":"https://example.invalid/a.jpg","AssetType":"Image"}`)))
	request.Header.Set("Authorization", "Bearer sk-routerapikey")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var stored model.AssetResource
	require.NoError(t, model.DB.Where(
		"resource_type = ? AND resource_id = ?", model.AssetResourceTypeAsset, "asset-20990101120000-own01",
	).Take(&stored).Error)
	assert.Equal(t, token.UserId, stored.UserID)
	assert.Equal(t, token.Id, stored.CreatorTokenID)
	assert.Equal(t, channel.Id, stored.ChannelID)
	assert.Equal(t, "ownership-backend", stored.BackendID)
	assert.Equal(t, "ownership-project", stored.ProjectName)
	assert.Equal(t, model.AssetResourceTypeAsset, stored.ResourceType)
	assert.Equal(t, "group-20990101120000-g0001", stored.GroupID)
	assert.Equal(t, "asset-20990101120000-own01", stored.ResourceID)
}

func TestVolcAssetCreateAssetMissingUpstreamIDFailsClosed(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	previousModelPrice := ratio_setting.ModelPrice2JSONString()
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"seedance-assets":0}`))
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(previousModelPrice)) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Result":{}}`))
	}))
	defer upstream.Close()
	baseURL := upstream.URL
	channel.BaseURL = &baseURL
	channel.Key = "ownership-ak|ownership-sk"
	channel.OtherInfo = `{"protocol":"ark","project_name":"ownership-project","backend_id":"ownership-backend"}`
	require.NoError(t, model.DB.Save(channel).Error)
	resetVolcAssetChannelResources(t, channel.Id)
	require.NoError(t, model.RecordAssetResourceWithTx(model.DB, &model.AssetResource{
		UserID: token.UserId, CreatorTokenID: token.Id, ChannelID: channel.Id,
		BackendID: "ownership-backend", ProjectName: "ownership-project",
		ResourceType: model.AssetResourceTypeGroup, ResourceID: "group-20990101120000-g0001",
	}))

	engine := gin.New()
	engine.Use(middleware.BodyStorageCleanup())
	SetRelayRouter(engine)
	request := httptest.NewRequest(http.MethodPost, "/v1/assets/CreateAsset", bytes.NewReader([]byte(`{"model":"seedance-assets","GroupId":"group-20990101120000-g0001","Name":"orphan-asset","URL":"https://example.invalid/a.jpg","AssetType":"Image"}`)))
	request.Header.Set("Authorization", "Bearer sk-routerapikey")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusBadGateway, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"Code":"UpstreamResponseFailed"`)
	var assetCount int64
	require.NoError(t, model.DB.Model(&model.AssetResource{}).Where("resource_type = ?", model.AssetResourceTypeAsset).Count(&assetCount).Error)
	assert.Zero(t, assetCount)
	var audit model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ?", "volc_asset.create_asset_orphan").Take(&audit).Error)
	assert.Equal(t, model.AuditCategorySecurity, audit.Category)
	assert.Equal(t, token.UserId, audit.UserId)
	assert.Equal(t, http.StatusBadGateway, audit.Status)
	assert.False(t, audit.Success)
}

func TestVolcAssetCreateAssetOwnershipRecordFailureFailsClosed(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	previousModelPrice := ratio_setting.ModelPrice2JSONString()
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"seedance-assets":0}`))
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(previousModelPrice)) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Result":{"Id":"asset-20990101120000-rf001"}}`))
	}))
	defer upstream.Close()
	baseURL := upstream.URL
	channel.BaseURL = &baseURL
	channel.Key = "ownership-ak|ownership-sk"
	channel.OtherInfo = `{"protocol":"ark","project_name":"ownership-project","backend_id":"ownership-backend"}`
	require.NoError(t, model.DB.Save(channel).Error)
	resetVolcAssetChannelResources(t, channel.Id)
	require.NoError(t, model.RecordAssetResourceWithTx(model.DB, &model.AssetResource{
		UserID: token.UserId, CreatorTokenID: token.Id, ChannelID: channel.Id,
		BackendID: "ownership-backend", ProjectName: "ownership-project",
		ResourceType: model.AssetResourceTypeGroup, ResourceID: "group-20990101120000-g0001",
	}))
	require.NoError(t, model.DB.Exec(`CREATE TRIGGER reject_asset_ownership BEFORE INSERT ON asset_resources
		WHEN NEW.resource_type = 'asset' BEGIN SELECT RAISE(FAIL, 'forced asset ownership failure'); END`).Error)

	engine := gin.New()
	engine.Use(middleware.BodyStorageCleanup())
	SetRelayRouter(engine)
	request := httptest.NewRequest(http.MethodPost, "/v1/assets/CreateAsset", bytes.NewReader([]byte(`{"model":"seedance-assets","GroupId":"group-20990101120000-g0001","Name":"orphan-asset","URL":"https://example.invalid/a.jpg","AssetType":"Image"}`)))
	request.Header.Set("Authorization", "Bearer sk-routerapikey")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusInternalServerError, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"Code":"AssetOwnershipRegistrationFailed"`)
	assert.NotContains(t, response.Body.String(), "asset-20990101120000-rf001")
	var assetCount int64
	require.NoError(t, model.DB.Model(&model.AssetResource{}).Where("resource_type = ?", model.AssetResourceTypeAsset).Count(&assetCount).Error)
	assert.Zero(t, assetCount)
	var audit model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ?", "volc_asset.create_asset_orphan").Take(&audit).Error)
	assert.Equal(t, model.AuditCategorySecurity, audit.Category)
	assert.Equal(t, token.UserId, audit.UserId)
	assert.Equal(t, http.StatusInternalServerError, audit.Status)
	assert.False(t, audit.Success)
	assert.Contains(t, audit.Content, `"resource_id":"asset-20990101120000-rf001"`)
	assert.Contains(t, audit.Content, `"action":"CreateAsset"`)
	assert.Contains(t, audit.Content, fmt.Sprintf(`"channel_id":%d`, channel.Id))
	assert.NotContains(t, audit.Content, "ownership-ak")
	assert.NotContains(t, audit.Content, "ownership-sk")
	assert.NotContains(t, audit.Content, token.Key)
}

func TestVolcAssetCreateAssetUsesTraceableSanitizedName(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	require.NoError(t, model.DB.Model(&model.User{}).Where("id = ?", token.UserId).Update("username", "用户 / 危险").Error)
	previousModelPrice := ratio_setting.ModelPrice2JSONString()
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"seedance-assets":0}`))
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(previousModelPrice)) })

	var forwarded map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&forwarded))
		_, _ = w.Write([]byte(`{"Result":{"Id":"asset-20990101120000-a0001"}}`))
	}))
	defer upstream.Close()
	baseURL := upstream.URL
	channel.BaseURL = &baseURL
	channel.Key = "naming-ak|naming-sk"
	channel.OtherInfo = `{"protocol":"ark","project_name":"ownership-project","backend_id":"ownership-backend"}`
	require.NoError(t, model.DB.Save(channel).Error)
	resetVolcAssetChannelResources(t, channel.Id)
	require.NoError(t, model.RecordAssetResourceWithTx(model.DB, &model.AssetResource{
		UserID: token.UserId, CreatorTokenID: token.Id, ChannelID: channel.Id,
		BackendID: "ownership-backend", ProjectName: "ownership-project",
		ResourceType: model.AssetResourceTypeGroup, ResourceID: "group-20990101120000-g0001",
	}))

	engine := gin.New()
	engine.Use(middleware.BodyStorageCleanup())
	SetRelayRouter(engine)
	request := httptest.NewRequest(http.MethodPost, "/v1/assets/CreateAsset", bytes.NewReader([]byte(`{"model":"seedance-assets","GroupId":"group-20990101120000-g0001","Name":"我的 素材/一号","URL":"https://example.invalid/a.jpg","AssetType":"Image"}`)))
	request.Header.Set("Authorization", "Bearer sk-routerapikey")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	name, ok := forwarded["Name"].(string)
	require.True(t, ok)
	assert.Regexp(t, regexp.MustCompile(`^用户-危险_apikey_\d{8}-\d{6}_我的-素材-一号$`), name)
	assert.NotContains(t, name, "routerapikey")
	assert.NotContains(t, name, "sk-routerapikey")
}

func TestVolcAssetPerCallBillingHonorsExplicitZeroAndFractionalPrices(t *testing.T) {
	tests := []struct {
		name             string
		modelPriceJSON   string
		modelRatioJSON   string
		wantStatus       int
		wantQuota        int
		wantModelPrice   float64
		wantLogs         int
		wantUpstreamCall int
	}{
		{name: "explicit zero does not fall back to ratio", modelPriceJSON: `{"seedance-assets":0}`, modelRatioJSON: `{"seedance-assets":1000}`, wantStatus: http.StatusOK, wantQuota: 0, wantLogs: 1, wantUpstreamCall: 1},
		{name: "missing price and ratio rejects without audit", modelPriceJSON: `{}`, modelRatioJSON: `{}`, wantStatus: http.StatusBadRequest, wantLogs: 0, wantUpstreamCall: 0},
		{name: "fractional price is not truncated", modelPriceJSON: `{"seedance-assets":0.123456}`, modelRatioJSON: `{"seedance-assets":1000}`, wantStatus: http.StatusOK, wantQuota: 61728, wantModelPrice: 0.123456, wantLogs: 1, wantUpstreamCall: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token, channel := setupVolcAssetRouterTest(t)
			previousModelPrice := ratio_setting.ModelPrice2JSONString()
			previousModelRatio := ratio_setting.ModelRatio2JSONString()
			require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(tt.modelPriceJSON))
			require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(tt.modelRatioJSON))
			t.Cleanup(func() {
				require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(previousModelPrice))
				require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(previousModelRatio))
			})

			upstreamCalls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				upstreamCalls++
				_, _ = w.Write([]byte(`{"Result":{"Items":[],"TotalCount":0}}`))
			}))
			defer upstream.Close()
			baseURL := upstream.URL
			channel.BaseURL = &baseURL
			channel.Key = "billing-ak|billing-sk"
			require.NoError(t, model.DB.Save(channel).Error)

			engine := gin.New()
			engine.Use(middleware.BodyStorageCleanup())
			SetRelayRouter(engine)
			request := httptest.NewRequest(http.MethodPost, "/v1/assets/ListAssets", bytes.NewReader([]byte(`{"model":"seedance-assets","Filter":{"GroupType":"AIGC"},"PageSize":1}`)))
			request.Header.Set("Authorization", "Bearer sk-routerapikey")
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)

			assert.Equal(t, tt.wantStatus, response.Code, response.Body.String())
			assert.Equal(t, tt.wantUpstreamCall, upstreamCalls)
			var logs []model.Log
			require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).Find(&logs).Error)
			require.Len(t, logs, tt.wantLogs)
			if tt.wantLogs == 0 {
				assert.Contains(t, response.Body.String(), "model_price_error")
				return
			}
			assert.Equal(t, tt.wantQuota, logs[0].Quota)
			assert.Equal(t, "seedance-assets", logs[0].ModelName)
			assert.Equal(t, token.Id, logs[0].TokenId)
			assert.Equal(t, token.UserId, logs[0].UserId)
			assert.Equal(t, channel.Id, logs[0].ChannelId)
			var other map[string]any
			require.NoError(t, json.Unmarshal([]byte(logs[0].Other), &other))
			assert.Equal(t, tt.wantModelPrice, other["model_price"])
		})
	}
}

func TestVolcAssetRootProductionRouteReSignsForDramartProfile(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	previousModelPrice := ratio_setting.ModelPrice2JSONString()
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"seedance-assets":0}`))
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(previousModelPrice)) })

	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, "ArkListAssets", r.URL.Query().Get("Action"))
		assert.Equal(t, "2026-01-12", r.URL.Query().Get("Version"))
		assert.NotContains(t, string(body), "seedance-assets")
		auth, err := volcasset.ParseAuthorization(r.Header.Get("Authorization"))
		if assert.NoError(t, err) {
			assert.Equal(t, "dramart-upstream-ak", auth.AccessKey)
			assert.Equal(t, "dramart", auth.Scope.Service)
			assert.NotEqual(t, *token.VolcAccessKey, auth.AccessKey)
			assert.NoError(t, volcasset.VerifyRequest(r, body, auth, "dramart-upstream-sk", volcasset.VerifyConfig{
				AccessKey: "dramart-upstream-ak", Region: "cn-beijing", Service: "dramart", Version: "2026-01-12", Now: time.Now(),
			}))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Result":{"Items":[]}}`))
	}))
	defer upstream.Close()
	baseURL := upstream.URL
	channel.BaseURL = &baseURL
	channel.Key = "dramart-upstream-ak|dramart-upstream-sk"
	channel.OtherInfo = `{"protocol":"dramart","project_name":"router-project","backend_id":"router-backend"}`
	require.NoError(t, model.DB.Save(channel).Error)

	engine := gin.New()
	engine.Use(middleware.BodyStorageCleanup())
	SetVideoRouter(engine)
	request := signedVolcAssetRouterRequest(t, token, "/?Action=ArkListAssets&Version=2026-01-12", []byte(`{"Filter":{"GroupType":"AIGC"},"PageSize":1}`))
	response := httptest.NewRecorder()

	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var relayed struct {
		ResponseMetadata struct {
			Action  string `json:"Action"`
			Version string `json:"Version"`
			Service string `json:"Service"`
			Region  string `json:"Region"`
		} `json:"ResponseMetadata"`
		Result struct {
			Items []map[string]any `json:"Items"`
		} `json:"Result"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &relayed))
	assert.Equal(t, "ArkListAssets", relayed.ResponseMetadata.Action)
	assert.Equal(t, "2026-01-12", relayed.ResponseMetadata.Version)
	assert.Equal(t, "dramart", relayed.ResponseMetadata.Service)
	assert.Empty(t, relayed.Result.Items)
	assert.Equal(t, 1, upstreamCalls)
	assert.NotContains(t, response.Body.String(), "dramart-upstream-sk")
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

func TestVolcAssetRootUnknownActionUsesVolcErrorEnvelope(t *testing.T) {
	token, _ := setupVolcAssetRouterTest(t)
	relayCalls := 0
	engine := gin.New()
	SetVolcAssetRouter(engine, func(c *gin.Context) {
		relayCalls++
		c.Status(http.StatusNoContent)
	})
	request := signedVolcAssetRouterRequest(t, token, "/?Action=ArkUnknown&Version=2026-01-12", []byte(`{}`))
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)

	// Official gateway: a signed unknown action is rejected after
	// authentication with the 404 InvalidActionOrVersion shape (probe6 a12).
	assert.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
	assert.Zero(t, relayCalls)
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	assert.NotContains(t, payload, "error")
	var metadata struct {
		Error struct {
			Code    string `json:"Code"`
			Message string `json:"Message"`
		} `json:"Error"`
	}
	require.NoError(t, json.Unmarshal(payload["ResponseMetadata"], &metadata))
	assert.Equal(t, "InvalidActionOrVersion", metadata.Error.Code)
	assert.NotEmpty(t, metadata.Error.Message)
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

	volcToken, _ := setupVolcAssetRouterTest(t)
	for _, tc := range []struct {
		name         string
		method       string
		target       string
		wantStatus   int
		wantFallback int
		wantAPICalls int
		signed       bool
		wantBody     string
	}{
		{name: "GET root remains on web fallback", method: http.MethodGet, target: "/", wantStatus: http.StatusTeapot, wantFallback: 1},
		{name: "bare POST root returns the official MissingParameter error", method: http.MethodPost, target: "/", wantStatus: http.StatusBadRequest, wantBody: `"Error":{"CodeN":100002,"Code":"MissingParameter","Message":"The request is missing Action parameter."}}}`},
		{name: "unknown action fails closed", method: http.MethodPost, target: "/?Action=ArkUnknown&Version=2026-01-12", wantStatus: http.StatusNotFound, signed: true},
		{name: "existing API route is unchanged", method: http.MethodPost, target: "/v1/custom", wantStatus: http.StatusNoContent, wantAPICalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			beforeFallback, beforeAPI := fallbackCalls, apiCalls
			request := httptest.NewRequest(tc.method, tc.target, nil)
			if tc.signed {
				request = signedVolcAssetRouterRequest(t, volcToken, tc.target, []byte(`{}`))
			}
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			assert.Equal(t, tc.wantStatus, response.Code, response.Body.String())
			if tc.wantBody != "" {
				assert.Contains(t, response.Body.String(), tc.wantBody)
				assert.NotContains(t, response.Body.String(), `"Action":`)
			}
			assert.Equal(t, tc.wantFallback, fallbackCalls-beforeFallback)
			assert.Equal(t, tc.wantAPICalls, apiCalls-beforeAPI)
			assert.Zero(t, relayCalls)
		})
	}
}

// signedVolcAssetRouterRequestFor signs a request with an arbitrary method.
func signedVolcAssetRouterRequestFor(t *testing.T, token *model.Token, method, target string, body []byte) *http.Request {
	t.Helper()
	request := httptest.NewRequest(method, target, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-SDK-Client", "official-go-sdk")
	require.NoError(t, volcasset.SignRequest(request, body, volcasset.SignConfig{
		AccessKey: *token.VolcAccessKey, SecretKey: *token.VolcSecretKey,
		Region: "cn-beijing", Service: "dramart", Version: "2026-01-12", Now: time.Now().UTC(),
		SignedHeaders: []string{"content-type", "host", "x-content-sha256", "x-date", "x-sdk-client"},
	}))
	return request
}

func TestVolcAssetRootBodyMethodsRelayLikePost(t *testing.T) {
	for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			token, _ := setupVolcAssetRouterTest(t)
			previousModelPrice := ratio_setting.ModelPrice2JSONString()
			require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"seedance-assets":0}`))
			t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(previousModelPrice)) })
			engine := gin.New()
			relayCalls := 0
			SetVolcAssetRouter(engine, func(c *gin.Context) {
				relayCalls++
				c.Status(http.StatusNoContent)
			})
			request := signedVolcAssetRouterRequestFor(t, token, method, "/?Action=ListAssetGroups&Version=2026-01-12", []byte(`{"Filter":{"GroupType":"AIGC"}}`))
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			assert.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
			assert.Equal(t, 1, relayCalls)
		})
	}
}

func TestVolcAssetRootOptionsMatchesOfficial(t *testing.T) {
	_, _ = setupVolcAssetRouterTest(t)
	engine := gin.New()
	SetVolcAssetRouter(engine, func(c *gin.Context) { c.Status(http.StatusNoContent) })
	request := httptest.NewRequest(http.MethodOptions, "/", nil)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	assert.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"CodeN":100022`)
	assert.Contains(t, response.Body.String(), `"Code":"OptionRequest"`)
	assert.Contains(t, response.Body.String(), `"Message":"This is options Request."}`)
	assert.NotContains(t, response.Body.String(), `"Action":`)
	assert.Empty(t, response.Header().Get("Access-Control-Allow-Origin"))

	request.Header.Set("Origin", "https://example.com")
	response = httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	assert.Equal(t, http.StatusOK, response.Code)
	assert.Equal(t, "*", response.Header().Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "GET, POST, OPTIONS", response.Header().Get("Access-Control-Allow-Methods"))
	assert.Contains(t, response.Header().Get("Access-Control-Allow-Headers"), "X-Content-Sha256")
}

func TestVolcAssetResponseHeadersMatchOfficialClasses(t *testing.T) {
	_, _ = setupVolcAssetRouterTest(t)
	engine := gin.New()
	engine.Use(middleware.RequestId(), middleware.Version())
	SetVolcAssetRouter(engine, func(c *gin.Context) { c.Status(http.StatusNoContent) })

	// Gateway error (missing auth): X-Tt-Logid mirrors the body RequestId and
	// the NewAPI identifying headers are removed.
	request := httptest.NewRequest(http.MethodPost, "/?Action=ListAssetGroups&Version=2026-01-12", nil)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	assert.Equal(t, http.StatusBadRequest, response.Code)
	assert.Empty(t, response.Header().Get("Vary"), "official 400/401 replies carry no Vary")
	assert.Empty(t, response.Header().Get("X-Oneapi-Request-Id"))
	assert.Empty(t, response.Header().Get("X-New-Api-Version"))
	assert.Empty(t, response.Header().Get("Access-Control-Allow-Origin"))
	var envelope struct {
		ResponseMetadata struct {
			RequestId string `json:"RequestId"`
		} `json:"ResponseMetadata"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &envelope))
	// Header names are compared literally: the official gateway emits
	// "X-Tt-Logid" for gateway errors and "X-TT-LOGID" for business replies.
	assert.Equal(t, []string{envelope.ResponseMetadata.RequestId}, response.Header()["X-Tt-Logid"])
	assert.NotContains(t, response.Header(), "X-TT-LOGID")

	// Business error (no CodeN) carries X-TT-LOGID and, with Origin,
	// Access-Control-Allow-Origin: * like the official service.
	businessEngine := gin.New()
	businessEngine.POST("/volc-business", func(c *gin.Context) {
		volcasset.SetInbound(c, volcasset.Inbound{Action: "ListAssetGroups", Version: "2024-01-01", Service: "ark", Region: volcasset.DefaultRegion})
		volcasset.WriteError(c, http.StatusBadRequest, "MissingParameter.Filter", "The required parameter Filter is missing.")
	})
	request = httptest.NewRequest(http.MethodPost, "/volc-business", nil)
	request.Header.Set("Origin", "https://example.com")
	response = httptest.NewRecorder()
	businessEngine.ServeHTTP(response, request)
	assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), "MissingParameter.Filter")
	assert.Equal(t, "*", response.Header().Get("Access-Control-Allow-Origin"))
	assert.Empty(t, response.Header().Get("Vary"))
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &envelope))
	assert.Equal(t, []string{envelope.ResponseMetadata.RequestId}, response.Header()["X-TT-LOGID"])
	assert.NotContains(t, response.Header(), "X-Tt-Logid")
}

func TestVolcAssetVaryFollowsOfficialStatusRule(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		status   int
		wantVary bool
	}{{http.StatusOK, true}, {http.StatusForbidden, true}, {http.StatusNotFound, true}, {http.StatusBadRequest, false}, {http.StatusUnauthorized, false}} {
		engine := gin.New()
		engine.POST("/vary", func(c *gin.Context) {
			volcasset.SetInbound(c, volcasset.Inbound{Action: "GetAssetGroup", Version: "2024-01-01", Service: "ark", Region: volcasset.DefaultRegion})
			volcasset.WriteError(c, tc.status, "NotFound.group_id", "probe")
		})
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/vary", nil))
		if tc.wantVary {
			assert.Equal(t, "Accept-Encoding", response.Header().Get("Vary"), "status %d", tc.status)
		} else {
			assert.Empty(t, response.Header().Get("Vary"), "status %d", tc.status)
		}
	}
}
