package middleware

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/service/volcasset"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ladderCase pins one rung of the official gateway error ladder, exactly as
// measured against ark.cn-beijing.volcengineapi.com (asset_contract_probe6/13).
type ladderCase struct {
	name           string
	status         int
	code           string
	metadataKeys   []string
	build          func(t *testing.T, token *tokenFixture) *http.Request
	skipSignature  bool
	overrideSecret string
}

type tokenFixture struct {
	accessKey string
	secretKey string
}

func TestVolcAssetTokenAuthOfficialLadder(t *testing.T) {
	token := setupVolcAssetAuthTest(t)
	fixture := &tokenFixture{accessKey: *token.VolcAccessKey, secretKey: *token.VolcSecretKey}
	downstream := 0
	engine := gin.New()
	engine.POST("/", VolcAssetTokenAuth(), func(c *gin.Context) {
		downstream++
		c.Status(http.StatusNoContent)
	})
	baseBody := []byte(`{"Filter":{"GroupType":"AIGC"}}`)
	target := "/?Action=ListAssetGroups&Version=2024-01-01"
	dramartTarget := "/?Action=ArkListAssets&Version=2026-01-12"

	cases := []ladderCase{
		{
			name:  "missing action (3-key metadata)",
			status: http.StatusBadRequest, code: "MissingParameter",
			metadataKeys: []string{"RequestId", "Version", "Error"},
			build: func(t *testing.T, f *tokenFixture) *http.Request {
				return httptest.NewRequest(http.MethodPost, "/?Version=2024-01-01", bytes.NewReader(baseBody))
			},
		},
		{
			name:  "missing version (3-key metadata)",
			status: http.StatusBadRequest, code: "MissingParameter",
			metadataKeys: []string{"RequestId", "Action", "Error"},
			build: func(t *testing.T, f *tokenFixture) *http.Request {
				return httptest.NewRequest(http.MethodPost, "/?Action=ListAssetGroups", bytes.NewReader(baseBody))
			},
		},
		{
			name:  "no authorization (4-key metadata)",
			status: http.StatusBadRequest, code: "InvalidCredential",
			metadataKeys: []string{"RequestId", "Action", "Version", "Error"},
			build: func(t *testing.T, f *tokenFixture) *http.Request {
				request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(baseBody))
				return request
			},
			skipSignature: true,
		},
		{
			name:  "malformed authorization (4-key metadata)",
			status: http.StatusBadRequest, code: "InvalidAuthorization",
			metadataKeys: []string{"RequestId", "Action", "Version", "Error"},
			build: func(t *testing.T, f *tokenFixture) *http.Request {
				request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(baseBody))
				request.Header.Set("Authorization", "HMAC-SHA256 Credential=only")
				return request
			},
			skipSignature: true,
		},
		{
			name:  "unknown service (5-key metadata, service echoed)",
			status: http.StatusNotFound, code: "ServiceNotFound",
			metadataKeys: []string{"RequestId", "Action", "Version", "Service", "Region", "Error"},
			build: func(t *testing.T, f *tokenFixture) *http.Request {
				request := signedVolcAssetRequestWithProfile(t, f.accessKey, f.secretKey, "foo", "2024-01-01", target, baseBody)
				return request
			},
		},
		{
			name:  "unknown action for version",
			status: http.StatusNotFound, code: "InvalidActionOrVersion",
			metadataKeys: []string{"RequestId", "Action", "Version", "Service", "Region", "Error"},
			build: func(t *testing.T, f *tokenFixture) *http.Request {
				return signedVolcAssetRequestWithProfile(t, f.accessKey, f.secretKey, "ark", "2024-01-01", "/?Action=NoSuchAction&Version=2024-01-01", baseBody)
			},
		},
		{
			name:  "dramart action under ark scope",
			status: http.StatusNotFound, code: "InvalidActionOrVersion",
			metadataKeys: []string{"RequestId", "Action", "Version", "Service", "Region", "Error"},
			build: func(t *testing.T, f *tokenFixture) *http.Request {
				return signedVolcAssetRequestWithProfile(t, f.accessKey, f.secretKey, "ark", "2024-01-01", "/?Action=ArkListAssetGroups&Version=2024-01-01", baseBody)
			},
		},
		{
			name:  "expired signature (5-key metadata)",
			status: http.StatusBadRequest, code: "InvalidTimestamp",
			metadataKeys: []string{"RequestId", "Action", "Version", "Service", "Region", "Error"},
			build: func(t *testing.T, f *tokenFixture) *http.Request {
				request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(baseBody))
				request.Header.Set("Content-Type", "application/json")
				require.NoError(t, volcasset.SignRequest(request, baseBody, volcasset.SignConfig{
					AccessKey: f.accessKey, SecretKey: f.secretKey, Region: "cn-beijing",
					Service: "ark", Version: "2024-01-01", Now: time.Now().UTC().Add(-time.Hour),
				}))
				return request
			},
		},
		{
			name:  "wrong region scope",
			status: http.StatusBadRequest, code: "InvalidEndpoint",
			metadataKeys: []string{"RequestId", "Action", "Version", "Service", "Region", "Error"},
			build: func(t *testing.T, f *tokenFixture) *http.Request {
				return signedVolcAssetRequestWithProfile(t, f.accessKey, f.secretKey, "ark", "2024-01-01", "/?Action=ListAssetGroups&Version=2024-01-01", baseBody)
			},
			overrideSecret: "region:ap-southeast-1",
		},
		{
			name:  "unknown access key",
			status: http.StatusUnauthorized, code: "InvalidAccessKey",
			metadataKeys: []string{"RequestId", "Action", "Version", "Service", "Region", "Error"},
			build: func(t *testing.T, f *tokenFixture) *http.Request {
				return signedVolcAssetRequestWithProfile(t, "NAK_missing", f.secretKey, "ark", "2024-01-01", target, baseBody)
			},
		},
		{
			name:  "signature mismatch",
			status: http.StatusUnauthorized, code: "SignatureDoesNotMatch",
			metadataKeys: []string{"RequestId", "Action", "Version", "Service", "Region", "Error"},
			build: func(t *testing.T, f *tokenFixture) *http.Request {
				return signedVolcAssetRequestWithProfile(t, f.accessKey, "wrong-secret", "ark", "2024-01-01", target, baseBody)
			},
		},
		{
			name:  "case-variant action passes signature then business 400",
			status: http.StatusBadRequest, code: "InvalidAction",
			metadataKeys: []string{"RequestId", "Action", "Version", "Service", "Region", "Error"},
			build: func(t *testing.T, f *tokenFixture) *http.Request {
				return signedVolcAssetRequestWithProfile(t, f.accessKey, f.secretKey, "ark", "2024-01-01", "/?Action=listassetgroups&Version=2024-01-01", baseBody)
			},
		},
		{
			name:  "dramart scope with dramart action and version succeeds",
			status: http.StatusNoContent, code: "",
			build: func(t *testing.T, f *tokenFixture) *http.Request {
				return signedVolcAssetRequestWithProfile(t, f.accessKey, f.secretKey, "dramart", "2026-01-12", dramartTarget, baseBody)
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			request := tc.build(t, fixture)
			if tc.overrideSecret != "" {
				// Re-sign with a different region by rebuilding the header scope.
				request.Header.Del("Authorization")
				region := strings.TrimPrefix(tc.overrideSecret, "region:")
				require.NoError(t, volcasset.SignRequest(request, baseBody, volcasset.SignConfig{
					AccessKey: fixture.accessKey, SecretKey: fixture.secretKey, Region: region,
					Service: "ark", Version: "2024-01-01", Now: time.Now().UTC(),
				}))
			}
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			assert.Equal(t, tc.status, response.Code, response.Body.String())
			if tc.code != "" {
				assert.Contains(t, response.Body.String(), `"`+tc.code+`"`)
			}
			if len(tc.metadataKeys) > 0 {
				var envelope struct {
					ResponseMetadata map[string]json.RawMessage `json:"ResponseMetadata"`
				}
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &envelope))
				require.NotNil(t, envelope.ResponseMetadata)
				keys := make([]string, 0, len(envelope.ResponseMetadata))
				for key := range envelope.ResponseMetadata {
					keys = append(keys, key)
				}
				assert.ElementsMatch(t, tc.metadataKeys, keys)
			}
		})
	}
	assert.Equal(t, 1, downstream)
}
