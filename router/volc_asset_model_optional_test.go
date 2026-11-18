package router

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The official Volcengine asset API has no "model" field. The Bearer asset
// route must accept the official body shape, route and bill by the fixed
// pseudo model, and ignore any model value a client still sends.
func TestVolcAssetBearerRouteModelFieldIsOptional(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "official body without model", body: `{"Filter":{"GroupType":"AIGC"},"PageNumber":1,"PageSize":10}`},
		{name: "legacy pseudo model still accepted", body: `{"model":"seedance-assets","Filter":{"GroupType":"AIGC"},"PageNumber":1,"PageSize":10}`},
		{name: "other model value is ignored", body: `{"model":"any-other-model","Filter":{"GroupType":"AIGC"},"PageNumber":1,"PageSize":10}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			token, channel := setupVolcAssetRouterTest(t)
			previousModelPrice := ratio_setting.ModelPrice2JSONString()
			require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"seedance-assets":0}`))
			t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(previousModelPrice)) })

			upstreamCalls := 0
			var upstreamPayload map[string]any
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upstreamCalls++
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.Equal(t, "ListAssetGroups", r.URL.Query().Get("Action"))
				assert.NoError(t, json.Unmarshal(body, &upstreamPayload))
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ResponseMetadata":{"RequestId":"req-model-optional"},"Result":{"Items":[{"Id":"group-20990101120000-g0001","Name":"owned"}],"PageNumber":1,"PageSize":10,"TotalCount":1}}`))
			}))
			defer upstream.Close()
			baseURL := upstream.URL
			channel.BaseURL = &baseURL
			channel.Key = "router-upstream-ak|router-upstream-sk"
			require.NoError(t, model.DB.Save(channel).Error)

			engine := gin.New()
			engine.Use(middleware.BodyStorageCleanup())
			SetRelayRouter(engine)
			request := httptest.NewRequest(http.MethodPost, "/v1/assets/ListAssetGroups", bytes.NewReader([]byte(tc.body)))
			request.Header.Set("Authorization", "Bearer sk-routerapikey")
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)

			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			assert.Equal(t, 1, upstreamCalls)
			assert.NotContains(t, upstreamPayload, "model")
			assert.Equal(t, "router-project", upstreamPayload["ProjectName"])
			assert.Contains(t, response.Body.String(), "group-20990101120000-g0001")

			var logs []model.Log
			require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).Find(&logs).Error)
			require.Len(t, logs, 1)
			assert.Equal(t, middleware.VolcAssetRoutingModel, logs[0].ModelName)
			assert.Equal(t, channel.Id, logs[0].ChannelId)
			assert.Equal(t, token.Id, logs[0].TokenId)
		})
	}
}

// Making model optional must not bypass token model limits: the fixed pseudo
// model is what the limit check sees, exactly as on the signed root route.
func TestVolcAssetBearerRouteWithoutModelStillEnforcesTokenModelLimits(t *testing.T) {
	token, channel := setupVolcAssetRouterTest(t)
	require.NoError(t, model.DB.Model(token).Updates(map[string]any{
		"model_limits_enabled": true,
		"model_limits":         "a-different-model",
	}).Error)
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls++
		w.WriteHeader(http.StatusTeapot)
	}))
	defer upstream.Close()
	baseURL := upstream.URL
	channel.BaseURL = &baseURL
	require.NoError(t, model.DB.Save(channel).Error)

	engine := gin.New()
	engine.Use(middleware.BodyStorageCleanup())
	SetRelayRouter(engine)
	request := httptest.NewRequest(http.MethodPost, "/v1/assets/ListAssetGroups", bytes.NewReader([]byte(`{"Filter":{"GroupType":"AIGC"}}`)))
	request.Header.Set("Authorization", "Bearer sk-routerapikey")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)

	assert.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), middleware.VolcAssetRoutingModel)
	assert.Zero(t, upstreamCalls)
}
