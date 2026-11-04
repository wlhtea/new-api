package controller

import (
	"fmt"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func registerUpdateChannelTestPlugin(t *testing.T, key string) {
	t.Helper()
	source := fmt.Sprintf(`
export const meta = {apiVersion: 1, key: %q, name: "Update channel test", version: "1.0.0", author: {name: "Test"}, models: ["doc"], fetchMode: "per_task", upstreams: ["vendor", "new_api"]};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {}; }
`, key)
	_, err := jsplugin.DefaultRegistry.Register(source, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, jsplugin.DefaultRegistry.Unregister(key)) })
}

func TestUpdateChannelTaskPluginBindUsesOriginWhenTypeOmitted(t *testing.T) {
	setupTaskPluginBindChannelTest(t)
	const pluginKey = "update-effective-bind"
	registerUpdateChannelTestPlugin(t, pluginKey)

	for _, explicitType := range []bool{false, true} {
		name := "omitted type"
		if explicitType {
			name = "explicit type"
		}
		t.Run(name, func(t *testing.T) {
			baseURL := "https://example.com"
			setting := `{"task_plugin_key":"update-effective-bind"}`
			channel := model.Channel{
				Type:    constant.ChannelTypeTaskPlugin,
				Status:  common.ChannelStatusEnabled,
				Name:    "existing-plugin",
				Models:  "doc",
				Group:   "default",
				Key:     "sk",
				BaseURL: &baseURL,
				Setting: &setting,
			}
			require.NoError(t, channel.Insert())
			var before model.Channel
			require.NoError(t, model.DB.First(&before, channel.Id).Error)

			requestData := map[string]any{"id": channel.Id, "name": "must-not-rename"}
			if explicitType {
				requestData["type"] = constant.ChannelTypeTaskPlugin
			}
			payload, err := common.Marshal(requestData)
			require.NoError(t, err)
			recorder := putUpdateChannel(t, 2, common.RoleAdminUser, string(payload))

			assert.Contains(t, recorder.Body.String(), "task plugin channels require the task_plugin.bind permission", recorder.Body.String())
			assert.Contains(t, recorder.Body.String(), `"success":false`, recorder.Body.String())
			var persisted model.Channel
			require.NoError(t, model.DB.First(&persisted, channel.Id).Error)
			assert.Equal(t, before, persisted, "a bind rejection must leave every channel field unchanged")
		})
	}
}

func TestUpdateChannelMalformedSettingFailsClosedWithoutDBChanges(t *testing.T) {
	setupTaskPluginBindChannelTest(t)

	for _, tt := range []struct {
		name           string
		originSetting  string
		requestSetting *string
	}{
		{name: "malformed origin setting", originSetting: `{"proxy":`},
		{name: "malformed request setting", originSetting: `{"proxy":""}`, requestSetting: common.GetPointer(`{"proxy":`)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			baseURL := "https://example.com"
			channel := model.Channel{
				Type:      constant.ChannelTypeOpenAI,
				Status:    common.ChannelStatusEnabled,
				Name:      "existing-channel",
				Models:    "gpt",
				Group:     "default",
				Key:       "sk",
				BaseURL:   &baseURL,
				Setting:   &tt.originSetting,
				OtherInfo: `{"status_reason":"old"}`,
			}
			require.NoError(t, channel.Insert())
			var before model.Channel
			require.NoError(t, model.DB.First(&before, channel.Id).Error)

			requestData := map[string]any{
				"id":         channel.Id,
				"name":       "must-not-rename",
				"other_info": `{"status_reason":"new"}`,
			}
			if tt.requestSetting != nil {
				requestData["setting"] = *tt.requestSetting
			}
			payload, err := common.Marshal(requestData)
			require.NoError(t, err)
			recorder := putUpdateChannel(t, 2, common.RoleAdminUser, string(payload))

			assert.Contains(t, recorder.Body.String(), `"success":false`, recorder.Body.String())
			var persisted model.Channel
			require.NoError(t, model.DB.First(&persisted, channel.Id).Error)
			assert.Equal(t, before, persisted, "malformed settings must fail closed without changing any channel field")
		})
	}
}

func TestUpdateChannelScopedTaskPluginJSONSemanticChanges(t *testing.T) {
	setupTaskPluginBindChannelTest(t)
	const pluginKey = "update-semantic-scope"
	registerUpdateChannelTestPlugin(t, pluginKey)
	require.NoError(t, authz.SetUserPermissions(2, authz.PermissionsMap{
		authz.ResourceTaskPlugin: {authz.ActionBind: true},
	}))
	require.False(t, authz.Can(2, common.RoleAdminUser, authz.ChannelSensitiveWrite))

	formattedSetting := "{\n  \"enforce_asset_ownership\": true,\n  \"task_plugin_key\": \"update-semantic-scope\"\n}"
	compactSetting := `{"task_plugin_key":"update-semantic-scope","enforce_asset_ownership":true}`
	formattedOtherInfo := "{\n  \"backend_id\": \"backend-a\",\n  \"project_name\": \"project-a\"\n}"
	compactOtherInfo := `{"project_name":"project-a","backend_id":"backend-a"}`
	for _, tt := range []struct {
		name             string
		requestSetting   string
		requestOtherInfo string
		wantAllowed      bool
	}{
		{name: "formatting and key order only", requestSetting: compactSetting, requestOtherInfo: compactOtherInfo, wantAllowed: true},
		{name: "substantive setting change", requestSetting: `{"task_plugin_key":"update-semantic-scope","enforce_asset_ownership":false}`, requestOtherInfo: compactOtherInfo},
		{name: "substantive other_info change", requestSetting: compactSetting, requestOtherInfo: `{"project_name":"project-a","backend_id":"backend-b"}`},
		{name: "malformed setting", requestSetting: `{"task_plugin_key":`, requestOtherInfo: compactOtherInfo},
		{name: "malformed other_info", requestSetting: compactSetting, requestOtherInfo: `{"backend_id":`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			baseURL := "https://example.com"
			channel := model.Channel{
				Type:      constant.ChannelTypeTaskPlugin,
				Status:    common.ChannelStatusEnabled,
				Name:      "existing-plugin",
				Models:    "doc",
				Group:     "default",
				Key:       "sk",
				BaseURL:   &baseURL,
				Setting:   &formattedSetting,
				OtherInfo: formattedOtherInfo,
			}
			require.NoError(t, channel.Insert())
			var before model.Channel
			require.NoError(t, model.DB.First(&before, channel.Id).Error)

			payload, err := common.Marshal(map[string]any{
				"id":         channel.Id,
				"type":       constant.ChannelTypeTaskPlugin,
				"name":       "renamed-plugin",
				"base_url":   baseURL,
				"setting":    tt.requestSetting,
				"other_info": tt.requestOtherInfo,
			})
			require.NoError(t, err)
			recorder := putUpdateChannel(t, 2, common.RoleAdminUser, string(payload))

			var persisted model.Channel
			require.NoError(t, model.DB.First(&persisted, channel.Id).Error)
			if tt.wantAllowed {
				require.Contains(t, recorder.Body.String(), `"success":true`, recorder.Body.String())
				assert.Equal(t, "renamed-plugin", persisted.Name)
				require.NotNil(t, persisted.Setting)
				assert.Equal(t, tt.requestSetting, *persisted.Setting)
				assert.Equal(t, tt.requestOtherInfo, persisted.OtherInfo)
			} else {
				assert.Contains(t, recorder.Body.String(), `"success":false`, recorder.Body.String())
				assert.Equal(t, before, persisted, "a rejected semantic change must leave every channel field unchanged")
			}
		})
	}
}

func TestUpdateChannelTaskPluginRenameUsesOriginSettingWhenOmitted(t *testing.T) {
	setupTaskPluginBindChannelTest(t)
	const pluginKey = "update-omitted-setting"
	registerUpdateChannelTestPlugin(t, pluginKey)
	require.NoError(t, authz.SetUserPermissions(2, authz.PermissionsMap{
		authz.ResourceTaskPlugin: {authz.ActionBind: true},
	}))
	require.False(t, authz.Can(2, common.RoleAdminUser, authz.ChannelSensitiveWrite))

	for _, explicitType := range []bool{false, true} {
		name := "omitted type and setting"
		if explicitType {
			name = "explicit type and omitted setting"
		}
		t.Run(name, func(t *testing.T) {
			baseURL := "https://example.com"
			setting := `{"task_plugin_key":"update-omitted-setting"}`
			channel := model.Channel{
				Type:    constant.ChannelTypeTaskPlugin,
				Status:  common.ChannelStatusEnabled,
				Name:    "existing-plugin",
				Models:  "doc",
				Group:   "default",
				Key:     "sk",
				BaseURL: &baseURL,
				Setting: &setting,
			}
			require.NoError(t, channel.Insert())
			var before model.Channel
			require.NoError(t, model.DB.First(&before, channel.Id).Error)

			requestData := map[string]any{
				"id":       channel.Id,
				"name":     "renamed-plugin",
				"base_url": baseURL,
			}
			if explicitType {
				requestData["type"] = constant.ChannelTypeTaskPlugin
			}
			payload, err := common.Marshal(requestData)
			require.NoError(t, err)
			recorder := putUpdateChannel(t, 2, common.RoleAdminUser, string(payload))

			require.Contains(t, recorder.Body.String(), `"success":true`, recorder.Body.String())
			var persisted model.Channel
			require.NoError(t, model.DB.First(&persisted, channel.Id).Error)
			expected := before
			expected.Name = "renamed-plugin"
			assert.Equal(t, expected, persisted, "an ordinary rename must preserve all omitted channel fields")
		})
	}
}

func TestAddChannelMalformedSettingDoesNotWriteDuringBindCheck(t *testing.T) {
	setupTaskPluginBindChannelTest(t)
	payload, err := common.Marshal(map[string]any{
		"mode": "single",
		"channel": map[string]any{
			"type":     constant.ChannelTypeNewAPI,
			"name":     "must-not-insert",
			"key":      "sk",
			"models":   "doc",
			"group":    "default",
			"base_url": "https://example.com",
			"setting":  `{"task_plugin_key":`,
		},
	})
	require.NoError(t, err)
	var before int64
	require.NoError(t, model.DB.Model(&model.Channel{}).Count(&before).Error)

	recorder := postAddChannel(t, 2, common.RoleAdminUser, string(payload))

	assert.Contains(t, recorder.Body.String(), `"success":false`, recorder.Body.String())
	var after int64
	require.NoError(t, model.DB.Model(&model.Channel{}).Count(&after).Error)
	assert.Equal(t, before, after, "parsing a request during authorization must not insert a channel")
}
