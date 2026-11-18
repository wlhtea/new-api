package router

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/volcasset"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setVolcAssetOwnerTestPrice(t *testing.T, price string) {
	t.Helper()
	previousModelPrice := ratio_setting.ModelPrice2JSONString()
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(price))
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(previousModelPrice)) })
}

func serveVolcAssetOwnerBearer(action, tokenKey string, body []byte) *httptest.ResponseRecorder {
	engine := gin.New()
	engine.Use(middleware.BodyStorageCleanup())
	SetRelayRouter(engine)
	request := httptest.NewRequest(http.MethodPost, "/v1/assets/"+action, bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer sk-"+tokenKey)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	return response
}

func createVolcAssetOwnerToken(t *testing.T, id, userID int, key, group string) *model.Token {
	t.Helper()
	token := &model.Token{
		Id: id, UserId: userID, Key: key, Name: "asset owner matrix", Group: group,
		Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true,
		ModelLimitsEnabled: true, ModelLimits: middleware.VolcAssetRoutingModel,
	}
	require.NoError(t, model.DB.Create(token).Error)
	return token
}

func recordVolcAssetOwnerResources(t *testing.T, token *model.Token, channel *model.Channel, backendID, projectName, groupID, assetID string) {
	t.Helper()
	require.NoError(t, model.RecordAssetResourceWithTx(model.DB, &model.AssetResource{
		UserID: token.UserId, CreatorTokenID: token.Id, ChannelID: channel.Id,
		BackendID: backendID, ProjectName: projectName,
		ResourceType: model.AssetResourceTypeGroup, ResourceID: groupID,
	}))
	require.NoError(t, model.RecordAssetResourceWithTx(model.DB, &model.AssetResource{
		UserID: token.UserId, CreatorTokenID: token.Id, ChannelID: channel.Id,
		BackendID: backendID, ProjectName: projectName,
		ResourceType: model.AssetResourceTypeAsset, ResourceID: assetID, GroupID: groupID,
	}))
}

func TestVolcAssetOwnerReadWriteRequiresExactUserScope(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	channel.Key = "owner-ak|owner-sk"
	channel.Setting = common.GetPointer[string](`{"allow_asset_update":true,"allow_asset_delete":true}`)

	require.NoError(t, model.DB.Create(&model.User{
		Id: 4301, Username: "foreign-asset-user", Role: common.RoleCommonUser,
		Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, Quota: 1000000, AffCode: "foreign-aff",
		Setting: `{"billing_preference":"wallet_only"}`,
	}).Error)
	foreignToken := createVolcAssetOwnerToken(t, 4301, 4301, "foreignapikey", "default")
	recordVolcAssetOwnerResources(t, foreignToken, channel, "router-backend", "router-project", "group-20990101120000-frg01", "asset-20990101120000-frg01")
	sameUserToken := createVolcAssetOwnerToken(t, 4202, token.UserId, "secondapikey", "default")

	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls++
		_, _ = w.Write([]byte(`{"Result":{}}`))
	}))
	defer upstream.Close()
	channel.BaseURL = &upstream.URL
	require.NoError(t, model.DB.Save(channel).Error)

	actions := []struct {
		name      string
		ownedID   string
		foreignID string
		missingID string
		notFound  string
	}{
		{name: "GetAssetGroup", ownedID: "group-20990101120000-g0001", foreignID: "group-20990101120000-frg01", missingID: "group-20990101120000-mis01", notFound: "NotFound.group_id"},
		{name: "UpdateAssetGroup", ownedID: "group-20990101120000-g0001", foreignID: "group-20990101120000-frg01", missingID: "group-20990101120000-mis01", notFound: "NotFound.group_id"},
		{name: "DeleteAssetGroup", ownedID: "group-20990101120000-g0001", foreignID: "group-20990101120000-frg01", missingID: "group-20990101120000-mis01", notFound: "NotFound.group_id"},
		{name: "GetAsset", ownedID: "asset-20990101120000-a0001", foreignID: "asset-20990101120000-frg01", missingID: "asset-20990101120000-mis01", notFound: "NotFound.asset_id"},
		{name: "UpdateAsset", ownedID: "asset-20990101120000-a0001", foreignID: "asset-20990101120000-frg01", missingID: "asset-20990101120000-mis01", notFound: "NotFound.asset_id"},
		{name: "DeleteAsset", ownedID: "asset-20990101120000-a0001", foreignID: "asset-20990101120000-frg01", missingID: "asset-20990101120000-mis01", notFound: "NotFound.asset_id"},
	}
	for _, action := range actions {
		t.Run(action.name, func(t *testing.T) {
			tests := []struct {
				name         string
				tokenKey     string
				id           string
				projectName  string
				wantStatus   int
				wantUpstream int
			}{
				{name: "creator token", tokenKey: token.Key, id: action.ownedID, wantStatus: http.StatusOK, wantUpstream: 1},
				{name: "same user another token", tokenKey: sameUserToken.Key, id: action.ownedID, wantStatus: http.StatusOK, wantUpstream: 1},
				{name: "different user", tokenKey: foreignToken.Key, id: action.ownedID, wantStatus: http.StatusNotFound},
				{name: "foreign resource", tokenKey: token.Key, id: action.foreignID, wantStatus: http.StatusNotFound},
				{name: "unregistered resource", tokenKey: token.Key, id: action.missingID, wantStatus: http.StatusNotFound},
				{name: "forged project", tokenKey: token.Key, id: action.ownedID, projectName: "forged-project", wantStatus: http.StatusForbidden},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					upstreamCalls = 0
					body := []byte(fmt.Sprintf(`{"model":"seedance-assets","Id":%q}`, tt.id))
					if tt.projectName != "" {
						body = []byte(fmt.Sprintf(`{"model":"seedance-assets","Id":%q,"ProjectName":%q}`, tt.id, tt.projectName))
					}
					response := serveVolcAssetOwnerBearer(action.name, tt.tokenKey, body)
					assert.Equal(t, tt.wantStatus, response.Code, response.Body.String())
					assert.Equal(t, tt.wantUpstream, upstreamCalls)
					if tt.wantStatus == http.StatusNotFound {
						assert.Contains(t, response.Body.String(), `"Code":"`+action.notFound+`"`)
						assert.NotContains(t, response.Body.String(), "upstream")
					}
					if tt.wantStatus == http.StatusForbidden {
						assert.Contains(t, response.Body.String(), `"Code":"AccessDenied"`)
						assert.NotContains(t, response.Body.String(), "upstream")
					}
				})
			}
		})
	}
}

func TestVolcAssetOwnerRejectsCrossChannelAndBackend(t *testing.T) {
	token, firstChannel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	secondaryToken := createVolcAssetOwnerToken(t, 4202, token.UserId, "secondaryapikey", "default")
	firstChannel.Status = common.ChannelStatusManuallyDisabled
	require.NoError(t, model.DB.Save(firstChannel).Error)
	require.NoError(t, model.DB.Where("channel_id = ?", firstChannel.Id).Delete(&model.Ability{}).Error)
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls++
		_, _ = w.Write([]byte(`{"Result":{}}`))
	}))
	defer upstream.Close()
	secondaryChannel := &model.Channel{
		Id: 4202, Type: constant.ChannelTypeVolcAssets, Key: "secondary-ak|secondary-sk", BaseURL: &upstream.URL,
		Status: common.ChannelStatusEnabled, Name: "secondary assets", Models: middleware.VolcAssetRoutingModel,
		Group: "default", OtherInfo: `{"protocol":"ark","project_name":"secondary-project","backend_id":"secondary-backend"}`,
	}
	require.NoError(t, model.DB.Create(secondaryChannel).Error)
	require.NoError(t, secondaryChannel.AddAbilities(model.DB))

	response := serveVolcAssetOwnerBearer("GetAsset", secondaryToken.Key, []byte(`{"model":"seedance-assets","Id":"asset-20990101120000-a0001"}`))

	assert.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"Code":"NotFound.asset_id"`)
	assert.Zero(t, upstreamCalls)
}

func TestVolcAssetCreateAssetOwnerPrecheckRejectsForeignAndMissingGroup(t *testing.T) {
	for _, tc := range []struct {
		name         string
		groupID      string
		foreignGroup bool
	}{
		{name: "unregistered group", groupID: "group-20990101120000-mis04"},
		{name: "foreign group", groupID: "group-20990101120000-frg01", foreignGroup: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, channel := setupVolcAssetRouterTest(t)
			setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
			if tc.foreignGroup {
				require.NoError(t, model.DB.Create(&model.User{
					Id: 4301, Username: "create-foreign-user", Role: common.RoleCommonUser,
					Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, Quota: 1000000, AffCode: "create-foreign-aff",
					Setting: `{"billing_preference":"wallet_only"}`,
				}).Error)
				foreignToken := createVolcAssetOwnerToken(t, 4301, 4301, "createforeignkey", "default")
				require.NoError(t, model.RecordAssetResourceWithTx(model.DB, &model.AssetResource{
					UserID: foreignToken.UserId, CreatorTokenID: foreignToken.Id, ChannelID: channel.Id,
					BackendID: "router-backend", ProjectName: "router-project",
					ResourceType: model.AssetResourceTypeGroup, ResourceID: tc.groupID,
				}))
			}
			upstreamCalls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				upstreamCalls++
				_, _ = w.Write([]byte(`{"Result":{"Id":"asset-20990101120000-mnr01"}}`))
			}))
			defer upstream.Close()
			channel.BaseURL = &upstream.URL
			channel.Key = "create-ak|create-sk"
			require.NoError(t, model.DB.Save(channel).Error)

			response := serveVolcAssetOwnerBearer("CreateAsset", token.Key, []byte(fmt.Sprintf(`{"model":"seedance-assets","GroupId":%q,"URL":"https://example.invalid/a.jpg","AssetType":"Image"}`, tc.groupID)))

			assert.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
			assert.Contains(t, response.Body.String(), `"Code":"NotFound.group_id"`)
			assert.Zero(t, upstreamCalls)
			var logs int64
			require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&logs).Error)
			assert.Zero(t, logs)
			var assets int64
			require.NoError(t, model.DB.Model(&model.AssetResource{}).Where("resource_id = ?", "asset-20990101120000-mnr01").Count(&assets).Error)
			assert.Zero(t, assets)
		})
	}
}

func TestVolcAssetCreateAssetOwnerPinsOriginalChannel(t *testing.T) {
	token, originalChannel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	originalCalls := 0
	originalUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		originalCalls++
		_, _ = w.Write([]byte(`{"Result":{"Id":"asset-20990101120000-pin01"}}`))
	}))
	defer originalUpstream.Close()
	originalChannel.BaseURL = &originalUpstream.URL
	originalChannel.Key = "original-ak|original-sk"
	originalChannel.Priority = common.GetPointer[int64](0)
	require.NoError(t, model.DB.Save(originalChannel).Error)

	selectedCalls := 0
	selectedUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		selectedCalls++
		_, _ = w.Write([]byte(`{"Result":{"Id":"asset-20990101120000-wrg01"}}`))
	}))
	defer selectedUpstream.Close()
	selectedChannel := &model.Channel{
		Id: 4202, Type: constant.ChannelTypeVolcAssets, Key: "selected-ak|selected-sk", BaseURL: &selectedUpstream.URL,
		Status: common.ChannelStatusEnabled, Name: "higher priority assets", Models: middleware.VolcAssetRoutingModel,
		Group: "default", Priority: common.GetPointer[int64](100),
		OtherInfo: `{"protocol":"ark","project_name":"router-project","backend_id":"router-backend"}`,
	}
	require.NoError(t, model.DB.Create(selectedChannel).Error)
	require.NoError(t, selectedChannel.AddAbilities(model.DB))

	response := serveVolcAssetOwnerBearer("CreateAsset", token.Key, []byte(`{"model":"seedance-assets","GroupId":"group-20990101120000-g0001","URL":"https://example.invalid/a.jpg","AssetType":"Image"}`))

	assert.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Equal(t, 1, originalCalls)
	assert.Zero(t, selectedCalls)
	var stored model.AssetResource
	require.NoError(t, model.DB.Where("resource_type = ? AND resource_id = ?", model.AssetResourceTypeAsset, "asset-20990101120000-pin01").Take(&stored).Error)
	assert.Equal(t, originalChannel.Id, stored.ChannelID)
}

func TestVolcAssetCreateAssetOwnerWritesInExplicitTransaction(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Result":{"Id":"asset-20990101120000-txn01"}}`))
	}))
	defer upstream.Close()
	channel.BaseURL = &upstream.URL
	channel.Key = "transaction-ak|transaction-sk"
	require.NoError(t, model.DB.Save(channel).Error)

	checked := false
	require.NoError(t, model.DB.Callback().Create().Before("gorm:create").Register("test:asset_ownership_requires_transaction", func(tx *gorm.DB) {
		if tx.Statement.Table != "asset_resources" {
			return
		}
		resource, ok := tx.Statement.Dest.(*model.AssetResource)
		if !ok || resource.ResourceType != model.AssetResourceTypeAsset || resource.ResourceID != "asset-20990101120000-txn01" {
			return
		}
		checked = true
		_, inTransaction := tx.Statement.ConnPool.(gorm.TxCommitter)
		assert.True(t, inTransaction, "asset ownership must be written in an explicit DB transaction")
	}))

	response := serveVolcAssetOwnerBearer("CreateAsset", token.Key, []byte(`{"model":"seedance-assets","GroupId":"group-20990101120000-g0001","URL":"https://example.invalid/a.jpg","AssetType":"Image"}`))

	assert.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.True(t, checked)
}

func TestVolcAssetCreateAssetOwnerRechecksDeletedParentAfterUpstream(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	require.NoError(t, model.DB.Where("resource_type = ? AND group_id = ?", model.AssetResourceTypeAsset, "group-20990101120000-g0001").Delete(&model.AssetResource{}).Error)
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls++
		require.NoError(t, model.DB.Where("resource_type = ? AND resource_id = ?", model.AssetResourceTypeGroup, "group-20990101120000-g0001").Delete(&model.AssetResource{}).Error)
		_, _ = w.Write([]byte(`{"Result":{"Id":"asset-20990101120000-orpn1"}}`))
	}))
	defer upstream.Close()
	channel.BaseURL = &upstream.URL
	channel.Key = "post-check-ak|post-check-sk"
	require.NoError(t, model.DB.Save(channel).Error)

	response := serveVolcAssetOwnerBearer("CreateAsset", token.Key, []byte(`{"model":"seedance-assets","GroupId":"group-20990101120000-g0001","URL":"https://example.invalid/a.jpg","AssetType":"Image"}`))

	assert.Equal(t, http.StatusInternalServerError, response.Code, response.Body.String())
	assert.Equal(t, 1, upstreamCalls)
	var assets int64
	require.NoError(t, model.DB.Model(&model.AssetResource{}).Where("resource_id = ?", "asset-20990101120000-orpn1").Count(&assets).Error)
	assert.Zero(t, assets)
}

func TestVolcAssetCreateAssetGroupOwnerRecordsOwnership(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Result":{"Id":"group-20990101120000-new01"}}`))
	}))
	defer upstream.Close()
	channel.BaseURL = &upstream.URL
	channel.Key = "create-group-ak|create-group-sk"
	require.NoError(t, model.DB.Save(channel).Error)

	response := serveVolcAssetOwnerBearer("CreateAssetGroup", token.Key, []byte(`{"model":"seedance-assets","Name":"created group"}`))

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var stored model.AssetResource
	require.NoError(t, model.DB.Where("resource_type = ? AND resource_id = ?", model.AssetResourceTypeGroup, "group-20990101120000-new01").Take(&stored).Error)
	assert.Equal(t, token.UserId, stored.UserID)
	assert.Equal(t, token.Id, stored.CreatorTokenID)
	assert.Equal(t, channel.Id, stored.ChannelID)
	assert.Equal(t, "router-backend", stored.BackendID)
	assert.Equal(t, "router-project", stored.ProjectName)
	assert.Empty(t, stored.GroupID)

	secondToken := createVolcAssetOwnerToken(t, 4202, token.UserId, "groupsecondkey", "default")
	getResponse := serveVolcAssetOwnerBearer("GetAssetGroup", secondToken.Key, []byte(`{"model":"seedance-assets","Id":"group-20990101120000-new01"}`))
	assert.Equal(t, http.StatusOK, getResponse.Code, getResponse.Body.String())
}

func TestVolcAssetCreateAssetGroupOwnerMissingIDFailsClosed(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Result":{}}`))
	}))
	defer upstream.Close()
	channel.BaseURL = &upstream.URL
	channel.Key = "create-group-ak|create-group-sk"
	require.NoError(t, model.DB.Save(channel).Error)

	response := serveVolcAssetOwnerBearer("CreateAssetGroup", token.Key, []byte(`{"model":"seedance-assets","Name":"missing id"}`))

	assert.Equal(t, http.StatusBadGateway, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"Code":"UpstreamResponseFailed"`)
	var audit model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ?", "volc_asset.create_asset_group_orphan").Take(&audit).Error)
	assert.Equal(t, token.UserId, audit.UserId)
	assert.False(t, audit.Success)
}

func TestVolcAssetCreateAssetGroupOwnerWriteFailureFailsClosed(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Result":{"Id":"group-20990101120000-wrf01"}}`))
	}))
	defer upstream.Close()
	channel.BaseURL = &upstream.URL
	channel.Key = "create-group-ak|create-group-sk"
	require.NoError(t, model.DB.Save(channel).Error)
	require.NoError(t, model.DB.Exec(`CREATE TRIGGER reject_group_ownership BEFORE INSERT ON asset_resources
		WHEN NEW.resource_type = 'group' AND NEW.resource_id = 'group-20990101120000-wrf01'
		BEGIN SELECT RAISE(FAIL, 'forced group ownership failure'); END`).Error)

	response := serveVolcAssetOwnerBearer("CreateAssetGroup", token.Key, []byte(`{"model":"seedance-assets","Name":"write failure"}`))

	assert.Equal(t, http.StatusInternalServerError, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"Code":"AssetOwnershipRegistrationFailed"`)
	assert.NotContains(t, response.Body.String(), "group-20990101120000-wrf01")
	var groups int64
	require.NoError(t, model.DB.Model(&model.AssetResource{}).Where("resource_id = ?", "group-20990101120000-wrf01").Count(&groups).Error)
	assert.Zero(t, groups)
	var audit model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ?", "volc_asset.create_asset_group_orphan").Take(&audit).Error)
	assert.Equal(t, token.UserId, audit.UserId)
	assert.False(t, audit.Success)
	assert.Contains(t, audit.Content, `"resource_id":"group-20990101120000-wrf01"`)
	assert.Contains(t, audit.Content, `"action":"CreateAssetGroup"`)
	assert.Contains(t, audit.Content, fmt.Sprintf(`"channel_id":%d`, channel.Id))
	assert.NotContains(t, audit.Content, "create-group-ak")
	assert.NotContains(t, audit.Content, "create-group-sk")
	assert.NotContains(t, audit.Content, token.Key)
}

func TestVolcAssetOwnerListAssetGroupsFiltersBeforeUpstream(t *testing.T) {
	tests := []struct {
		name          string
		body          string
		wantForwarded []string
		wantUpstream  int
	}{
		{name: "requested IDs intersect ownership", body: `{"model":"seedance-assets","Filter":{"GroupType":"AIGC","GroupIds":["group-20990101120000-g0001","group-20990101120000-frg01","group-20990101120000-mis03"]},"PageSize":1,"PageNumber":2}`, wantForwarded: []string{"group-20990101120000-g0001"}, wantUpstream: 1},
		{name: "missing IDs generate owned filter", body: `{"model":"seedance-assets","Filter":{"GroupType":"AIGC"},"PageSize":50}`, wantForwarded: []string{"group-20990101120000-g0001", "group-20990101120000-g0002"}, wantUpstream: 1},
		{name: "empty intersection stays local", body: `{"model":"seedance-assets","Filter":{"GroupType":"AIGC","GroupIds":["group-20990101120000-frg01","missing"]},"PageSize":10}`, wantUpstream: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token, channel := setupVolcAssetRouterTest(t)
			setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
			recordVolcAssetOwnerResources(t, token, channel, "router-backend", "router-project", "group-20990101120000-g0002", "asset-20990101120000-a0002")
			require.NoError(t, model.DB.Create(&model.User{
				Id: 4301, Username: "list-group-foreign", Role: common.RoleCommonUser,
				Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, Quota: 1000000, AffCode: "list-group-aff",
				Setting: `{"billing_preference":"wallet_only"}`,
			}).Error)
			foreignToken := createVolcAssetOwnerToken(t, 4301, 4301, "listgroupforeign", "default")
			recordVolcAssetOwnerResources(t, foreignToken, channel, "router-backend", "router-project", "group-20990101120000-frg01", "asset-20990101120000-frg01")

			upstreamCalls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upstreamCalls++
				var payload struct {
					Filter struct {
						GroupIds   []string `json:"GroupIds"`
						PageSize   int      `json:"PageSize"`
						PageNumber int      `json:"PageNumber"`
					} `json:"Filter"`
					PageSize   int `json:"PageSize"`
					PageNumber int `json:"PageNumber"`
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
				assert.Equal(t, tt.wantForwarded, payload.Filter.GroupIds)
				_, _ = w.Write([]byte(`{"Result":{"Items":[{"Id":"group-20990101120000-g0001"},{"Id":"group-20990101120000-frg01"}],"PageNumber":2,"PageSize":1,"TotalCount":2}}`))
			}))
			defer upstream.Close()
			channel.BaseURL = &upstream.URL
			channel.Key = "list-group-ak|list-group-sk"
			require.NoError(t, model.DB.Save(channel).Error)

			response := serveVolcAssetOwnerBearer("ListAssetGroups", token.Key, []byte(tt.body))

			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			assert.Equal(t, tt.wantUpstream, upstreamCalls)
			assert.NotContains(t, response.Body.String(), "group-20990101120000-frg01")
			var payload struct {
				Result struct {
					Items      []map[string]any `json:"Items"`
					PageNumber int              `json:"PageNumber"`
					PageSize   int              `json:"PageSize"`
					TotalCount int              `json:"TotalCount"`
				} `json:"Result"`
			}
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
			assert.NotNil(t, payload.Result.Items)
			if tt.wantUpstream == 0 {
				assert.Zero(t, payload.Result.TotalCount)
			} else {
				assert.Equal(t, 2, payload.Result.TotalCount)
			}
			if tt.wantUpstream == 0 {
				assert.Empty(t, payload.Result.Items)
				assert.Equal(t, 10, payload.Result.PageSize)
			} else {
				require.Len(t, payload.Result.Items, 1)
				assert.Equal(t, "group-20990101120000-g0001", payload.Result.Items[0]["Id"])
			}
			var logs []model.Log
			require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).Find(&logs).Error)
			require.Len(t, logs, 1)
			assert.Zero(t, logs[0].Quota)
		})
	}
}

func TestVolcAssetOwnerListAssetsFiltersBeforeUpstream(t *testing.T) {
	tests := []struct {
		name          string
		body          string
		wantForwarded []string
		wantUpstream  int
	}{
		{name: "requested GroupIds intersect ownership", body: `{"model":"seedance-assets","Filter":{"GroupType":"AIGC","GroupIds":["group-20990101120000-g0001","group-20990101120000-frg01","missing"]},"PageSize":1,"PageNumber":2}`, wantForwarded: []string{"group-20990101120000-g0001"}, wantUpstream: 1},
		{name: "missing GroupIds generate owned filter", body: `{"model":"seedance-assets","Filter":{"GroupType":"AIGC"},"PageSize":50}`, wantForwarded: []string{"group-20990101120000-g0001", "group-20990101120000-g0002"}, wantUpstream: 1},
		{name: "non-official AssetIds key is ignored like upstream", body: `{"model":"seedance-assets","Filter":{"GroupType":"AIGC","AssetIds":["asset-20990101120000-frg01"]},"PageSize":1}`, wantForwarded: []string{"group-20990101120000-g0001", "group-20990101120000-g0002"}, wantUpstream: 1},
		{name: "foreign group stays local", body: `{"model":"seedance-assets","Filter":{"GroupType":"AIGC","GroupIds":["group-20990101120000-frg01"]},"PageSize":10}`, wantUpstream: 0},
		{name: "empty intersection stays local", body: `{"model":"seedance-assets","Filter":{"GroupType":"AIGC","GroupIds":["group-20990101120000-frg01","missing"]},"PageSize":10}`, wantUpstream: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token, channel := setupVolcAssetRouterTest(t)
			setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
			recordVolcAssetOwnerResources(t, token, channel, "router-backend", "router-project", "group-20990101120000-g0002", "asset-20990101120000-a0002")
			require.NoError(t, model.DB.Create(&model.User{
				Id: 4301, Username: "list-asset-foreign", Role: common.RoleCommonUser,
				Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, Quota: 1000000, AffCode: "list-asset-aff",
				Setting: `{"billing_preference":"wallet_only"}`,
			}).Error)
			foreignToken := createVolcAssetOwnerToken(t, 4301, 4301, "listassetforeign", "default")
			recordVolcAssetOwnerResources(t, foreignToken, channel, "router-backend", "router-project", "group-20990101120000-frg01", "asset-20990101120000-frg01")

			upstreamCalls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upstreamCalls++
				var payload struct {
					Filter struct {
						AssetIds []string `json:"AssetIds"`
						GroupIds []string `json:"GroupIds"`
						GroupId  string   `json:"GroupId"`
					} `json:"Filter"`
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
				assert.Nil(t, payload.Filter.AssetIds, "non-official filter keys must not be forwarded")
				assert.Equal(t, tt.wantForwarded, payload.Filter.GroupIds)
				_, _ = w.Write([]byte(`{"Result":{"Items":[{"Id":"asset-20990101120000-a0001","GroupId":"group-20990101120000-g0001"},{"Id":"asset-20990101120000-frg01","GroupId":"group-20990101120000-frg01"}],"PageNumber":2,"PageSize":1,"TotalCount":2}}`))
			}))
			defer upstream.Close()
			channel.BaseURL = &upstream.URL
			channel.Key = "list-asset-ak|list-asset-sk"
			require.NoError(t, model.DB.Save(channel).Error)

			response := serveVolcAssetOwnerBearer("ListAssets", token.Key, []byte(tt.body))

			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			assert.Equal(t, tt.wantUpstream, upstreamCalls)
			assert.NotContains(t, response.Body.String(), "asset-20990101120000-frg01")
			var payload struct {
				Result struct {
					Items      []map[string]any `json:"Items"`
					PageNumber int              `json:"PageNumber"`
					PageSize   int              `json:"PageSize"`
					TotalCount int              `json:"TotalCount"`
				} `json:"Result"`
			}
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
			assert.NotNil(t, payload.Result.Items)
			if tt.wantUpstream == 0 {
				assert.Zero(t, payload.Result.TotalCount)
			} else {
				assert.Equal(t, 2, payload.Result.TotalCount)
			}
			if tt.wantUpstream == 0 {
				assert.Empty(t, payload.Result.Items)
				assert.Equal(t, 10, payload.Result.PageSize)
			} else {
				require.Len(t, payload.Result.Items, 1)
				assert.Equal(t, "asset-20990101120000-a0001", payload.Result.Items[0]["Id"])
			}
			var logs []model.Log
			require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).Find(&logs).Error)
			require.Len(t, logs, 1)
			assert.Zero(t, logs[0].Quota)
		})
	}
}

func TestVolcAssetOwnerListFailsClosedWithoutReliableScope(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls++
		_, _ = w.Write([]byte(`{"Result":{"Items":[]}}`))
	}))
	defer upstream.Close()
	channel.BaseURL = &upstream.URL
	channel.Key = "list-scope-ak|list-scope-sk"
	channel.OtherInfo = `{"protocol":"ark"}`
	require.NoError(t, model.DB.Save(channel).Error)

	response := serveVolcAssetOwnerBearer("ListAssets", token.Key, []byte(`{"model":"seedance-assets","Filter":{"GroupType":"AIGC"}}`))

	assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	assert.Zero(t, upstreamCalls)
	var logs int64
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&logs).Error)
	assert.Zero(t, logs)
}

func TestVolcAssetOwnerRequiresExplicitModelPrice(t *testing.T) {
	tests := []struct {
		name         string
		priceJSON    string
		ratioJSON    string
		wantStatus   int
		wantUpstream int
		wantLogs     int
		wantQuota    int
	}{
		{name: "missing price and ratio with accept unset", priceJSON: `{}`, ratioJSON: `{}`, wantStatus: http.StatusBadRequest},
		{name: "ratio cannot replace explicit price", priceJSON: `{}`, ratioJSON: `{"seedance-assets":2}`, wantStatus: http.StatusBadRequest},
		{name: "explicit zero remains accepted once", priceJSON: `{"seedance-assets":0}`, ratioJSON: `{}`, wantStatus: http.StatusOK, wantUpstream: 1, wantLogs: 1, wantQuota: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token, channel := setupVolcAssetRouterTest(t)
			setVolcAssetOwnerTestPrice(t, tt.priceJSON)
			previousModelRatio := ratio_setting.ModelRatio2JSONString()
			require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(tt.ratioJSON))
			t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(previousModelRatio)) })
			require.NoError(t, model.DB.Model(&model.User{}).Where("id = ?", token.UserId).Updates(map[string]any{
				"quota": 20000000, "setting": `{"billing_preference":"wallet_only","accept_unset_model_ratio_model":true}`,
			}).Error)
			upstreamCalls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				upstreamCalls++
				_, _ = w.Write([]byte(`{"Result":{"Items":[]}}`))
			}))
			defer upstream.Close()
			channel.BaseURL = &upstream.URL
			channel.Key = "strict-price-ak|strict-price-sk"
			require.NoError(t, model.DB.Save(channel).Error)

			response := serveVolcAssetOwnerBearer("ListAssets", token.Key, []byte(`{"model":"seedance-assets","Filter":{"GroupType":"AIGC"}}`))

			assert.Equal(t, tt.wantStatus, response.Code, response.Body.String())
			assert.Equal(t, tt.wantUpstream, upstreamCalls)
			var logs []model.Log
			require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).Find(&logs).Error)
			require.Len(t, logs, tt.wantLogs)
			if tt.wantLogs == 0 {
				assert.Contains(t, response.Body.String(), "model_price_error")
			} else {
				assert.Equal(t, tt.wantQuota, logs[0].Quota)
			}
		})
	}
}

func TestVolcAssetOwnerNullBodyReturnsVolcBadRequest(t *testing.T) {
	for _, entry := range []string{"bearer-list", "bearer-create", "root-list"} {
		t.Run(entry, func(t *testing.T) {
			token, channel := setupVolcAssetRouterTest(t)
			setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
			upstreamCalls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				upstreamCalls++
				_, _ = w.Write([]byte(`{"Result":{}}`))
			}))
			defer upstream.Close()
			channel.BaseURL = &upstream.URL
			channel.Key = "null-body-ak|null-body-sk"
			require.NoError(t, model.DB.Save(channel).Error)

			engine := gin.New()
			engine.Use(middleware.BodyStorageCleanup())
			var request *http.Request
			switch entry {
			case "root-list":
				SetVideoRouter(engine)
				request = signedVolcAssetRouterRequest(t, token, "/?Action=ArkListAssets&Version=2026-01-12", []byte(`null`))
			case "bearer-create":
				SetRelayRouter(engine)
				request = httptest.NewRequest(http.MethodPost, "/v1/assets/CreateAssetGroup", bytes.NewReader([]byte(`null`)))
				request.Header.Set("Authorization", "Bearer sk-"+token.Key)
			default:
				SetRelayRouter(engine)
				request = httptest.NewRequest(http.MethodPost, "/v1/assets/ListAssets", bytes.NewReader([]byte(`null`)))
				request.Header.Set("Authorization", "Bearer sk-"+token.Key)
			}
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			assert.NotPanics(t, func() { engine.ServeHTTP(response, request) })

			assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
			assert.Contains(t, response.Body.String(), `"Code":"InvalidParameter.BodyFormat"`)
			assert.Zero(t, upstreamCalls)
			var logs int64
			require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&logs).Error)
			assert.Zero(t, logs)
		})
	}
}

func TestVolcAssetOwnerResponseSizeLimit(t *testing.T) {
	const maxResponseBytes = 8 << 20
	for _, tt := range []struct {
		name       string
		extraBytes int
		wantStatus int
	}{
		{name: "exact limit", wantStatus: http.StatusOK},
		{name: "one byte over limit", extraBytes: 1, wantStatus: http.StatusBadGateway},
	} {
		t.Run(tt.name, func(t *testing.T) {
			token, channel := setupVolcAssetRouterTest(t)
			setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
			prefix := []byte(`{"ResponseMetadata":{"RequestId":"size-limit","Action":"ListAssets","Version":"2024-01-01","Service":"ark","Region":"cn-beijing"},"Result":{"Items":[{"Id":"asset-20990101120000-a0001","GroupId":"group-20990101120000-g0001","Name":"`)
			suffix := []byte(`"}],"PageNumber":1,"PageSize":1,"TotalCount":1}}`)
			padding := maxResponseBytes + tt.extraBytes - len(prefix) - len(suffix)
			responsePayload := append(append(append([]byte{}, prefix...), bytes.Repeat([]byte("x"), padding)...), suffix...)
			require.Len(t, responsePayload, maxResponseBytes+tt.extraBytes)
			upstreamCalls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				upstreamCalls++
				_, _ = w.Write(responsePayload)
			}))
			defer upstream.Close()
			channel.BaseURL = &upstream.URL
			channel.Key = "response-limit-ak|response-limit-sk"
			require.NoError(t, model.DB.Save(channel).Error)

			response := serveVolcAssetOwnerBearer("ListAssets", token.Key, []byte(`{"model":"seedance-assets","Filter":{"GroupType":"AIGC"}}`))

			preview := response.Body.String()
			preview = preview[:min(len(preview), 512)]
			assert.Equal(t, tt.wantStatus, response.Code, preview)
			assert.Equal(t, 1, upstreamCalls)
			if tt.extraBytes > 0 {
				assert.Contains(t, response.Body.String(), `"Code":"UpstreamResponseTooLarge"`)
			} else {
				assert.Len(t, response.Body.Bytes(), maxResponseBytes)
			}
		})
	}
}

func TestVolcAssetOwnerListFiltersPartialErrorResponse(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{
			"ResponseMetadata":{"RequestId":"safe-request","Error":{"Code":"PartialFailure","Message":"partial upstream failure"}},
			"Result":{"Items":[
				{"Id":"asset-20990101120000-a0001","GroupId":"group-20990101120000-g0001","Name":"owned-name","Url":"https://owned.invalid/asset-id"},
				{"Id":"asset-20990101120000-frg01","GroupId":"group-20990101120000-frg01","Name":"foreign-secret-name","Url":"https://foreign.invalid/secret"}
			],"PageNumber":1,"PageSize":1,"TotalCount":2}}
		`))
	}))
	defer upstream.Close()
	channel.BaseURL = &upstream.URL
	channel.Key = "partial-error-ak|partial-error-sk"
	require.NoError(t, model.DB.Save(channel).Error)

	response := serveVolcAssetOwnerBearer("ListAssets", token.Key, []byte(`{"model":"seedance-assets","Filter":{"GroupType":"AIGC"},"PageSize":1}`))

	assert.Equal(t, http.StatusUnprocessableEntity, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), "asset-20990101120000-a0001")
	assert.Contains(t, response.Body.String(), `"Code":"PartialFailure"`)
	assert.NotContains(t, response.Body.String(), "asset-20990101120000-frg01")
	assert.NotContains(t, response.Body.String(), "foreign-secret-name")
	assert.NotContains(t, response.Body.String(), "https://foreign.invalid/secret")
}

func TestVolcAssetOwnerListSanitizesErrorMetadata(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{
			"ResponseMetadata":{"RequestId":"safe-request","Error":{"Code":"PartialFailure","Message":"foreign-asset foreign-secret-name https://foreign.invalid/secret"},"Debug":"asset-20990101120000-frg01"},
			"Result":{"Items":[],"Debug":"asset-20990101120000-frg01"},
			"Debug":"foreign-secret-name https://foreign.invalid/secret"
		}`))
	}))
	defer upstream.Close()
	channel.BaseURL = &upstream.URL
	channel.Key = "error-metadata-ak|error-metadata-sk"
	require.NoError(t, model.DB.Save(channel).Error)

	response := serveVolcAssetOwnerBearer("ListAssets", token.Key, []byte(`{"model":"seedance-assets","Filter":{"GroupType":"AIGC"}}`))

	assert.Equal(t, http.StatusUnprocessableEntity, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"Code":"PartialFailure"`)
	assert.Contains(t, response.Body.String(), `"RequestId":"safe-request"`)
	assert.NotContains(t, response.Body.String(), "asset-20990101120000-frg01")
	assert.NotContains(t, response.Body.String(), "foreign-secret-name")
	assert.NotContains(t, response.Body.String(), "https://foreign.invalid/secret")
	assert.NotContains(t, response.Body.String(), "Debug")
}

func TestVolcAssetOwnerListRejectsMalformedResponseShapes(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{name: "success missing result", status: http.StatusOK, body: `{"ResponseMetadata":{"RequestId":"safe-request"}}`},
		{name: "success null result", status: http.StatusOK, body: `{"Result":null}`},
		{name: "success missing items", status: http.StatusOK, body: `{"Result":{"TotalCount":1}}`},
		{name: "success item missing id", status: http.StatusOK, body: `{"Result":{"Items":[{"Name":"asset-20990101120000-a0001"}]}}`},
		{name: "error malformed result", status: http.StatusUnprocessableEntity, body: `{"ResponseMetadata":{"Error":{"Code":"PartialFailure"}},"Result":"asset-20990101120000-frg01"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token, channel := setupVolcAssetRouterTest(t)
			setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer upstream.Close()
			channel.BaseURL = &upstream.URL
			channel.Key = "malformed-list-ak|malformed-list-sk"
			require.NoError(t, model.DB.Save(channel).Error)

			response := serveVolcAssetOwnerBearer("ListAssets", token.Key, []byte(`{"model":"seedance-assets","Filter":{"GroupType":"AIGC"}}`))

			assert.Equal(t, http.StatusBadGateway, response.Code, response.Body.String())
			assert.NotContains(t, response.Body.String(), "asset-20990101120000-frg01")
		})
	}
}

func TestVolcAssetOwnerListPreservesSafeErrorWithoutResult(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"ResponseMetadata":{"RequestId":"safe-request","Error":{"Code":"PartialFailure","Message":"safe message"}}}`))
	}))
	defer upstream.Close()
	channel.BaseURL = &upstream.URL
	channel.Key = "safe-error-ak|safe-error-sk"
	require.NoError(t, model.DB.Save(channel).Error)

	response := serveVolcAssetOwnerBearer("ListAssets", token.Key, []byte(`{"model":"seedance-assets","Filter":{"GroupType":"AIGC"}}`))

	assert.Equal(t, http.StatusUnprocessableEntity, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"Code":"PartialFailure"`)
	assert.NotContains(t, response.Body.String(), `"Result"`)
}

func TestVolcAssetCreateAssetOwnerCannotPinChannelOutsideTokenGroup(t *testing.T) {
	token, originalChannel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	previousUsableGroups := setting.UserUsableGroups2JSONString()
	previousGroupRatios := ratio_setting.GroupRatio2JSONString()
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default","vip":"VIP"}`))
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"vip":1}`))
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(previousUsableGroups))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(previousGroupRatios))
	})

	originalCalls := 0
	originalUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		originalCalls++
		_, _ = w.Write([]byte(`{"Result":{"Id":"asset-20990101120000-xg001"}}`))
	}))
	defer originalUpstream.Close()
	originalChannel.BaseURL = &originalUpstream.URL
	originalChannel.Key = "default-ak|default-sk"
	originalChannel.Priority = common.GetPointer[int64](0)
	require.NoError(t, model.DB.Save(originalChannel).Error)

	vipCalls := 0
	vipUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		vipCalls++
		_, _ = w.Write([]byte(`{"Result":{"Id":"asset-20990101120000-vip01"}}`))
	}))
	defer vipUpstream.Close()
	vipChannel := &model.Channel{
		Id: 4202, Type: constant.ChannelTypeVolcAssets, Key: "vip-ak|vip-sk", BaseURL: &vipUpstream.URL,
		Status: common.ChannelStatusEnabled, Name: "VIP assets", Models: middleware.VolcAssetRoutingModel,
		Group: "vip", Priority: common.GetPointer[int64](100),
		OtherInfo: `{"protocol":"ark","project_name":"router-project","backend_id":"router-backend"}`,
	}
	require.NoError(t, model.DB.Create(vipChannel).Error)
	require.NoError(t, vipChannel.AddAbilities(model.DB))
	vipToken := createVolcAssetOwnerToken(t, 4202, token.UserId, "viponlyapikey", "vip")

	response := serveVolcAssetOwnerBearer("CreateAsset", vipToken.Key, []byte(`{"model":"seedance-assets","GroupId":"group-20990101120000-g0001","Name":"cross-group","URL":"https://example.invalid/a.jpg","AssetType":"Image"}`))

	assert.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
	assert.Zero(t, originalCalls)
	assert.Zero(t, vipCalls)
	var assets int64
	require.NoError(t, model.DB.Model(&model.AssetResource{}).Where("resource_id IN ?", []string{"asset-20990101120000-xg001", "asset-20990101120000-vip01"}).Count(&assets).Error)
	assert.Zero(t, assets)
	var successLogs int64
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&successLogs).Error)
	assert.Zero(t, successLogs)
}

func TestVolcAssetCreateAssetOwnerCannotPinChannelWithoutAssetModel(t *testing.T) {
	token, originalChannel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	originalCalls := 0
	originalUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		originalCalls++
		_, _ = w.Write([]byte(`{"Result":{"Id":"asset-20990101120000-uns01"}}`))
	}))
	defer originalUpstream.Close()
	originalChannel.BaseURL = &originalUpstream.URL
	originalChannel.Key = "unsupported-ak|unsupported-sk"
	originalChannel.Models = "unrelated-model"
	originalChannel.Priority = common.GetPointer[int64](0)
	require.NoError(t, model.DB.Save(originalChannel).Error)
	require.NoError(t, model.DB.Where("channel_id = ?", originalChannel.Id).Delete(&model.Ability{}).Error)
	require.NoError(t, originalChannel.AddAbilities(model.DB))

	selectedCalls := 0
	selectedUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		selectedCalls++
		_, _ = w.Write([]byte(`{"Result":{"Id":"asset-20990101120000-sel01"}}`))
	}))
	defer selectedUpstream.Close()
	selectedChannel := &model.Channel{
		Id: 4202, Type: constant.ChannelTypeVolcAssets, Key: "selected-model-ak|selected-model-sk", BaseURL: &selectedUpstream.URL,
		Status: common.ChannelStatusEnabled, Name: "supported assets", Models: middleware.VolcAssetRoutingModel,
		Group: "default", Priority: common.GetPointer[int64](100),
		OtherInfo: `{"protocol":"ark","project_name":"router-project","backend_id":"router-backend"}`,
	}
	require.NoError(t, model.DB.Create(selectedChannel).Error)
	require.NoError(t, selectedChannel.AddAbilities(model.DB))

	response := serveVolcAssetOwnerBearer("CreateAsset", token.Key, []byte(`{"model":"seedance-assets","GroupId":"group-20990101120000-g0001","Name":"unsupported-model","URL":"https://example.invalid/a.jpg","AssetType":"Image"}`))

	assert.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
	assert.Zero(t, originalCalls)
	assert.Zero(t, selectedCalls)
	var assets int64
	require.NoError(t, model.DB.Model(&model.AssetResource{}).Where("resource_id IN ?", []string{"asset-20990101120000-uns01", "asset-20990101120000-sel01"}).Count(&assets).Error)
	assert.Zero(t, assets)
	var successLogs int64
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&successLogs).Error)
	assert.Zero(t, successLogs)
}

func TestVolcAssetOwnerListAssetGroupsSupportsMoreThanOneBatch(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	for i := range 1000 {
		require.NoError(t, model.RecordAssetResourceWithTx(model.DB, &model.AssetResource{
			UserID: token.UserId, CreatorTokenID: token.Id, ChannelID: channel.Id,
			BackendID: "router-backend", ProjectName: "router-project",
			ResourceType: model.AssetResourceTypeGroup, ResourceID: fmt.Sprintf("group-20990101120000-b%03d", i),
		}))
	}

	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		var payload struct {
			Filter struct {
				GroupIds []string `json:"GroupIds"`
			} `json:"Filter"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
		assert.Len(t, payload.Filter.GroupIds, 1001)
		assert.Contains(t, payload.Filter.GroupIds, "group-20990101120000-g0001")
		assert.Contains(t, payload.Filter.GroupIds, "group-20990101120000-b999")
		_, _ = w.Write([]byte(`{"Result":{"Items":[{"Id":"group-20990101120000-g0001"}],"PageNumber":2,"PageSize":1,"TotalCount":1001}}`))
	}))
	defer upstream.Close()
	channel.BaseURL = &upstream.URL
	channel.Key = "batched-list-ak|batched-list-sk"
	require.NoError(t, model.DB.Save(channel).Error)

	response := serveVolcAssetOwnerBearer("ListAssetGroups", token.Key, []byte(`{"model":"seedance-assets","Filter":{"GroupType":"AIGC"},"PageNumber":2,"PageSize":1}`))

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Equal(t, 1, upstreamCalls)
	var payload struct {
		Result struct {
			Items      []map[string]any `json:"Items"`
			PageNumber int              `json:"PageNumber"`
			PageSize   int              `json:"PageSize"`
			TotalCount int              `json:"TotalCount"`
		} `json:"Result"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	assert.Len(t, payload.Result.Items, 1)
	assert.Equal(t, 2, payload.Result.PageNumber)
	assert.Equal(t, 1, payload.Result.PageSize)
	assert.Equal(t, 1001, payload.Result.TotalCount)
}

func TestVolcAssetListPreservesDistributorMultiKeyIndex(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		auth, err := volcasset.ParseAuthorization(r.Header.Get("Authorization"))
		require.NoError(t, err)
		assert.Equal(t, "list-ak-one", auth.AccessKey)
		_, _ = w.Write([]byte(`{"Result":{"Items":[],"TotalCount":0}}`))
	}))
	defer upstream.Close()
	channel.BaseURL = &upstream.URL
	channel.Key = "list-ak-zero|list-sk-zero\nlist-ak-one|list-sk-one"
	channel.ChannelInfo = model.ChannelInfo{
		IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling, MultiKeyPollingIndex: 1,
	}
	require.NoError(t, model.DB.Save(channel).Error)

	response := serveVolcAssetOwnerBearer("ListAssets", token.Key, []byte(`{"model":"seedance-assets","Filter":{"GroupType":"AIGC"}}`))

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Equal(t, 1, upstreamCalls)
	var entry model.Log
	require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).Take(&entry).Error)
	assert.Equal(t, channel.Id, entry.ChannelId)
	var other struct {
		AdminInfo struct {
			IsMultiKey    bool `json:"is_multi_key"`
			MultiKeyIndex int  `json:"multi_key_index"`
		} `json:"admin_info"`
	}
	require.NoError(t, json.Unmarshal([]byte(entry.Other), &other))
	assert.True(t, other.AdminInfo.IsMultiKey)
	assert.Equal(t, 1, other.AdminInfo.MultiKeyIndex)
}

func TestVolcAssetCreateAssetPinnedChannelLogsItsOwnMultiKeyIndex(t *testing.T) {
	token, originalChannel := setupVolcAssetRouterTest(t)
	setVolcAssetOwnerTestPrice(t, `{"seedance-assets":0}`)
	originalCalls := 0
	originalUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originalCalls++
		auth, err := volcasset.ParseAuthorization(r.Header.Get("Authorization"))
		require.NoError(t, err)
		assert.Equal(t, "original-ak-zero", auth.AccessKey)
		_, _ = w.Write([]byte(`{"Result":{"Id":"asset-20990101120000-pmk01"}}`))
	}))
	defer originalUpstream.Close()
	originalChannel.BaseURL = &originalUpstream.URL
	originalChannel.Key = "original-ak-zero|original-sk-zero\noriginal-ak-one|original-sk-one"
	originalChannel.Priority = common.GetPointer[int64](0)
	originalChannel.ChannelInfo = model.ChannelInfo{
		IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling, MultiKeyPollingIndex: 0,
	}
	require.NoError(t, model.DB.Save(originalChannel).Error)

	selectedCalls := 0
	selectedUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		selectedCalls++
		_, _ = w.Write([]byte(`{"Result":{"Id":"asset-20990101120000-wrg01"}}`))
	}))
	defer selectedUpstream.Close()
	selectedChannel := &model.Channel{
		Id: 4202, Type: constant.ChannelTypeVolcAssets, BaseURL: &selectedUpstream.URL,
		Key:    "selected-ak-zero|selected-sk-zero\nselected-ak-one|selected-sk-one",
		Status: common.ChannelStatusEnabled, Name: "selected multi-key assets", Models: middleware.VolcAssetRoutingModel,
		Group: "default", Priority: common.GetPointer[int64](100),
		OtherInfo: `{"protocol":"ark","project_name":"router-project","backend_id":"router-backend"}`,
		ChannelInfo: model.ChannelInfo{
			IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling, MultiKeyPollingIndex: 1,
		},
	}
	require.NoError(t, model.DB.Create(selectedChannel).Error)
	require.NoError(t, selectedChannel.AddAbilities(model.DB))

	response := serveVolcAssetOwnerBearer("CreateAsset", token.Key, []byte(`{"model":"seedance-assets","GroupId":"group-20990101120000-g0001","URL":"https://example.invalid/a.jpg","AssetType":"Image"}`))

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Equal(t, 1, originalCalls)
	assert.Zero(t, selectedCalls)
	var entry model.Log
	require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).Take(&entry).Error)
	assert.Equal(t, originalChannel.Id, entry.ChannelId)
	var other struct {
		AdminInfo struct {
			IsMultiKey    bool `json:"is_multi_key"`
			MultiKeyIndex int  `json:"multi_key_index"`
		} `json:"admin_info"`
	}
	require.NoError(t, json.Unmarshal([]byte(entry.Other), &other))
	assert.True(t, other.AdminInfo.IsMultiKey)
	assert.Equal(t, 0, other.AdminInfo.MultiKeyIndex)
}
