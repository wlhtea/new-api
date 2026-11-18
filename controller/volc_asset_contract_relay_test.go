package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/service/volcasset"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func emptyListContext(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	volcasset.SetInbound(context, volcasset.Inbound{Action: "ListAssetGroups", Version: "2024-01-01", Service: "ark", Region: "cn-beijing"})
	return context, recorder
}

func TestWriteVolcAssetEmptyListShapes(t *testing.T) {
	cases := []struct {
		name     string
		plan     *volcListPlan
		expected string
	}{
		{"groups page mode", &volcListPlan{pageMode: true, pageNumber: 3, pageSize: 10},
			`"Result":{"TotalCount":0,"Items":[],"PageNumber":3,"PageSize":10}`},
		{"groups cursor mode", &volcListPlan{},
			`"Result":{"Items":[]}`},
		{"assets page mode", &volcListPlan{assets: true, pageMode: true, pageNumber: 1, pageSize: 10},
			`"Result":{"Items":[],"TotalCount":0,"PageNumber":1,"PageSize":10}`},
		{"assets cursor mode", &volcListPlan{assets: true},
			`"Result":{"Items":[]}`},
	}
	for _, testCase := range cases {
		testCase := testCase
		t.Run(testCase.name, func(t *testing.T) {
			context, recorder := emptyListContext(t)
			writeVolcAssetEmptyList(context, testCase.plan)
			assert.Equal(t, http.StatusOK, recorder.Code)
			assert.Contains(t, recorder.Body.String(), testCase.expected)
			assert.Contains(t, recorder.Body.String(), `"Action":"ListAssetGroups"`)
			assert.Contains(t, recorder.Body.String(), `"Service":"ark"`)
		})
	}
}

func TestVolcAssetListTransformOwnership(t *testing.T) {
	plan := &volcListPlan{allowedGroups: map[string]bool{"group-1": true, "group-2": true}}
	upstream := []byte(`{"TotalCount":3,"Items":[{"Id":"group-1","Name":"a"},{"Id":"group-9","Name":"foreign"},{"Id":"group-2","Name":"b"}],"PageNumber":1,"PageSize":10}`)
	transformed, err := volcAssetListTransform(plan, true)(upstream)
	require.NoError(t, err)
	body := string(transformed)
	assert.Contains(t, body, `"Id":"group-1"`)
	assert.Contains(t, body, `"Id":"group-2"`)
	assert.NotContains(t, body, "group-9")
	assert.Contains(t, body, `"TotalCount":3,"Items"`) // key order preserved
}

func TestVolcAssetListTransformPublicGroups(t *testing.T) {
	plan := &volcListPlan{public: true, allowedGroups: map[string]bool{}}
	upstream := []byte(`{"Items":[{"Id":"g-1","GroupType":"Public"},{"Id":"g-2","GroupType":"AIGC"}],"NextToken":"tok"}`)
	transformed, err := volcAssetListTransform(plan, true)(upstream)
	require.NoError(t, err)
	assert.Contains(t, string(transformed), `"Id":"g-1"`)
	assert.NotContains(t, string(transformed), `"Id":"g-2"`)
	assert.Contains(t, string(transformed), `"NextToken":"tok"`)
}

func TestVolcAssetListTransformSupplierWhitelist(t *testing.T) {
	plan := &volcListPlan{assets: true, allowedGroups: map[string]bool{"group-1": true}}
	upstream := []byte(`{"Items":[{"Id":"a-1","GroupId":"group-1","Internal":"leak","URL":"https://x","Error":{"Code":"E","Message":"M"},"Moderation":{"Strategy":"Default"}}]}`)
	transformed, err := volcAssetListTransform(plan, false)(upstream)
	require.NoError(t, err)
	body := string(transformed)
	assert.Contains(t, body, `"URL":"https://x"`)
	assert.Contains(t, body, `"Moderation"`)
	assert.NotContains(t, body, "Internal")
	groupPlan := &volcListPlan{allowedGroups: map[string]bool{"group-1": true}}
	upstream = []byte(`{"Items":[{"Id":"group-1","Title":"leak","Description":"ok","GroupType":"AIGC"}]}`)
	transformed, err = volcAssetListTransform(groupPlan, false)(upstream)
	require.NoError(t, err)
	assert.Contains(t, string(transformed), `"Description":"ok"`)
	assert.NotContains(t, string(transformed), "Title")
}

func TestVolcAssetListTransformOfficialOrdering(t *testing.T) {
	// Shim upstreams serialize map-sorted (alphabetical) JSON; the
	// non-official path must rewrite both Result and item members to the
	// official order (probe25 + live probe 2026-11-18).
	plan := &volcListPlan{pageMode: true, pageNumber: 1, pageSize: 10,
		allowedGroups: map[string]bool{"group-1": true}}
	upstream := []byte(`{"Items":[{"UpdateTime":"u","Id":"group-1","CreateTime":"c","ProjectName":"p","GroupType":"AIGC","Name":"n"}],"PageSize":10,"PageNumber":1,"TotalCount":1}`)
	transformed, err := volcAssetListTransform(plan, false)(upstream)
	require.NoError(t, err)
	assert.JSONEq(t, `{"TotalCount":1,"Items":[{"Id":"group-1","Name":"n","GroupType":"AIGC","ProjectName":"p","CreateTime":"c","UpdateTime":"u"}],"PageNumber":1,"PageSize":10}`, string(transformed))
	assert.Contains(t, string(transformed), `{"TotalCount":1,"Items":[{"Id":"group-1","Name":"n","GroupType":"AIGC","ProjectName":"p","CreateTime":"c","UpdateTime":"u"}],"PageNumber":1,"PageSize":10}`)

	assetPlan := &volcListPlan{assets: true, pageMode: true, pageNumber: 1, pageSize: 10,
		allowedGroups: map[string]bool{"group-1": true}}
	upstream = []byte(`{"TotalCount":1,"PageSize":10,"PageNumber":1,"Items":[{"UpdateTime":"u","Id":"a-1","GroupId":"group-1","CreateTime":"c","Moderation":{"Strategy":"Default"},"ProjectName":"p","Status":"Active","URL":"https://x","LastInferenceTime":"l","Name":"n","AssetType":"Image"}]}`)
	transformed, err = volcAssetListTransform(assetPlan, false)(upstream)
	require.NoError(t, err)
	assert.Contains(t, string(transformed), `{"Items":[{"Id":"a-1","Name":"n","URL":"https://x","AssetType":"Image","GroupId":"group-1","Status":"Active","Moderation":{"Strategy":"Default"},"CreateTime":"c","UpdateTime":"u","LastInferenceTime":"l","ProjectName":"p"}],"TotalCount":1,"PageNumber":1,"PageSize":10}`)

	cursorPlan := &volcListPlan{assets: true, allowedGroups: map[string]bool{"group-1": true}}
	upstream = []byte(`{"NextToken":"tok","Items":[{"Id":"a-1","GroupId":"group-1","Status":"Active"}]}`)
	transformed, err = volcAssetListTransform(cursorPlan, false)(upstream)
	require.NoError(t, err)
	assert.Contains(t, string(transformed), `{"Items":[{"Id":"a-1","GroupId":"group-1","Status":"Active"}],"NextToken":"tok"}`)

	// Official passthrough keeps upstream order untouched (already official).
	officialUpstream := []byte(`{"TotalCount":1,"Items":[{"Id":"group-1","Name":"n","GroupType":"AIGC","ProjectName":"p","CreateTime":"c","UpdateTime":"u"}],"PageNumber":1,"PageSize":10}`)
	transformed, err = volcAssetListTransform(&volcListPlan{pageMode: true, allowedGroups: map[string]bool{"group-1": true}}, true)(officialUpstream)
	require.NoError(t, err)
	assert.Equal(t, string(officialUpstream), string(transformed))
}

func TestVolcAssetObjectTransformOrdering(t *testing.T) {
	upstream := []byte(`{"UpdateTime":"u","Id":"group-1","CreateTime":"c","ProjectName":"p","GroupType":"AIGC","Name":"n","Extra":"kept"}`)
	transformed, err := volcAssetObjectTransform(volcAssetGroupItemOrder)(upstream)
	require.NoError(t, err)
	// Canonical keys first in official order; unknown keys preserved after.
	assert.Contains(t, string(transformed), `{"Id":"group-1","Name":"n","GroupType":"AIGC","ProjectName":"p","CreateTime":"c","UpdateTime":"u","Extra":"kept"}`)
	assetUpstream := []byte(`{"Status":"Active","Id":"a-1","Name":"n"}`)
	transformed, err = volcAssetObjectTransform(volcAssetAssetItemOrder)(assetUpstream)
	require.NoError(t, err)
	assert.Contains(t, string(transformed), `{"Id":"a-1","Name":"n","Status":"Active"}`)
	badObject := []byte(`[1,2]`)
	_, err = volcAssetObjectTransform(volcAssetGroupItemOrder)(badObject)
	assert.Error(t, err)
}

func TestNormalizeVolcAssetIDList(t *testing.T) {
	assert.Equal(t, []string{"a", " b", "b"}, normalizeVolcAssetIDList([]string{"a", " b", "a", "", "b"}))
}

func TestBuildVolcAssetNameCap(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	long := strings.Repeat("名", 80)
	name := buildVolcAssetName(context, long)
	assert.LessOrEqual(t, len([]rune(name)), 64)
	assert.NotEmpty(t, name)
}

func TestVolcAssetChannelAccountPrefersConfiguredAccountID(t *testing.T) {
	assert.Equal(t, "2100000001", volcAssetChannelAccount(map[string]any{"account_id": " 2100000001 ", "backend_id": "backend-a"}))
	assert.Equal(t, "backend-a", volcAssetChannelAccount(map[string]any{"backend_id": "backend-a"}))
	assert.Equal(t, "backend-a", volcAssetChannelAccount(map[string]any{"account_id": "  ", "backend_id": "backend-a"}))
	assert.Equal(t, "", volcAssetChannelAccount(map[string]any{}))
}
