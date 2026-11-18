package volcasset

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The golden corpus freezes the official endpoint behavior measured in
// asset_contract_probe5..17. Every "error" case must be reproduced by the
// gateway byte for byte; every "pass" case must clear local validation.
type goldenCase struct {
	Name    string `json:"name"`
	Action  string `json:"action"`
	RawBody string `json:"raw_body"`
	Expect  struct {
		Kind          string            `json:"kind"`
		HTTP          int               `json:"http"`
		Code          string            `json:"code"`
		Message       string            `json:"message"`
		Data          map[string]string `json:"data"`
		OfficialHTTP  int               `json:"official_http"`
		OfficialCode  string            `json:"official_code"`
	} `json:"expect"`
}

const goldenChannelProject = "sxtl-01"

func loadGoldenCases(t *testing.T) []goldenCase {
	t.Helper()
	path := filepath.Join("testdata", "golden_validation_cases.json")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var cases []goldenCase
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.NotEmpty(t, cases)
	return cases
}

func TestGoldenValidationCases(t *testing.T) {
	cases := loadGoldenCases(t)
	passed, reproduced := 0, 0
	for _, testCase := range cases {
		testCase := testCase
		body := strings.ReplaceAll(testCase.RawBody, "__PROJECT__", goldenChannelProject)
		t.Run(fmt.Sprintf("%s/%s", testCase.Action, testCase.Name), func(t *testing.T) {
			request, contractErr := ValidateAssetContract(testCase.Action, []byte(body), ContractOptions{
				Project: goldenChannelProject, Account: "2100000000", Service: "ark",
			})
			if testCase.Expect.Kind == "pass" {
				require.NoError(t, errOrNil(contractErr), "official accepted this body; gateway must validate it too")
				require.NotNil(t, request)
				passed++
				return
			}
			require.Error(t, contractErr, "official rejected this body; gateway must reproduce it")
			assert.Equal(t, testCase.Expect.HTTP, contractErr.Status, "status")
			assert.Equal(t, testCase.Expect.Code, contractErr.Code, "code")
			assert.Equal(t, testCase.Expect.Message, contractErr.Message, "message")
			if len(testCase.Expect.Data) > 0 {
				require.NotNil(t, contractErr.Data)
				assert.Equal(t, testCase.Expect.Data, contractErr.Data, "data")
			}
			reproduced++
		})
	}
	t.Logf("golden cases: %d pass-through, %d locally reproduced", passed, reproduced)
}

func errOrNil(err *ContractError) error {
	if err == nil {
		return nil
	}
	return err
}

// TestProjectNameSmuggling pins the duplicate-key and case-variant
// ProjectName vectors measured by the official IAM probes: every
// case-insensitive occurrence must name the channel project, the empty
// string, or the official default; anything else is denied before the body
// is even parsed, and broken JSON still leaks its early ProjectName.
func TestProjectNameSmuggling(t *testing.T) {
	channel := goldenChannelProject
	denied := []string{
		`{"ProjectName":"other"}`,
		`{"ProjectName":"` + channel + `","projectname":"other"}`,
		`{"projectname":"other","ProjectName":"` + channel + `"}`,
		`{"ProjectName":"default","PROJECTNAME":"other"}`,
		`{"ProjectName":5}`,
		`{"ProjectName":"other","Filter":
			{"GroupType":"AIGC"}}`,
	}
	for _, body := range denied {
		body := strings.ReplaceAll(body, "\n\t\t", "")
		assert.NotNil(t, scanProjectName([]byte(body), channel), body)
	}
	allowed := []string{
		`{}`,
		`{"ProjectName":"` + channel + `"}`,
		`{"ProjectName":"default"}`,
		`{"ProjectName":"default","projectname":"` + channel + `"}`,
		`{"ProjectName":null}`,
		`{"ProjectName":""}`,
		`{"ProjectName":"` + channel + `","Filter":`,
	}
	for _, body := range allowed {
		assert.Nil(t, scanProjectName([]byte(body), channel), body)
	}
}

// TestForwardBodyCanonicalization verifies the upstream body: known keys only,
// canonical spellings, channel project injected, model and case-variants gone.
func TestForwardBodyCanonicalization(t *testing.T) {
	body := `{"model":"client-model","Filter":{"GroupType":" AIGC ","GroupIds":["g-1"]},"filter":{"GroupType":"AIGC","GroupIds":["g-2","g-2",""]},"pagesize":2,"PageNumber":1,"projectname":"default","ProjectName":"default"}`
	request, contractErr := ValidateAssetContract("ListAssetGroups", []byte(body), ContractOptions{Project: goldenChannelProject})
	require.NoError(t, errOrNil(contractErr))
	forward := string(request.ForwardBody())
	assert.NotContains(t, forward, "model")
	assert.NotContains(t, forward, "projectname")
	assert.NotContains(t, forward, "default")
	assert.Contains(t, forward, `"ProjectName":"`+goldenChannelProject+`"`)
	assert.Contains(t, forward, `"GroupType":"AIGC"`)
	assert.Contains(t, forward, `"PageSize":2`)
	assert.Contains(t, forward, `"PageNumber":1`)
	assert.NotContains(t, forward, `"GroupIds":null`)

	// ListAssets forwards the raw GroupType (official matches 0 items for
	// padded values), unlike ListAssetGroups which trims it.
	body = `{"Filter":{"GroupType":" AIGC "}}`
	request, contractErr = ValidateAssetContract("ListAssets", []byte(body), ContractOptions{Project: goldenChannelProject})
	require.NoError(t, errOrNil(contractErr))
	assert.Contains(t, string(request.ForwardBody()), `"GroupType":" AIGC "`)

	// Visual session forward keeps the raw token.
	request, contractErr = ValidateAssetContract("GetVisualValidateResult", []byte(`{"BytedToken":" vvs-abc "}`), ContractOptions{Project: goldenChannelProject})
	require.NoError(t, errOrNil(contractErr))
	assert.Contains(t, string(request.ForwardBody()), `"BytedToken":" vvs-abc "`)
}
