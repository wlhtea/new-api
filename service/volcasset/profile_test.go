package volcasset

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVolcAssetProfiles(t *testing.T) {
	tests := []struct {
		name     string
		protocol string
		want     Profile
	}{
		{
			name:     "empty protocol defaults to ark",
			protocol: "",
			want: Profile{
				Protocol:       "ark",
				Service:        "ark",
				Version:        "2024-01-01",
				ActionPrefix:   "",
				DefaultBaseURL: "https://open.volcengineapi.com",
			},
		},
		{
			name:     "explicit ark",
			protocol: "ark",
			want: Profile{
				Protocol:       "ark",
				Service:        "ark",
				Version:        "2024-01-01",
				ActionPrefix:   "",
				DefaultBaseURL: "https://open.volcengineapi.com",
			},
		},
		{
			name:     "dramart",
			protocol: "dramart",
			want: Profile{
				Protocol:       "dramart",
				Service:        "dramart",
				Version:        "2026-01-12",
				ActionPrefix:   "Ark",
				DefaultBaseURL: "https://dramart.volcengine-api.com",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolveProfile(tt.protocol)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestVolcAssetProfileRejectsUnknownProtocol(t *testing.T) {
	for _, protocol := range []string{"unknown", "ARK", "dramart ", " "} {
		t.Run(protocol, func(t *testing.T) {
			profile, err := ResolveProfile(protocol)
			assert.Error(t, err)
			assert.Equal(t, Profile{}, profile)
		})
	}
}

func TestVolcAssetUpstreamAction(t *testing.T) {
	logicalActions := []string{
		"CreateAssetGroup", "ListAssetGroups", "GetAssetGroup", "UpdateAssetGroup", "DeleteAssetGroup",
		"CreateAsset", "GetAsset", "ListAssets", "UpdateAsset", "DeleteAsset",
	}
	for _, protocol := range []string{"", ProtocolArk} {
		for _, logicalAction := range logicalActions {
			t.Run(protocol+"/"+logicalAction, func(t *testing.T) {
				got, err := UpstreamAction(protocol, logicalAction)
				require.NoError(t, err)
				assert.Equal(t, logicalAction, got)
			})
		}
	}
	for _, logicalAction := range []string{"ListAssetGroups", "ListAssets"} {
		t.Run("dramart/"+logicalAction, func(t *testing.T) {
			got, err := UpstreamAction(ProtocolDramart, logicalAction)
			require.NoError(t, err)
			assert.Equal(t, "Ark"+logicalAction, got)
		})
	}
}

func TestVolcAssetDramartUnobservedActionsFailClosed(t *testing.T) {
	for _, logicalAction := range []string{
		"CreateAssetGroup", "GetAssetGroup", "UpdateAssetGroup", "DeleteAssetGroup",
		"CreateAsset", "GetAsset", "UpdateAsset", "DeleteAsset",
	} {
		t.Run(logicalAction, func(t *testing.T) {
			got, err := UpstreamAction(ProtocolDramart, logicalAction)
			assert.Error(t, err)
			assert.Empty(t, got)
		})
	}
}

func TestVolcAssetUpstreamActionRejectsUnknownProtocol(t *testing.T) {
	action, err := UpstreamAction("unknown", "CreateAsset")
	assert.Error(t, err)
	assert.Empty(t, action)
}

func TestVolcAssetUpstreamActionRejectsUnknownAction(t *testing.T) {
	for _, protocol := range []string{"", ProtocolDramart} {
		for _, logicalAction := range []string{"", "UploadAsset", "ArkCreateAsset", "createasset", " CreateAsset"} {
			t.Run(protocol+"/"+logicalAction, func(t *testing.T) {
				action, err := UpstreamAction(protocol, logicalAction)
				assert.Error(t, err)
				assert.Empty(t, action)
			})
		}
	}
}

func TestVolcAssetParseAction(t *testing.T) {
	logicalActions := []string{
		"CreateAssetGroup", "ListAssetGroups", "GetAssetGroup", "UpdateAssetGroup", "DeleteAssetGroup",
		"CreateAsset", "GetAsset", "ListAssets", "UpdateAsset", "DeleteAsset",
	}
	for _, protocol := range []string{"", ProtocolArk, ProtocolDramart} {
		for _, logicalAction := range logicalActions {
			inputs := []string{logicalAction}
			if protocol == ProtocolDramart {
				inputs = append(inputs, "Ark"+logicalAction)
			}
			for _, input := range inputs {
				t.Run(protocol+"/"+input, func(t *testing.T) {
					action, err := ParseAction(protocol, input)
					require.NoError(t, err)
					assert.Equal(t, logicalAction, action)
				})
			}
		}
	}
}

func TestVolcAssetParseActionRejectsUnknownProtocol(t *testing.T) {
	action, err := ParseAction("unknown", ActionCreateAsset)
	assert.Error(t, err)
	assert.Empty(t, action)
}

func TestVolcAssetParseActionRejectsUnknownAction(t *testing.T) {
	tests := []struct {
		name     string
		protocol string
		action   string
	}{
		{name: "empty", protocol: ProtocolArk, action: ""},
		{name: "unsupported logical action", protocol: ProtocolDramart, action: "UploadAsset"},
		{name: "unsupported upstream action", protocol: ProtocolDramart, action: "ArkUploadAsset"},
		{name: "unexpected prefix", protocol: ProtocolArk, action: "ArkCreateAsset"},
		{name: "case mismatch", protocol: ProtocolDramart, action: "arkCreateAsset"},
		{name: "whitespace mismatch", protocol: ProtocolDramart, action: "ArkCreateAsset "},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			action, err := ParseAction(tt.protocol, tt.action)
			assert.Error(t, err)
			assert.Empty(t, action)
		})
	}
}
