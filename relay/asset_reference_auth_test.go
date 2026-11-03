package relay

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	pluginruntime "github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/plugins"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const assetReferenceTestModel = "doubao-seedance-2-0-260128"

type assetReferenceUpstreamCall struct {
	path          string
	authorization string
	body          []byte
}

type assetReferenceSubmitFixture struct {
	path                  string
	setting               string
	otherInfo             string
	userID                int
	tokenID               int
	content               []any
	prompt                string
	resources             []*model.AssetResource
	channelKey            string
	channelID             int
	ownershipQueries      *int
	channelQueries        *int
	afterChannelSelected  func()
	transformPluginSource func(string) string
}

type assetReferenceSubmitResult struct {
	result   *TaskSubmitResult
	taskErr  *dto.TaskError
	calls    []assetReferenceUpstreamCall
	database *gorm.DB
}

func runAssetReferenceSubmit(t *testing.T, fixture assetReferenceSubmitFixture) assetReferenceSubmitResult {
	t.Helper()
	if fixture.path == "" {
		fixture.path = "/doubao_ark_official/api/v3/contents/generations/tasks"
	}
	if fixture.setting == "" {
		fixture.setting = `{"task_plugin_key":"doubao_ark_official","enforce_asset_ownership":true}`
	}
	if fixture.otherInfo == "" {
		fixture.otherInfo = `{"backend_id":"backend-a","project_name":"project-a"}`
	}
	if fixture.userID == 0 {
		fixture.userID = 7
	}
	if fixture.tokenID == 0 {
		fixture.tokenID = 71
	}
	if fixture.prompt == "" {
		fixture.prompt = "animate the references"
	}
	if fixture.channelKey == "" {
		fixture.channelKey = "generation-channel-key"
	}
	if fixture.channelID == 0 {
		fixture.channelID = 901
	}

	database := setupRelayChannelDB(t)
	require.NoError(t, database.AutoMigrate(&model.AssetResource{}))
	for _, resource := range fixture.resources {
		require.NoError(t, model.RecordAssetResourceWithTx(database, resource))
	}

	service.InitHttpClient()
	upstreamCalls := make(chan assetReferenceUpstreamCall, 32)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		upstreamCalls <- assetReferenceUpstreamCall{
			path: r.URL.Path, authorization: r.Header.Get("Authorization"), body: body,
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"job-asset-reference","status":"queued"}`))
	}))
	t.Cleanup(upstream.Close)

	baseURL := upstream.URL + "/open/drama"
	channel := &model.Channel{
		Id: fixture.channelID, Name: "selected-generation-channel", Type: constant.ChannelTypeTaskPlugin,
		Status: common.ChannelStatusEnabled, Key: fixture.channelKey, BaseURL: &baseURL,
		Setting: &fixture.setting, OtherInfo: fixture.otherInfo,
	}
	require.NoError(t, database.Create(channel).Error)
	if fixture.ownershipQueries != nil {
		require.NoError(t, database.Callback().Query().After("gorm:query").Register(
			"test:count_submit_asset_reference_queries",
			func(tx *gorm.DB) {
				if tx.Statement.Table == "asset_resources" {
					*fixture.ownershipQueries++
				}
			},
		))
	}
	if fixture.channelQueries != nil {
		require.NoError(t, database.Callback().Query().After("gorm:query").Register(
			"test:count_submit_channel_queries",
			func(tx *gorm.DB) {
				if tx.Statement.Table == "channels" {
					*fixture.channelQueries++
				}
			},
		))
	}

	saveBillingConfig(t)
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		"billing_setting.billing_mode":    `{"` + assetReferenceTestModel + `":"tiered_expr"}`,
		"billing_setting.billing_expr":    `{"` + assetReferenceTestModel + `":"tier(\"flat\", 3)"}`,
		"group_ratio_setting.group_ratio": `{"default":1}`,
	}))

	source, err := plugins.Source("doubao_ark_official")
	require.NoError(t, err)
	if fixture.transformPluginSource != nil {
		source = fixture.transformPluginSource(source)
	}
	registry := pluginruntime.NewRegistry()
	plugin, err := registry.RegisterFactory(source, pluginruntime.Options{Key: "doubao_ark_official"})
	require.NoError(t, err)

	c, info := newTaskSubmitContext(t, assetReferenceTestModel, "")
	c.Request = httptest.NewRequest(http.MethodPost, fixture.path, nil)
	c.Set("expected_task_plugin_key", "doubao_ark_official")
	require.Nil(t, middleware.SetupContextForSelectedChannel(c, channel, assetReferenceTestModel))
	if fixture.afterChannelSelected != nil {
		fixture.afterChannelSelected()
	}
	c.Set(pluginruntime.ContextKeyPinnedPlugin, pluginruntime.PinnedPlugin{Generation: registry.Generation(), Plugin: plugin})
	c.Set("task_request", map[string]any{
		"model": assetReferenceTestModel, "prompt": fixture.prompt, "seconds": 5,
		"metadata": map[string]any{"content": fixture.content},
	})
	info.UserId, info.TokenId = fixture.userID, fixture.tokenID
	info.OriginModelName = assetReferenceTestModel
	info.UserGroup, info.UsingGroup = "default", "default"
	info.Billing = &imageReservation{limit: 1 << 30}

	result, taskErr := RelayTaskSubmit(c, info)
	calls := make([]assetReferenceUpstreamCall, 0, len(upstreamCalls))
	for len(upstreamCalls) > 0 {
		calls = append(calls, <-upstreamCalls)
	}
	return assetReferenceSubmitResult{result: result, taskErr: taskErr, calls: calls, database: database}
}

func assetReferenceTestGroup(userID, tokenID, channelID int, backendID, projectName, groupID string) *model.AssetResource {
	return &model.AssetResource{
		UserID: userID, CreatorTokenID: tokenID, ChannelID: channelID,
		BackendID: backendID, ProjectName: projectName,
		ResourceType: model.AssetResourceTypeGroup, ResourceID: groupID,
	}
}

func assetReferenceTestAsset(userID, tokenID, channelID int, backendID, projectName, groupID, assetID string) *model.AssetResource {
	return &model.AssetResource{
		UserID: userID, CreatorTokenID: tokenID, ChannelID: channelID,
		BackendID: backendID, ProjectName: projectName,
		ResourceType: model.AssetResourceTypeAsset, ResourceID: assetID, GroupID: groupID,
	}
}

func assetReferenceImageContent(assetID string) []any {
	return []any{map[string]any{
		"type": "image_url", "image_url": map[string]any{"url": "asset://" + assetID},
	}}
}

func TestAssetReferenceAuthorizationRejectsForeignAssetBeforeUpstream(t *testing.T) {
	foreignGroup := assetReferenceTestGroup(8, 81, 601, "backend-a", "project-a", "group-foreign")
	foreignAsset := assetReferenceTestAsset(8, 81, 601, "backend-a", "project-a", "group-foreign", "asset-foreign")

	outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
		content:   assetReferenceImageContent("asset-foreign"),
		resources: []*model.AssetResource{foreignGroup, foreignAsset},
	})

	if assert.NotNil(t, outcome.taskErr) {
		assert.Equal(t, http.StatusForbidden, outcome.taskErr.StatusCode)
		assert.Equal(t, "asset_reference_forbidden", outcome.taskErr.Code)
		assert.True(t, outcome.taskErr.NoRetry, "authorization denial must not retry onto another channel")
		assert.NotContains(t, outcome.taskErr.Message, "asset-foreign")
	}
	assert.Empty(t, outcome.calls, "an unauthorized reference must not reach the upstream")
}

func TestAssetReferenceAuthorizationAllowsOwnedAssetAcrossTokenAndAssetChannel(t *testing.T) {
	group := assetReferenceTestGroup(7, 72, 602, "backend-a", "project-a", "group-owned")
	asset := assetReferenceTestAsset(7, 72, 602, "backend-a", "project-a", "group-owned", "dramart/reference-image")

	outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
		path:      "/v1/video/generations",
		content:   assetReferenceImageContent("dramart/reference-image"),
		resources: []*model.AssetResource{group, asset},
	})

	require.Nil(t, outcome.taskErr, "submission error: %+v", outcome.taskErr)
	require.NotNil(t, outcome.result)
	require.Len(t, outcome.calls, 1)
	call := outcome.calls[0]
	assert.Equal(t, "/open/drama/api/v3/contents/generations/tasks", call.path)
	assert.Equal(t, "Bearer generation-channel-key", call.authorization)
	assert.Contains(t, string(call.body), `"url":"asset://dramart/reference-image"`)
	assert.NotContains(t, string(call.body), "asset%3A")
}

func TestAssetReferenceAuthorizationAllowsOwnedAssetIDWithPercentTextWithoutRewrite(t *testing.T) {
	const assetID = "dramart/100%25-ready"
	group := assetReferenceTestGroup(7, 72, 602, "backend-a", "project-a", "group-owned")
	asset := assetReferenceTestAsset(7, 72, 602, "backend-a", "project-a", "group-owned", assetID)
	outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
		content: assetReferenceImageContent(assetID), resources: []*model.AssetResource{group, asset},
	})

	require.Nil(t, outcome.taskErr, "submission error: %+v", outcome.taskErr)
	require.NotNil(t, outcome.result)
	require.Len(t, outcome.calls, 1)
	assert.Contains(t, string(outcome.calls[0].body), `"url":"asset://`+assetID+`"`)
}

func TestAssetReferenceAuthorizationRejectsMalformedSchemeVariants(t *testing.T) {
	for _, reference := range []string{
		"asset://",
		"Asset://asset-owned",
		"asset:/asset-owned",
		"asset:///asset-owned",
		"asset:////asset-owned",
		"asset%3A//asset-owned",
		"%61sset://asset-owned",
		"%61sset%3A//asset-owned",
		"prefix asset://asset-owned",
		"asset://asset-owned suffix",
	} {
		t.Run(reference, func(t *testing.T) {
			group := assetReferenceTestGroup(7, 71, 602, "backend-a", "project-a", "group-owned")
			asset := assetReferenceTestAsset(7, 71, 602, "backend-a", "project-a", "group-owned", "asset-owned")
			outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
				content:   []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": reference}}},
				resources: []*model.AssetResource{group, asset},
			})

			if assert.NotNil(t, outcome.taskErr, "reference %q", reference) {
				assert.Equal(t, "asset_reference_forbidden", outcome.taskErr.Code)
				assert.NotContains(t, outcome.taskErr.Message, reference)
			}
			assert.Empty(t, outcome.calls, "malformed reference %q reached upstream", reference)
		})
	}
}

func TestAssetReferenceAuthorizationRejectsPercentEncodedSchemeMatrix(t *testing.T) {
	references := make([]string, 0, 35)
	for index, encoded := range []struct {
		lower string
		upper string
	}{
		{lower: "%61", upper: "%41"},
		{lower: "%73", upper: "%53"},
		{lower: "%73", upper: "%53"},
		{lower: "%65", upper: "%45"},
		{lower: "%74", upper: "%54"},
	} {
		for _, letter := range []string{encoded.lower, encoded.upper} {
			prefix := "asset"[:index] + letter + "asset"[index+1:] + "://"
			references = append(references, prefix+"asset-owned", prefix)
		}
	}
	for _, prefix := range []string{
		"a%53%73e%54://",
		"%61S%73E%74%3a//",
		"asset%3A//",
		"asset%3a//",
		"%41%53%53%45%54%3A%2F%2F",
		"%61%73%73%65%74%3a%2f%2f",
	} {
		references = append(references, prefix+"asset-owned", prefix)
	}
	references = append(references,
		"%41sset%3A//asset-owned%zz",
		"%61sset%3A//asset-owned%zz",
		"%41sset%zz%3A//",
	)

	for _, reference := range references {
		t.Run(reference, func(t *testing.T) {
			group := assetReferenceTestGroup(7, 71, 602, "backend-a", "project-a", "group-owned")
			asset := assetReferenceTestAsset(7, 71, 602, "backend-a", "project-a", "group-owned", "asset-owned")
			outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
				content:   []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": reference}}},
				resources: []*model.AssetResource{group, asset},
			})

			if assert.NotNil(t, outcome.taskErr, "reference %q", reference) {
				assert.Equal(t, http.StatusForbidden, outcome.taskErr.StatusCode)
				assert.Equal(t, "asset_reference_forbidden", outcome.taskErr.Code)
				assert.True(t, outcome.taskErr.NoRetry)
				assert.NotContains(t, outcome.taskErr.Message, reference)
			}
			assert.Empty(t, outcome.calls, "encoded malformed reference %q reached upstream", reference)
		})
	}
}

func assetReferenceNestedForTest(reference string, layers int) string {
	for range layers - 1 {
		reference = strings.ReplaceAll(reference, "%", "%25")
	}
	return reference
}

func TestAssetReferenceAuthorizationRejectsNestedEncodedSchemeMatrix(t *testing.T) {
	bases := []struct {
		name   string
		prefix string
		suffix string
	}{
		{name: "upper_a", prefix: "%41sset://"},
		{name: "mixed_case_encoded_colon", prefix: "%61S%73E%74%3a//"},
		{name: "encoded_colon", prefix: "asset%3A//"},
		{name: "all_upper_encoded", prefix: "%41%53%53%45%54%3A%2F%2F"},
		{name: "bad_escape_in_scheme", prefix: "%41sset%zz%3A//"},
		{name: "bad_escape_after_id", prefix: "%41sset%3A//", suffix: "%zz"},
	}
	for _, base := range bases {
		for _, layers := range []int{2, 3, 4, 8, 9, 12} {
			for _, id := range []string{"", "asset-owned"} {
				reference := assetReferenceNestedForTest(base.prefix+id+base.suffix, layers)
				name := fmt.Sprintf("%s_layers_%02d_id_%q", base.name, layers, id)
				t.Run(name, func(t *testing.T) {
					group := assetReferenceTestGroup(7, 71, 602, "backend-a", "project-a", "group-owned")
					asset := assetReferenceTestAsset(7, 71, 602, "backend-a", "project-a", "group-owned", "asset-owned")
					outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
						content:   []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": reference}}},
						resources: []*model.AssetResource{group, asset},
					})

					if assert.NotNil(t, outcome.taskErr, "reference %q", reference) {
						assert.Equal(t, http.StatusForbidden, outcome.taskErr.StatusCode)
						assert.Equal(t, "asset_reference_forbidden", outcome.taskErr.Code)
						assert.True(t, outcome.taskErr.NoRetry)
						assert.NotContains(t, outcome.taskErr.Message, reference)
					}
					assert.Zero(t, len(outcome.calls), "nested malformed reference %q reached upstream", reference)
				})
			}
		}
	}
}

func TestAssetReferenceAuthorizationRejectsNestedEncodedSchemeLocations(t *testing.T) {
	for _, tc := range []struct {
		name      string
		reference string
		compact   bool
	}{
		{name: "media_embedded_double", reference: "%2541sset%253A//asset-owned"},
		{name: "media_embedded_triple", reference: "%252541sset%25253A//asset-owned"},
		{name: "media_embedded_beyond_limit", reference: assetReferenceNestedForTest("%41sset%3A//asset-owned", 9)},
		{name: "compact_double", reference: "%2541sset%253A//asset-owned", compact: true},
		{name: "compact_triple", reference: "%252541sset%25253A//asset-owned", compact: true},
		{name: "compact_beyond_limit", reference: assetReferenceNestedForTest("%41sset%3A//asset-owned", 9), compact: true},
		{name: "compact_bad_escape_double", reference: "%2541sset%zz%253A//asset-owned", compact: true},
		{name: "compact_bad_escape_triple", reference: "%252541sset%zz%25253A//asset-owned", compact: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := "prefix " + tc.reference + " suffix"
			if tc.compact {
				value = tc.reference
			}
			content := []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": value}}}
			if tc.compact {
				content = []any{map[string]any{"type": "custom", "nested": value}}
			}
			group := assetReferenceTestGroup(7, 71, 602, "backend-a", "project-a", "group-owned")
			asset := assetReferenceTestAsset(7, 71, 602, "backend-a", "project-a", "group-owned", "asset-owned")
			outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
				content: content, resources: []*model.AssetResource{group, asset},
			})

			if assert.NotNil(t, outcome.taskErr, "reference %q", tc.reference) {
				assert.Equal(t, http.StatusForbidden, outcome.taskErr.StatusCode)
				assert.Equal(t, "asset_reference_forbidden", outcome.taskErr.Code)
				assert.True(t, outcome.taskErr.NoRetry)
				assert.NotContains(t, outcome.taskErr.Message, tc.reference)
			}
			assert.Zero(t, len(outcome.calls), "nested malformed reference %q reached upstream", tc.reference)
		})
	}
}

func TestAssetReferenceAuthorizationRejectsDecodedWhitespaceInCompactScheme(t *testing.T) {
	for _, layers := range []int{2, 3, 8} {
		for _, position := range []string{"prefix", "suffix"} {
			for _, whitespace := range []string{"%20", "%09"} {
				for _, mixedCase := range []bool{false, true} {
					scheme := "%41sset%3A//asset-owned"
					if mixedCase {
						scheme = "%41s%53e%54%3a//asset-owned"
					}
					reference := assetReferenceNestedForTest(scheme, layers)
					if position == "prefix" {
						reference = whitespace + reference
					} else {
						reference += whitespace
					}
					name := fmt.Sprintf("layers_%02d_%s_%s_mixed_%t", layers, position, whitespace, mixedCase)
					t.Run(name, func(t *testing.T) {
						require.NotContains(t, reference, " ")
						require.NotContains(t, reference, "\t")
						group := assetReferenceTestGroup(7, 71, 602, "backend-a", "project-a", "group-owned")
						asset := assetReferenceTestAsset(7, 71, 602, "backend-a", "project-a", "group-owned", "asset-owned")
						outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
							content:   []any{map[string]any{"type": "custom", "nested": reference}},
							resources: []*model.AssetResource{group, asset},
						})

						if assert.NotNil(t, outcome.taskErr, "reference %q", reference) {
							assert.Equal(t, http.StatusForbidden, outcome.taskErr.StatusCode)
							assert.Equal(t, "asset_reference_forbidden", outcome.taskErr.Code)
							assert.True(t, outcome.taskErr.NoRetry)
							assert.NotContains(t, outcome.taskErr.Message, reference)
						}
						assert.Empty(t, outcome.calls, "decoded-whitespace reference %q reached upstream", reference)
					})
				}
			}
		}
	}
}

func TestAssetReferenceAuthorizationRejectsBadEscapeFailClosedMatrix(t *testing.T) {
	for baseIndex, base := range []string{
		"asset%3%41//asset-owned",
		"%41sset%3%41//asset-owned",
		"%41sset%3A//asset-owned%",
		"%41sset%3A//asset-owned%0",
		"%41sset%3A//asset-owned%GG",
	} {
		for _, layers := range []int{1, 2, 3, 9} {
			reference := assetReferenceNestedForTest(base, layers)
			for _, compact := range []bool{false, true} {
				name := fmt.Sprintf("base_%02d_layers_%02d_compact_%t", baseIndex, layers, compact)
				t.Run(name, func(t *testing.T) {
					value := "prefix " + reference + " suffix"
					content := []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": value}}}
					if compact {
						value = reference
						content = []any{map[string]any{"type": "custom", "nested": value}}
					}
					group := assetReferenceTestGroup(7, 71, 602, "backend-a", "project-a", "group-owned")
					asset := assetReferenceTestAsset(7, 71, 602, "backend-a", "project-a", "group-owned", "asset-owned")
					outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
						content: content, resources: []*model.AssetResource{group, asset},
					})

					if assert.NotNil(t, outcome.taskErr, "reference %q", reference) {
						assert.Equal(t, http.StatusForbidden, outcome.taskErr.StatusCode)
						assert.Equal(t, "asset_reference_forbidden", outcome.taskErr.Code)
						assert.True(t, outcome.taskErr.NoRetry)
						assert.NotContains(t, outcome.taskErr.Message, reference)
					}
					assert.Zero(t, len(outcome.calls), "bad-escape reference %q reached upstream", reference)
				})
			}
		}
	}
}

func TestAssetReferenceAuthorizationUniqueReferenceLimit(t *testing.T) {
	for _, tc := range []struct {
		count      int
		wantDenied bool
	}{
		{count: 64},
		{count: 65, wantDenied: true},
	} {
		t.Run(fmt.Sprintf("count_%d", tc.count), func(t *testing.T) {
			group := assetReferenceTestGroup(7, 71, 602, "backend-a", "project-a", "group-owned")
			resources := []*model.AssetResource{group}
			content := make([]any, 0, tc.count)
			for index := 0; index < tc.count; index++ {
				assetID := fmt.Sprintf("asset-%03d", index)
				resources = append(resources, assetReferenceTestAsset(7, 71, 602, "backend-a", "project-a", "group-owned", assetID))
				content = append(content, map[string]any{"type": "image_url", "image_url": map[string]any{"url": "asset://" + assetID}})
			}
			outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{content: content, resources: resources})

			if tc.wantDenied {
				if assert.NotNil(t, outcome.taskErr) {
					assert.Equal(t, "asset_reference_forbidden", outcome.taskErr.Code)
				}
				assert.Empty(t, outcome.calls)
				return
			}
			require.Nil(t, outcome.taskErr, "submission error: %+v", outcome.taskErr)
			assert.Len(t, outcome.calls, 1)
		})
	}
}

func TestAssetReferenceAuthorizationLegacyChannelsSkipOwnershipLookup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		path    string
		setting string
	}{
		{name: "missing", path: "/v1/video/generations", setting: `{"task_plugin_key":"doubao_ark_official"}`},
		{name: "false", path: "/doubao_ark_official/api/v3/contents/generations/tasks", setting: `{"task_plugin_key":"doubao_ark_official","enforce_asset_ownership":false}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			foreignGroup := assetReferenceTestGroup(8, 81, 601, "backend-a", "project-a", "group-foreign")
			foreignAsset := assetReferenceTestAsset(8, 81, 601, "backend-a", "project-a", "group-foreign", "asset-foreign")
			queryCount := 0
			outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
				path: tc.path, setting: tc.setting, content: assetReferenceImageContent("asset-foreign"),
				resources: []*model.AssetResource{foreignGroup, foreignAsset}, ownershipQueries: &queryCount,
			})

			require.Nil(t, outcome.taskErr, "submission error: %+v", outcome.taskErr)
			require.Len(t, outcome.calls, 1)
			assert.Contains(t, string(outcome.calls[0].body), `"url":"asset://asset-foreign"`)
			assert.Zero(t, queryCount, "legacy channels must not query asset ownership")
		})
	}
}

func TestAssetReferenceAuthorizationScansNestedMediaAndArbitraryStringsOnce(t *testing.T) {
	group := assetReferenceTestGroup(7, 72, 602, "backend-a", "project-a", "group-owned")
	resources := []*model.AssetResource{group}
	for _, assetID := range []string{"image-a", "video-b", "audio-c"} {
		resources = append(resources, assetReferenceTestAsset(7, 72, 602, "backend-a", "project-a", "group-owned", assetID))
	}
	content := []any{
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "asset://image-a"}},
		map[string]any{"type": "video_url", "video_url": map[string]any{"url": "asset://video-b"}},
		map[string]any{"type": "audio_url", "audio_url": map[string]any{"url": "asset://audio-c"}},
		map[string]any{"type": "custom", "nested": []any{"asset://image-a", "asset://image-a"}},
	}
	queryCount := 0
	outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
		content: content, resources: resources, ownershipQueries: &queryCount,
	})

	require.Nil(t, outcome.taskErr, "submission error: %+v", outcome.taskErr)
	require.Len(t, outcome.calls, 1)
	assert.Equal(t, 2, queryCount, "three unique assets need one asset query and one shared-parent query")
	for _, assetID := range []string{"image-a", "video-b", "audio-c"} {
		assert.Contains(t, string(outcome.calls[0].body), "asset://"+assetID)
	}
}

func TestAssetReferenceAuthorizationUserTokenAndGenerationChannelMatrix(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		userID, tokenID, channelID  int
		assetUserID, assetTokenID   int
		otherInfo, backend, project string
		channelKey                  string
		wantAllowed                 bool
	}{
		{
			name: "first user second token first generation channel", userID: 7, tokenID: 71, channelID: 901,
			assetUserID: 7, assetTokenID: 72, otherInfo: `{"backend_id":"backend-a","project_name":"project-a"}`,
			backend: "backend-a", project: "project-a", channelKey: "generation-a", wantAllowed: true,
		},
		{
			name: "second user second token second generation channel", userID: 8, tokenID: 82, channelID: 902,
			assetUserID: 8, assetTokenID: 81, otherInfo: `{"backend_id":"backend-b","project_name":"project-b"}`,
			backend: "backend-b", project: "project-b", channelKey: "generation-b", wantAllowed: true,
		},
		{
			name: "cross user", userID: 7, tokenID: 71, channelID: 901,
			assetUserID: 8, assetTokenID: 81, otherInfo: `{"backend_id":"backend-a","project_name":"project-a"}`,
			backend: "backend-a", project: "project-a", channelKey: "generation-a",
		},
		{
			name: "cross backend and project", userID: 8, tokenID: 82, channelID: 902,
			assetUserID: 8, assetTokenID: 81, otherInfo: `{"backend_id":"backend-b","project_name":"project-b"}`,
			backend: "backend-a", project: "project-a", channelKey: "generation-b",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := assetReferenceTestGroup(tc.assetUserID, tc.assetTokenID, 602, tc.backend, tc.project, "group-owned")
			asset := assetReferenceTestAsset(tc.assetUserID, tc.assetTokenID, 602, tc.backend, tc.project, "group-owned", "asset-owned")
			outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
				userID: tc.userID, tokenID: tc.tokenID, channelID: tc.channelID, channelKey: tc.channelKey,
				otherInfo: tc.otherInfo, content: assetReferenceImageContent("asset-owned"),
				resources: []*model.AssetResource{group, asset},
			})

			if tc.wantAllowed {
				require.Nil(t, outcome.taskErr, "submission error: %+v", outcome.taskErr)
				require.Len(t, outcome.calls, 1)
				assert.Equal(t, "Bearer "+tc.channelKey, outcome.calls[0].authorization)
				return
			}
			if assert.NotNil(t, outcome.taskErr) {
				assert.Equal(t, "asset_reference_forbidden", outcome.taskErr.Code)
				assert.True(t, outcome.taskErr.NoRetry)
			}
			assert.Empty(t, outcome.calls)
		})
	}
}

func TestAssetReferenceAuthorizationRejectsWholeTaskForAnyUnauthorizedReference(t *testing.T) {
	ownedGroup := assetReferenceTestGroup(7, 71, 602, "backend-a", "project-a", "group-owned")
	ownedAsset := assetReferenceTestAsset(7, 71, 602, "backend-a", "project-a", "group-owned", "asset-owned")
	foreignGroup := assetReferenceTestGroup(8, 81, 603, "backend-a", "project-a", "group-foreign")
	foreignAsset := assetReferenceTestAsset(8, 81, 603, "backend-a", "project-a", "group-foreign", "asset-foreign")
	content := []any{
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "asset://asset-owned"}},
		map[string]any{"type": "video_url", "video_url": map[string]any{"url": "asset://asset-foreign"}},
	}
	outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
		content: content, resources: []*model.AssetResource{ownedGroup, ownedAsset, foreignGroup, foreignAsset},
	})

	if assert.NotNil(t, outcome.taskErr) {
		assert.Equal(t, "asset_reference_forbidden", outcome.taskErr.Code)
		assert.NotContains(t, outcome.taskErr.Message, "asset-owned")
		assert.NotContains(t, outcome.taskErr.Message, "asset-foreign")
	}
	assert.Empty(t, outcome.calls, "one unauthorized reference must veto the entire task")
}

func TestAssetReferenceAuthorizationUsesSelectedChannelScopeSnapshot(t *testing.T) {
	const assetID = "asset-shared-across-scopes"
	oldScopeForeignGroup := assetReferenceTestGroup(8, 81, 601, "backend-a", "project-a", "group-old-foreign")
	oldScopeForeignAsset := assetReferenceTestAsset(8, 81, 601, "backend-a", "project-a", "group-old-foreign", assetID)
	newScopeOwnedGroup := assetReferenceTestGroup(7, 71, 602, "backend-b", "project-b", "group-new-owned")
	newScopeOwnedAsset := assetReferenceTestAsset(7, 71, 602, "backend-b", "project-b", "group-new-owned", assetID)
	channelQueries := 0

	outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
		content: assetReferenceImageContent(assetID),
		resources: []*model.AssetResource{
			oldScopeForeignGroup, oldScopeForeignAsset, newScopeOwnedGroup, newScopeOwnedAsset,
		},
		channelQueries: &channelQueries,
		afterChannelSelected: func() {
			// Selection captured backend-a/project-a with the original URL and key.
			// A concurrent edit must not re-scope authorization to backend-b/project-b.
			require.NoError(t, model.DB.Model(&model.Channel{}).Where("id = ?", 901).Update(
				"other_info", `{"backend_id":"backend-b","project_name":"project-b"}`,
			).Error)
		},
	})

	if assert.NotNil(t, outcome.taskErr) {
		assert.Equal(t, http.StatusForbidden, outcome.taskErr.StatusCode)
		assert.Equal(t, "asset_reference_forbidden", outcome.taskErr.Code)
		assert.True(t, outcome.taskErr.NoRetry)
	}
	assert.Empty(t, outcome.calls, "the new scope same-ID asset must not authorize the old upstream")
	assert.Zero(t, channelQueries, "authorization must not read the selected channel again")
}

func TestAssetReferenceAuthorizationAllowsNilPluginBodyThroughProductionSubmit(t *testing.T) {
	var outcome assetReferenceSubmitResult
	require.NotPanics(t, func() {
		outcome = runAssetReferenceSubmit(t, assetReferenceSubmitFixture{
			transformPluginSource: func(source string) string {
				mutated := strings.Replace(source, "body: body,\n    action: hasReference", "body: null,\n    action: hasReference", 1)
				require.NotEqual(t, source, mutated, "the production submit probe must actually remove the plugin body")
				require.Contains(t, mutated, "body: null,\n    action: hasReference")
				return mutated
			},
		})
	})

	require.Nil(t, outcome.taskErr, "submission error: %+v", outcome.taskErr)
	require.NotNil(t, outcome.result)
	require.Len(t, outcome.calls, 1)
	assert.Empty(t, outcome.calls[0].body, "a nil plugin body must preserve DoRequest nil-body behavior")
	assert.Equal(t, "Bearer generation-channel-key", outcome.calls[0].authorization)
}

type assetReferenceFailingReader struct{}

func (assetReferenceFailingReader) Read([]byte) (int, error) {
	return 0, errors.New("sensitive reader backend failure")
}

func TestAssetReferenceAuthorizationReadFailureIsSanitizedAndNonRetryable(t *testing.T) {
	preparedBody, taskErr := prepareTaskAssetReferenceBody(nil, assetReferenceFailingReader{})

	assert.Nil(t, preparedBody)
	require.NotNil(t, taskErr)
	assert.Equal(t, http.StatusForbidden, taskErr.StatusCode)
	assert.Equal(t, "asset_reference_forbidden", taskErr.Code)
	assert.True(t, taskErr.NoRetry)
	assert.NotContains(t, taskErr.Message, "sensitive reader backend failure")
	require.NotNil(t, taskErr.Error)
	assert.NotContains(t, taskErr.Error.Error(), "sensitive reader backend failure")
}

func TestAssetReferenceAuthorizationAllowsSchemeDiscussionInPrompt(t *testing.T) {
	for _, prompt := range []string{
		"Explain the asset: URI scheme using a short animation",
		"Render myasset: as a literal label, not as a URI scheme",
		"Render asset:/myasset: literally, preserving 100% of the label",
		"Explain %41sset:// and asset%253A// as prose with 50% and %zz literals",
		"100%",
		"%zz",
		"%3%41",
	} {
		t.Run(prompt, func(t *testing.T) {
			outcome := runAssetReferenceSubmit(t, assetReferenceSubmitFixture{prompt: prompt})

			require.Nil(t, outcome.taskErr, "submission error: %+v", outcome.taskErr)
			require.NotNil(t, outcome.result)
			require.Len(t, outcome.calls, 1)
			assert.Contains(t, string(outcome.calls[0].body), prompt)
		})
	}
}
