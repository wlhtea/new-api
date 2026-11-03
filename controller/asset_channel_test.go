package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/volcasset"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupVolcAssetProbeTest(t *testing.T) {
	t.Helper()
	previousDB := model.DB
	previousLogDB := model.LOG_DB
	previousRedis := common.RedisEnabled
	previousMemory := common.MemoryCacheEnabled
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.AutoMigrate(&model.User{}, &model.Log{}))
	require.NoError(t, database.Create(&model.User{Id: 4201, Username: "probe-user", Group: "default", Status: common.UserStatusEnabled}).Error)
	model.DB = database
	model.LOG_DB = database
	common.RedisEnabled = false
	common.MemoryCacheEnabled = false
	t.Cleanup(func() {
		model.DB = previousDB
		model.LOG_DB = previousLogDB
		common.RedisEnabled = previousRedis
		common.MemoryCacheEnabled = previousMemory
		sqlDB, dbErr := database.DB()
		if dbErr == nil {
			_ = sqlDB.Close()
		}
	})
}

func TestChannelVolcAssetProbeReadOnlyFallbackAndErrors(t *testing.T) {
	tests := []struct {
		name        string
		listCode    string
		getCode     string
		listStatus  int
		getStatus   int
		wantActions []string
		wantErr     string
	}{
		{name: "missing list uses fake get and accepts resource not found", listCode: "InvalidAction", getCode: "ResourceNotFound", getStatus: http.StatusNotFound, wantActions: []string{"ArkListAssetGroups", "ArkGetAssetGroup"}},
		{name: "http missing list uses fake get", listCode: "", listStatus: http.StatusNotFound, getCode: "ResourceNotFound", wantActions: []string{"ArkListAssetGroups", "ArkGetAssetGroup"}},
		{name: "fake get permission failure is not a valid credential", listCode: "InvalidAction", getCode: "AccessDenied", wantActions: []string{"ArkListAssetGroups", "ArkGetAssetGroup"}, wantErr: "AccessDenied"},
		{name: "list permission failure never falls back", listCode: "AccessDenied", wantActions: []string{"ArkListAssetGroups"}, wantErr: "AccessDenied"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupVolcAssetProbeTest(t)
			var actions []string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				action := r.URL.Query().Get("Action")
				actions = append(actions, action)
				assert.NotContains(t, action, "Create")
				code := tt.listCode
				status := tt.listStatus
				if action == "ArkGetAssetGroup" {
					code = tt.getCode
					status = tt.getStatus
					var payload map[string]any
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
					assert.Equal(t, "newapi-volc-asset-probe-nonexistent", payload["Id"])
				}
				if status != 0 {
					w.WriteHeader(status)
				}
				_, _ = w.Write([]byte(fmt.Sprintf(`{"ResponseMetadata":{"Error":{"Code":%q,"Message":"probe error"}}}`, code)))
			}))
			defer upstream.Close()
			channel := &model.Channel{Type: constant.ChannelTypeVolcAssets, Key: "probe-ak|probe-sk", BaseURL: &upstream.URL, OtherInfo: `{"protocol":"dramart"}`}

			result := testChannel(context.Background(), channel, 4201, "seedance-assets", "", false)

			assert.Equal(t, tt.wantActions, actions)
			if tt.wantErr == "" {
				assert.NoError(t, result.localErr)
			} else {
				if assert.Error(t, result.localErr) {
					assert.Contains(t, result.localErr.Error(), tt.wantErr)
				}
			}
		})
	}
}

func TestChannelVolcAssetDramartProbeUsesOnlyReadList(t *testing.T) {
	setupVolcAssetProbeTest(t)
	previousModelPrice := ratio_setting.ModelPrice2JSONString()
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"seedance-assets":0}`))
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(previousModelPrice)) })
	var actions []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actions = append(actions, r.URL.Query().Get("Action"))
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, "2026-01-12", r.URL.Query().Get("Version"))
		var payload map[string]any
		assert.NoError(t, json.Unmarshal(body, &payload))
		assert.Equal(t, "probe-project", payload["ProjectName"])
		assert.Equal(t, float64(1), payload["PageSize"])
		assert.NotContains(t, payload, "model")
		auth, err := volcasset.ParseAuthorization(r.Header.Get("Authorization"))
		if assert.NoError(t, err) {
			assert.Equal(t, "probe-ak", auth.AccessKey)
			assert.Equal(t, "dramart", auth.Scope.Service)
			assert.NoError(t, volcasset.VerifyRequest(r, body, auth, "probe-sk", volcasset.VerifyConfig{
				AccessKey: "probe-ak", Region: "cn-beijing", Service: "dramart", Version: "2026-01-12", Now: time.Now(),
			}))
		}
		_, _ = w.Write([]byte(`{"Result":{"Items":[]}}`))
	}))
	defer upstream.Close()

	channel := &model.Channel{
		Type:      constant.ChannelTypeVolcAssets,
		Key:       "probe-ak|probe-sk",
		BaseURL:   &upstream.URL,
		OtherInfo: `{"protocol":"dramart","project_name":"probe-project"}`,
	}
	result := testChannel(context.Background(), channel, 4201, "seedance-assets", "", false)

	require.NoError(t, result.localErr)
	require.Nil(t, result.newAPIError)
	assert.Equal(t, []string{"ArkListAssetGroups"}, actions)
	assert.NotContains(t, actions, "ArkCreateAsset")
	assert.NotContains(t, actions, "CreateAsset")
}
