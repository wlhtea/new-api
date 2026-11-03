package plugins_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	builtinplugins "github.com/QuantumNous/new-api/plugins"
	taskplugin "github.com/QuantumNous/new-api/relay/channel/task/jsplugin"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDoubaoArkOfficialMatchesDoubaoCapabilitiesAndUsage(t *testing.T) {
	legacySource, err := builtinplugins.Source("doubao")
	require.NoError(t, err)
	officialSource, err := builtinplugins.Source("doubao_ark_official")
	require.NoError(t, err)

	legacyRegistry := jsplugin.NewRegistry()
	legacy, err := legacyRegistry.RegisterFactory(legacySource, jsplugin.Options{Key: "doubao"})
	require.NoError(t, err)
	officialRegistry := jsplugin.NewRegistry()
	official, err := officialRegistry.RegisterFactory(officialSource, jsplugin.Options{Key: "doubao_ark_official"})
	require.NoError(t, err)

	assert.Equal(t, "doubao_ark_official", official.Meta.Key)
	assert.Equal(t, "1.0.0", official.Meta.Version)
	assert.Equal(t, legacy.Meta.Models, official.Meta.Models)
	assert.Empty(t, official.Meta.ChannelTypes, "the independent plugin is bound explicitly on a type-61 channel")
	assert.Equal(t, legacy.Meta.RequiredCapabilities, official.Meta.RequiredCapabilities)
	assert.Equal(t, legacy.Meta.UsageSchema, official.Meta.UsageSchema)
	assert.Equal(t, legacy.Meta.UsageExamples, official.Meta.UsageExamples)
	assert.Equal(t, legacy.Meta.UsageProfiles, official.Meta.UsageProfiles)

	newUsageAdaptor := func(plugin *jsplugin.LoadedPlugin, route string) (*taskplugin.TaskAdaptor, *gin.Context, *relaycommon.RelayInfo) {
		info := &relaycommon.RelayInfo{
			ChannelMeta: &relaycommon.ChannelMeta{
				ChannelBaseUrl: doubaoBaseURL, UpstreamModelName: doubaoNativeTestModelName,
			},
			OriginModelName: doubaoNativeTestModelName,
			TaskRelayInfo: &relaycommon.TaskRelayInfo{
				PublicTaskID: "task_usage_public", Action: "text_to_video",
			},
		}
		adaptor := taskplugin.New(plugin)
		adaptor.Init(info)
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest(http.MethodPost, route, nil)
		ctx.Set("task_request", map[string]any{
			"model": doubaoNativeTestModelName, "prompt": "a lighthouse", "seconds": 5,
			"metadata": map[string]any{"resolution": "1080p", "content": []any{}},
		})
		require.Nil(t, adaptor.ValidateRequestAndSetAction(ctx, info))
		return adaptor, ctx, info
	}

	legacyAdaptor, legacyContext, legacyInfo := newUsageAdaptor(legacy, "/doubao/api/v3/contents/generations/tasks")
	officialAdaptor, officialContext, officialInfo := newUsageAdaptor(official, "/doubao_ark_official/api/v3/contents/generations/tasks")
	legacyFacts, err := legacyAdaptor.ExtractUsageFactsValidated(legacyContext, legacyInfo)
	require.NoError(t, err)
	officialFacts, err := officialAdaptor.ExtractUsageFactsValidated(officialContext, officialInfo)
	require.NoError(t, err)
	assert.Equal(t, legacyFacts, officialFacts)
	assert.Equal(t, "1080p", officialFacts["resolution"])
	assert.Equal(t, "none", officialFacts["video_input"])
	assert.Positive(t, officialFacts["tokens"])
}

const doubaoNativeTestModelName = "doubao-seedance-2-0-260128"

func TestDoubaoArkOfficialEndpointDefaultProfileAndIndependentBillingExpression(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const endpointModel = "ep-20260320142658-hscwv"
	source, err := builtinplugins.Source("doubao_ark_official")
	require.NoError(t, err)
	official, err := jsplugin.NewRegistry().RegisterFactory(source, jsplugin.Options{Key: "doubao_ark_official"})
	require.NoError(t, err)

	schema, examples := official.Meta.UsageForModel(endpointModel)
	assert.Equal(t, official.Meta.UsageSchema, schema, "an unprofiled ep-* endpoint uses DEFAULT_VIDEO_PROFILE metadata")
	assert.Equal(t, official.Meta.UsageExamples, examples)
	factsForSeconds := func(seconds any) map[string]any {
		t.Helper()
		info := &relaycommon.RelayInfo{
			ChannelMeta: &relaycommon.ChannelMeta{
				ChannelBaseUrl: doubaoBaseURL, UpstreamModelName: endpointModel,
			},
			OriginModelName: endpointModel,
			TaskRelayInfo:   &relaycommon.TaskRelayInfo{Action: "text_to_video"},
		}
		adaptor := taskplugin.New(official)
		adaptor.Init(info)
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/videos", nil)
		request := map[string]any{
			"model": endpointModel, "prompt": "a lighthouse",
			"metadata": map[string]any{"resolution": "720p", "content": []any{}},
		}
		if seconds != nil {
			request["seconds"] = seconds
		}
		ctx.Set("task_request", request)
		require.Nil(t, adaptor.ValidateRequestAndSetAction(ctx, info))
		facts, err := adaptor.ExtractUsageFactsValidated(ctx, info)
		require.NoError(t, err)
		return facts
	}
	defaultFacts := factsForSeconds(nil)
	assert.Equal(t, factsForSeconds(30), defaultFacts, "an omitted duration reserves the default profile's 30 seconds")
	assert.NotEqual(t, factsForSeconds(5)["tokens"], defaultFacts["tokens"], "the duration fixture must exercise the token estimate")

	// This price is deliberately fake and local to this unit test. It is not a
	// Dramart quote or a production pricing default.
	const expression = `tier("unit_test_only", u("tokens") * 0.000001)`
	key := billing_setting.PluginBillingExprKey("doubao_ark_official", endpointModel)
	assert.Equal(t, "doubao_ark_official::ep-20260320142658-hscwv", key)
	pluginKey, parsedModel, ok := billing_setting.SplitPluginBillingExprKey(key)
	require.True(t, ok)
	assert.Equal(t, "doubao_ark_official", pluginKey)
	assert.Equal(t, endpointModel, parsedModel)

	saved := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		saved[key] = value
		return nil
	}))
	t.Cleanup(func() { require.NoError(t, config.GlobalConfig.LoadFromDB(saved)) })
	variants, err := common.Marshal(map[string]string{key: expression})
	require.NoError(t, err)
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		billing_setting.PluginBillingExprOption: string(variants),
	}))
	resolved, ok := billing_setting.ResolveTaskBillingExpr("doubao_ark_official", endpointModel, "")
	require.True(t, ok, "the independent plugin::endpoint expression key must resolve")
	assert.Equal(t, expression, resolved)
	require.NoError(t, billing_setting.SmokeTestTaskExpr(expression, schema))
	cost, _, err := billingexpr.RunExprWithRequest(expression, billingexpr.TokenParams{}, billingexpr.RequestInput{
		Usage: map[string]any{"tokens": float64(2_000_000)},
	})
	require.NoError(t, err)
	assert.InDelta(t, 2, cost, 1e-9)
}
