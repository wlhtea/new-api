package controller

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChannelHasSensitiveChanges(t *testing.T) {
	baseURL := "https://api.example.com"
	headerOverride := `{"Authorization":"Bearer {api_key}"}`
	origin := &model.Channel{
		Type:           1,
		Key:            "old-key",
		BaseURL:        &baseURL,
		HeaderOverride: &headerOverride,
		Models:         "gpt-4o",
		Group:          "default",
	}

	t.Run("non-sensitive routing fields", func(t *testing.T) {
		updated := PatchChannel{Channel: *origin}
		updated.Models = "gpt-4o,gpt-4o-mini"
		updated.Group = "vip"

		assert.False(t, channelHasSensitiveChanges(&updated, origin, map[string]any{
			"models": updated.Models,
			"group":  updated.Group,
		}))
	})

	t.Run("VolcAssets other_info sensitivity", func(t *testing.T) {
		tests := []struct {
			name             string
			originType       int
			updatedType      int
			originOtherInfo  string
			updatedOtherInfo string
			requestData      map[string]any
			want             bool
		}{
			{
				name:             "changed on an existing VolcAssets channel",
				originType:       64,
				updatedType:      64,
				originOtherInfo:  `{"protocol":"ark"}`,
				updatedOtherInfo: `{"protocol":"dramart"}`,
				requestData:      map[string]any{"other_info": `{"protocol":"dramart"}`},
				want:             true,
			},
			{
				name:             "changed when the updated channel is VolcAssets",
				originType:       1,
				updatedType:      64,
				originOtherInfo:  `{}`,
				updatedOtherInfo: `{"protocol":"dramart"}`,
				requestData:      map[string]any{"type": 64, "other_info": `{"protocol":"dramart"}`},
				want:             true,
			},
			{
				name:             "changed when the origin channel is VolcAssets",
				originType:       64,
				updatedType:      1,
				originOtherInfo:  `{"protocol":"ark"}`,
				updatedOtherInfo: `{}`,
				requestData:      map[string]any{"other_info": `{}`},
				want:             true,
			},
			{
				name:             "unchanged on a VolcAssets channel",
				originType:       64,
				updatedType:      64,
				originOtherInfo:  `{"protocol":"ark"}`,
				updatedOtherInfo: `{"protocol":"ark"}`,
				requestData:      map[string]any{"other_info": `{"protocol":"ark"}`},
				want:             false,
			},
			{
				name:             "semantic formatting still changes raw VolcAssets state",
				originType:       64,
				updatedType:      64,
				originOtherInfo:  "{\n  \"protocol\": \"ark\"\n}",
				updatedOtherInfo: `{"protocol":"ark"}`,
				requestData:      map[string]any{"other_info": `{"protocol":"ark"}`},
				want:             true,
			},
			{
				name:             "changed on another channel type remains non-sensitive",
				originType:       1,
				updatedType:      1,
				originOtherInfo:  `{}`,
				updatedOtherInfo: `{"status_reason":"manual"}`,
				requestData:      map[string]any{"other_info": `{"status_reason":"manual"}`},
				want:             false,
			},
			{
				name:             "omitted other_info does not use a zero value",
				originType:       64,
				updatedType:      64,
				originOtherInfo:  `{"protocol":"ark"}`,
				updatedOtherInfo: `{"protocol":"dramart"}`,
				requestData:      map[string]any{},
				want:             false,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				origin := &model.Channel{Type: tt.originType, OtherInfo: tt.originOtherInfo}
				updated := PatchChannel{Channel: model.Channel{
					Type:      tt.updatedType,
					OtherInfo: tt.updatedOtherInfo,
				}}
				assert.Equal(t, tt.want, channelHasSensitiveChanges(&updated, origin, tt.requestData))
			})
		}
	})

	t.Run("task plugin asset ownership other_info sensitivity", func(t *testing.T) {
		ptr := func(value string) *string { return &value }
		tests := []struct {
			name             string
			originType       int
			updatedType      int
			originSetting    *string
			updatedSetting   *string
			originOtherInfo  string
			updatedOtherInfo string
			want             bool
		}{
			{
				name:             "origin setting enforces ownership",
				originType:       61,
				updatedType:      61,
				originSetting:    ptr(`{"enforce_asset_ownership":true}`),
				updatedSetting:   ptr(`{"enforce_asset_ownership":true}`),
				originOtherInfo:  `{"status_reason":"old"}`,
				updatedOtherInfo: `{"status_reason":"new"}`,
				want:             true,
			},
			{
				name:             "updated setting enforces ownership",
				originType:       61,
				updatedType:      61,
				originSetting:    ptr(`{"enforce_asset_ownership":false}`),
				updatedSetting:   ptr(`{"enforce_asset_ownership":true}`),
				originOtherInfo:  `{"status_reason":"old"}`,
				updatedOtherInfo: `{"status_reason":"new"}`,
				want:             true,
			},
			{
				name:             "origin other_info contains backend scope",
				originType:       61,
				updatedType:      61,
				originSetting:    ptr(`{"enforce_asset_ownership":false}`),
				updatedSetting:   ptr(`{"enforce_asset_ownership":false}`),
				originOtherInfo:  `{"backend_id":"backend-a"}`,
				updatedOtherInfo: `{"status_reason":"new"}`,
				want:             true,
			},
			{
				name:             "updated other_info contains project scope",
				originType:       61,
				updatedType:      61,
				originSetting:    ptr(`{"enforce_asset_ownership":false}`),
				updatedSetting:   ptr(`{"enforce_asset_ownership":false}`),
				originOtherInfo:  `{"status_reason":"old"}`,
				updatedOtherInfo: `{"project_name":"project-a"}`,
				want:             true,
			},
			{
				name:             "empty scope keys still classify as asset configuration",
				originType:       61,
				updatedType:      61,
				originSetting:    ptr(`{"enforce_asset_ownership":false}`),
				updatedSetting:   ptr(`{"enforce_asset_ownership":false}`),
				originOtherInfo:  `{"backend_id":"","project_name":""}`,
				updatedOtherInfo: `{"status_reason":"new"}`,
				want:             true,
			},
			{
				name:             "explicit false without scope remains ordinary",
				originType:       61,
				updatedType:      61,
				originSetting:    ptr(`{"enforce_asset_ownership":false}`),
				updatedSetting:   ptr(`{"enforce_asset_ownership":false}`),
				originOtherInfo:  `{"status_reason":"old"}`,
				updatedOtherInfo: `{"status_reason":"new"}`,
				want:             false,
			},
			{
				name:             "unrelated historical task plugin remains ordinary",
				originType:       61,
				updatedType:      61,
				originOtherInfo:  `{"status_reason":"old"}`,
				updatedOtherInfo: `{"status_reason":"new"}`,
				want:             false,
			},
			{
				name:             "other channel types do not gain new restrictions",
				originType:       1,
				updatedType:      1,
				originSetting:    ptr(`{"enforce_asset_ownership":true}`),
				updatedSetting:   ptr(`{"enforce_asset_ownership":true}`),
				originOtherInfo:  `{"backend_id":"old"}`,
				updatedOtherInfo: `{"backend_id":"new"}`,
				want:             false,
			},
			{
				name:             "unchanged scoped other_info remains ordinary",
				originType:       61,
				updatedType:      61,
				originSetting:    ptr(`{"enforce_asset_ownership":true}`),
				updatedSetting:   ptr(`{"enforce_asset_ownership":true}`),
				originOtherInfo:  `{"backend_id":"backend-a"}`,
				updatedOtherInfo: `{"backend_id":"backend-a"}`,
				want:             false,
			},
			{
				name:             "semantic whitespace and key order changes remain ordinary",
				originType:       61,
				updatedType:      61,
				originSetting:    ptr(`{"enforce_asset_ownership":true}`),
				updatedSetting:   ptr(`{"enforce_asset_ownership":true}`),
				originOtherInfo:  "{\n  \"backend_id\": \"backend-a\",\n  \"project_name\": \"project-a\"\n}",
				updatedOtherInfo: `{"project_name":"project-a","backend_id":"backend-a"}`,
				want:             false,
			},
			{
				name:             "malformed origin setting fails closed",
				originType:       61,
				updatedType:      61,
				originSetting:    ptr(`{"enforce_asset_ownership":`),
				updatedSetting:   ptr(`{"enforce_asset_ownership":false}`),
				originOtherInfo:  `{"status_reason":"old"}`,
				updatedOtherInfo: `{"status_reason":"new"}`,
				want:             true,
			},
			{
				name:             "malformed updated setting fails closed",
				originType:       61,
				updatedType:      61,
				originSetting:    ptr(`{"enforce_asset_ownership":false}`),
				updatedSetting:   ptr(`{"enforce_asset_ownership":`),
				originOtherInfo:  `{"status_reason":"old"}`,
				updatedOtherInfo: `{"status_reason":"new"}`,
				want:             true,
			},
			{
				name:             "malformed origin other_info fails closed",
				originType:       61,
				updatedType:      61,
				originSetting:    ptr(`{"enforce_asset_ownership":false}`),
				updatedSetting:   ptr(`{"enforce_asset_ownership":false}`),
				originOtherInfo:  `{"backend_id":`,
				updatedOtherInfo: `{"status_reason":"new"}`,
				want:             true,
			},
			{
				name:             "malformed updated other_info fails closed",
				originType:       61,
				updatedType:      61,
				originSetting:    ptr(`{"enforce_asset_ownership":false}`),
				updatedSetting:   ptr(`{"enforce_asset_ownership":false}`),
				originOtherInfo:  `{"status_reason":"old"}`,
				updatedOtherInfo: `{"project_name":`,
				want:             true,
			},
			{
				name:             "malformed JSON on another channel type keeps legacy permission",
				originType:       1,
				updatedType:      1,
				originSetting:    ptr(`{`),
				updatedSetting:   ptr(`{`),
				originOtherInfo:  `{"status_reason":"old"}`,
				updatedOtherInfo: `{"status_reason":"new"}`,
				want:             false,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				origin := &model.Channel{
					Type:      tt.originType,
					Setting:   tt.originSetting,
					OtherInfo: tt.originOtherInfo,
				}
				updated := PatchChannel{Channel: model.Channel{
					Type:      tt.updatedType,
					Setting:   tt.updatedSetting,
					OtherInfo: tt.updatedOtherInfo,
				}}
				requestData := map[string]any{
					"type":       tt.updatedType,
					"setting":    tt.updatedSetting,
					"other_info": tt.updatedOtherInfo,
				}
				assert.Equal(t, tt.want, channelHasSensitiveChanges(&updated, origin, requestData))
			})
		}
	})

	t.Run("setting change", func(t *testing.T) {
		originSetting := `{"enforce_asset_ownership":true}`
		updatedSetting := `{"enforce_asset_ownership":false}`
		scopedOrigin := &model.Channel{Type: 61, Setting: &originSetting}
		updated := PatchChannel{Channel: *scopedOrigin}
		updated.Setting = &updatedSetting

		assert.True(t, channelHasSensitiveChanges(&updated, scopedOrigin, map[string]any{
			"setting": updatedSetting,
		}))
	})

	t.Run("key change", func(t *testing.T) {
		updated := PatchChannel{Channel: *origin}
		updated.Key = "new-key"

		assert.True(t, channelHasSensitiveChanges(&updated, origin, map[string]any{"key": updated.Key}))
	})

	t.Run("base url change", func(t *testing.T) {
		updated := PatchChannel{Channel: *origin}
		newBaseURL := "https://leak.example.com"
		updated.BaseURL = &newBaseURL

		assert.True(t, channelHasSensitiveChanges(&updated, origin, map[string]any{"base_url": newBaseURL}))
	})

	t.Run("header override change", func(t *testing.T) {
		updated := PatchChannel{Channel: *origin}
		newHeaderOverride := `{"X-Key":"{api_key}"}`
		updated.HeaderOverride = &newHeaderOverride

		assert.True(t, channelHasSensitiveChanges(&updated, origin, map[string]any{"header_override": newHeaderOverride}))
	})

	t.Run("omitted sensitive fields do not use zero values", func(t *testing.T) {
		updated := PatchChannel{}
		updated.Id = origin.Id
		updated.Priority = origin.Priority

		assert.False(t, channelHasSensitiveChanges(&updated, origin, map[string]any{"priority": 10}))
	})

	t.Run("unknown field fails closed", func(t *testing.T) {
		updated := PatchChannel{Channel: *origin}

		assert.True(t, channelHasSensitiveChanges(&updated, origin, map[string]any{"future_secret_field": "x"}))
	})

	t.Run("status is operational", func(t *testing.T) {
		updated := PatchChannel{Channel: *origin}
		updated.Status = common.ChannelStatusManuallyDisabled

		assert.False(t, channelHasSensitiveChanges(&updated, origin, map[string]any{"status": updated.Status}))
	})

	t.Run("read-only fields are ignored by sensitivity check", func(t *testing.T) {
		updated := PatchChannel{Channel: *origin}
		updated.Balance = 99
		updated.UsedQuota = 100
		updated.ResponseTime = 200

		assert.False(t, channelHasSensitiveChanges(&updated, origin, map[string]any{
			"balance":       updated.Balance,
			"used_quota":    updated.UsedQuota,
			"response_time": updated.ResponseTime,
		}))
	})
}

func TestUpdateChannelAssetOwnershipChecksSensitiveWrite(t *testing.T) {
	setupTaskPluginBindChannelTest(t)
	const pluginKey = "asset-ownership-authz"
	source := `
export const meta = {apiVersion: 1, key: "asset-ownership-authz", name: "Asset ownership authz", version: "1.0.0", author: {name: "Test"}, models: ["doc"], fetchMode: "per_task"};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {}; }
`
	_, err := jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister(pluginKey) })
	require.NoError(t, authz.SetUserPermissions(2, authz.PermissionsMap{
		authz.ResourceTaskPlugin: {authz.ActionBind: true},
	}))
	assert.True(t, authz.Can(2, common.RoleAdminUser, authz.ChannelWrite))
	assert.False(t, authz.Can(2, common.RoleAdminUser, authz.ChannelSensitiveWrite))

	for _, tt := range []struct {
		name             string
		setting          string
		originOtherInfo  string
		updatedOtherInfo string
		wantAllowed      bool
	}{
		{
			name:             "ChannelWrite-only admin cannot change scoped other_info",
			setting:          `{"task_plugin_key":"asset-ownership-authz","enforce_asset_ownership":true}`,
			originOtherInfo:  `{"backend_id":"backend-a","project_name":"project-a"}`,
			updatedOtherInfo: `{"backend_id":"backend-b","project_name":"project-a"}`,
			wantAllowed:      false,
		},
		{
			name:             "ChannelWrite-only admin keeps ordinary historical edit",
			setting:          `{"task_plugin_key":"asset-ownership-authz"}`,
			originOtherInfo:  `{"status_reason":"old"}`,
			updatedOtherInfo: `{"status_reason":"new"}`,
			wantAllowed:      true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			baseURL := "https://example.com"
			channel := model.Channel{
				Type:      61,
				Status:    common.ChannelStatusEnabled,
				Name:      "existing-plugin",
				Models:    "doc",
				Group:     "default",
				Key:       "sk",
				BaseURL:   &baseURL,
				Setting:   &tt.setting,
				OtherInfo: tt.originOtherInfo,
			}
			require.NoError(t, channel.Insert())
			payload := fmt.Sprintf(
				`{"id":%d,"type":61,"name":"existing-plugin","key":"sk","models":"doc","group":"default","base_url":"https://example.com","setting":%q,"other_info":%q}`,
				channel.Id,
				tt.setting,
				tt.updatedOtherInfo,
			)
			gin.SetMode(gin.TestMode)
			recorder := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(recorder)
			ctx.Set("id", 2)
			ctx.Set("role", common.RoleAdminUser)
			ctx.Request = httptest.NewRequest(http.MethodPut, "/api/channel", strings.NewReader(payload))
			ctx.Request.Header.Set("Content-Type", "application/json")

			UpdateChannel(ctx)

			var persisted model.Channel
			require.NoError(t, model.DB.First(&persisted, channel.Id).Error)
			if tt.wantAllowed {
				assert.Contains(t, recorder.Body.String(), `"success":true`, recorder.Body.String())
				assert.Equal(t, tt.updatedOtherInfo, persisted.OtherInfo)
			} else {
				assert.Contains(t, recorder.Body.String(), "Unauthorized, insufficient privileges", recorder.Body.String())
				assert.Contains(t, recorder.Body.String(), `"success":false`, recorder.Body.String())
				assert.Equal(t, tt.originOtherInfo, persisted.OtherInfo)
			}
		})
	}
}

func TestUpdateChannelAssetOwnershipUsesEffectiveTypeAndSetting(t *testing.T) {
	setupTaskPluginBindChannelTest(t)
	const pluginKey = "asset-ownership-omitted"
	source := `
export const meta = {apiVersion: 1, key: "asset-ownership-omitted", name: "Asset ownership omitted", version: "1.0.0", author: {name: "Test"}, models: ["doc"], fetchMode: "per_task"};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {}; }
`
	_, err := jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister(pluginKey) })
	require.NoError(t, authz.SetUserPermissions(2, authz.PermissionsMap{
		authz.ResourceTaskPlugin: {authz.ActionBind: true},
	}))
	require.True(t, authz.Can(2, common.RoleAdminUser, authz.ChannelWrite))
	require.False(t, authz.Can(2, common.RoleAdminUser, authz.ChannelSensitiveWrite))

	for _, tt := range []struct {
		name             string
		setting          string
		originOtherInfo  string
		updatedOtherInfo string
		explicitFields   bool
		wantAllowed      bool
	}{
		{
			name:             "omitted type and setting cannot add scope",
			setting:          `{"task_plugin_key":"asset-ownership-omitted"}`,
			originOtherInfo:  `{"status_reason":"old"}`,
			updatedOtherInfo: `{"backend_id":"backend-a","project_name":"project-a"}`,
			wantAllowed:      false,
		},
		{
			name:             "omitted type and setting preserve enforced scope",
			setting:          `{"task_plugin_key":"asset-ownership-omitted","enforce_asset_ownership":true}`,
			originOtherInfo:  `{"backend_id":"backend-a","project_name":"project-a"}`,
			updatedOtherInfo: `{"backend_id":"backend-b","project_name":"project-a"}`,
			wantAllowed:      false,
		},
		{
			name:             "omitted type and setting fail closed on malformed other_info",
			setting:          `{"task_plugin_key":"asset-ownership-omitted"}`,
			originOtherInfo:  `{"status_reason":"old"}`,
			updatedOtherInfo: `{"backend_id":`,
			wantAllowed:      false,
		},
		{
			name:             "explicit type and setting cannot add scope",
			setting:          `{"task_plugin_key":"asset-ownership-omitted"}`,
			originOtherInfo:  `{"status_reason":"old"}`,
			updatedOtherInfo: `{"project_name":"project-a"}`,
			explicitFields:   true,
			wantAllowed:      false,
		},
		{
			name:             "omitted type and setting keep ordinary patch behavior",
			setting:          `{"task_plugin_key":"asset-ownership-omitted"}`,
			originOtherInfo:  `{"status_reason":"old"}`,
			updatedOtherInfo: `{"status_reason":"new"}`,
			wantAllowed:      true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			baseURL := "https://example.com"
			channel := model.Channel{
				Type:      61,
				Status:    common.ChannelStatusEnabled,
				Name:      "existing-plugin",
				Models:    "doc",
				Group:     "default",
				Key:       "sk",
				BaseURL:   &baseURL,
				Setting:   &tt.setting,
				OtherInfo: tt.originOtherInfo,
			}
			require.NoError(t, channel.Insert())
			var before model.Channel
			require.NoError(t, model.DB.First(&before, channel.Id).Error)

			requestData := map[string]any{
				"id":         channel.Id,
				"name":       "renamed-plugin",
				"key":        "sk",
				"models":     "doc",
				"group":      "default",
				"base_url":   baseURL,
				"other_info": tt.updatedOtherInfo,
			}
			if tt.explicitFields {
				requestData["type"] = 61
				requestData["setting"] = tt.setting
			}
			payload, err := common.Marshal(requestData)
			require.NoError(t, err)
			recorder := putUpdateChannel(t, 2, common.RoleAdminUser, string(payload))

			var persisted model.Channel
			require.NoError(t, model.DB.First(&persisted, channel.Id).Error)
			if tt.wantAllowed {
				require.Contains(t, recorder.Body.String(), `"success":true`, recorder.Body.String())
				assert.Equal(t, "renamed-plugin", persisted.Name)
				assert.Equal(t, tt.updatedOtherInfo, persisted.OtherInfo)
				assert.Equal(t, 61, persisted.Type)
				assert.Equal(t, tt.setting, *persisted.Setting)
			} else {
				assert.Contains(t, recorder.Body.String(), "Unauthorized, insufficient privileges", recorder.Body.String())
				assert.Contains(t, recorder.Body.String(), `"success":false`, recorder.Body.String())
				assert.Equal(t, before, persisted, "a rejected request must not change the database row")
			}
		})
	}
}

func TestUpdateChannelScopedAssetOwnershipAllowsSemanticOtherInfoFormatting(t *testing.T) {
	setupTaskPluginBindChannelTest(t)
	const pluginKey = "asset-ownership-semantic"
	source := `
export const meta = {apiVersion: 1, key: "asset-ownership-semantic", name: "Asset ownership semantic", version: "1.0.0", author: {name: "Test"}, models: ["doc"], fetchMode: "per_task"};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {}; }
`
	_, err := jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { jsplugin.DefaultRegistry.Unregister(pluginKey) })
	require.NoError(t, authz.SetUserPermissions(2, authz.PermissionsMap{
		authz.ResourceTaskPlugin: {authz.ActionBind: true},
	}))
	require.True(t, authz.Can(2, common.RoleAdminUser, authz.ChannelWrite))
	require.False(t, authz.Can(2, common.RoleAdminUser, authz.ChannelSensitiveWrite))

	baseURL := "https://example.com"
	setting := `{"task_plugin_key":"asset-ownership-semantic","enforce_asset_ownership":true}`
	originOtherInfo := "{\n  \"backend_id\": \"backend-a\",\n  \"project_name\": \"project-a\"\n}"
	updatedOtherInfo := `{"project_name":"project-a","backend_id":"backend-a"}`
	channel := model.Channel{
		Type:      61,
		Status:    common.ChannelStatusEnabled,
		Name:      "existing-plugin",
		Models:    "doc",
		Group:     "default",
		Key:       "sk",
		BaseURL:   &baseURL,
		Setting:   &setting,
		OtherInfo: originOtherInfo,
	}
	require.NoError(t, channel.Insert())
	payload, err := common.Marshal(map[string]any{
		"id":         channel.Id,
		"name":       "renamed-plugin",
		"key":        "sk",
		"models":     "doc",
		"group":      "default",
		"base_url":   baseURL,
		"other_info": updatedOtherInfo,
	})
	require.NoError(t, err)

	recorder := putUpdateChannel(t, 2, common.RoleAdminUser, string(payload))

	require.Contains(t, recorder.Body.String(), `"success":true`, recorder.Body.String())
	var persisted model.Channel
	require.NoError(t, model.DB.First(&persisted, channel.Id).Error)
	assert.Equal(t, "renamed-plugin", persisted.Name)
	assert.Equal(t, updatedOtherInfo, persisted.OtherInfo)
	assert.Equal(t, 61, persisted.Type)
	require.NotNil(t, persisted.Setting)
	assert.Equal(t, setting, *persisted.Setting)
}

func TestClearChannelReadOnlyFields(t *testing.T) {
	channel := PatchChannel{Channel: model.Channel{
		CreatedTime:        11,
		TestTime:           22,
		ResponseTime:       33,
		Balance:            44.5,
		BalanceUpdatedTime: 55,
		UsedQuota:          66,
		Models:             "gpt-4o",
		Group:              "default",
	}}

	clearChannelReadOnlyFields(&channel, map[string]any{
		"created_time":         channel.CreatedTime,
		"test_time":            channel.TestTime,
		"response_time":        channel.ResponseTime,
		"balance":              channel.Balance,
		"balance_updated_time": channel.BalanceUpdatedTime,
		"used_quota":           channel.UsedQuota,
		"models":               channel.Models,
		"group":                channel.Group,
	})

	assert.Zero(t, channel.CreatedTime)
	assert.Zero(t, channel.TestTime)
	assert.Zero(t, channel.ResponseTime)
	assert.Zero(t, channel.Balance)
	assert.Zero(t, channel.BalanceUpdatedTime)
	assert.Zero(t, channel.UsedQuota)
	assert.Equal(t, "gpt-4o", channel.Models)
	assert.Equal(t, "default", channel.Group)
}

func TestUpdateChannelRejectsStatusField(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(
		http.MethodPut,
		"/api/channel/",
		bytes.NewBufferString(`{"id":1,"status":2}`),
	)
	ctx.Request.Header.Set("Content-Type", "application/json")

	UpdateChannel(ctx)

	require.Equal(t, http.StatusOK, recorder.Code)
	var response struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.False(t, response.Success)
}

func TestChannelStatusValidation(t *testing.T) {
	assert.True(t, isManageableChannelStatus(common.ChannelStatusEnabled))
	assert.True(t, isManageableChannelStatus(common.ChannelStatusManuallyDisabled))
	assert.False(t, isManageableChannelStatus(common.ChannelStatusAutoDisabled))
	assert.False(t, isManageableChannelStatus(0))
}

// TestChannelFieldsAreClassified guards the fail-closed sensitivity check: every
// JSON field of PatchChannel (including the embedded model.Channel) must be listed
// in channelSensitiveFields, channelNonSensitiveFields, or
// channelOperationalFields. A newly added field that is left unclassified will
// fail this test, forcing a conscious permission decision instead of silently
// defaulting either way.
func TestChannelFieldsAreClassified(t *testing.T) {
	classified := func(name string) bool {
		if _, ok := channelSensitiveFields[name]; ok {
			return true
		}
		if _, ok := channelNonSensitiveFields[name]; ok {
			return true
		}
		if _, ok := channelOperationalFields[name]; ok {
			return true
		}
		_, ok := channelReadOnlyFields[name]
		return ok
	}

	var collect func(rt reflect.Type) []string
	collect = func(rt reflect.Type) []string {
		var names []string
		for i := 0; i < rt.NumField(); i++ {
			field := rt.Field(i)
			if field.Anonymous && field.Type.Kind() == reflect.Struct {
				names = append(names, collect(field.Type)...)
				continue
			}
			name := strings.Split(field.Tag.Get("json"), ",")[0]
			if name == "" || name == "-" {
				continue
			}
			names = append(names, name)
		}
		return names
	}

	for _, name := range collect(reflect.TypeFor[PatchChannel]()) {
		assert.Truef(t, classified(name),
			"channel field %q is not classified; add it to channelSensitiveFields, channelNonSensitiveFields, channelOperationalFields, or channelReadOnlyFields in channel_authz.go", name)
	}
}
