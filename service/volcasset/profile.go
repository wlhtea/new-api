package volcasset

import (
	"fmt"
	"strings"
)

const (
	ProtocolArk            = "ark"
	ProtocolDramart        = "dramart"
	ActionCreateAssetGroup = "CreateAssetGroup"
	ActionListAssetGroups  = "ListAssetGroups"
	ActionGetAssetGroup    = "GetAssetGroup"
	ActionUpdateAssetGroup = "UpdateAssetGroup"
	ActionDeleteAssetGroup = "DeleteAssetGroup"
	ActionCreateAsset      = "CreateAsset"
	ActionGetAsset         = "GetAsset"
	ActionListAssets       = "ListAssets"
	ActionUpdateAsset      = "UpdateAsset"
	ActionDeleteAsset      = "DeleteAsset"
)

// Profile contains the fixed signing and endpoint metadata for one protocol.
type Profile struct {
	Protocol       string
	Service        string
	Version        string
	ActionPrefix   string
	DefaultBaseURL string
}

var logicalActions = map[string]struct{}{
	ActionCreateAssetGroup: {},
	ActionListAssetGroups:  {},
	ActionGetAssetGroup:    {},
	ActionUpdateAssetGroup: {},
	ActionDeleteAssetGroup: {},
	ActionCreateAsset:      {},
	ActionGetAsset:         {},
	ActionListAssets:       {},
	ActionUpdateAsset:      {},
	ActionDeleteAsset:      {},
}

// Only these Dramart actions have been observed against the real upstream.
// Keep every other action fail closed until its wire contract is confirmed.
var dramartObservedActions = map[string]struct{}{
	ActionCreateAssetGroup: {},
	ActionListAssetGroups:  {},
	ActionCreateAsset:      {},
	ActionGetAsset:         {},
	ActionListAssets:       {},
}

var profiles = map[string]Profile{
	ProtocolArk: {
		Protocol:       ProtocolArk,
		Service:        "ark",
		Version:        "2024-01-01",
		ActionPrefix:   "",
		DefaultBaseURL: "https://open.volcengineapi.com",
	},
	ProtocolDramart: {
		Protocol:       ProtocolDramart,
		Service:        "dramart",
		Version:        "2026-01-12",
		ActionPrefix:   "Ark",
		DefaultBaseURL: "https://open.volcengineapi.com",
	},
}

// ResolveProfile returns the requested protocol profile. An empty protocol
// selects Ark for compatibility with channels created before protocol selection.
func ResolveProfile(protocol string) (Profile, error) {
	if protocol == "" {
		protocol = ProtocolArk
	}
	profile, ok := profiles[protocol]
	if !ok {
		return Profile{}, fmt.Errorf("unknown volc asset protocol %q", protocol)
	}
	return profile, nil
}

// UpstreamAction validates a canonical logical action and applies the
// protocol's upstream prefix.
func UpstreamAction(protocol, logicalAction string) (string, error) {
	profile, err := ResolveProfile(protocol)
	if err != nil {
		return "", err
	}
	if _, ok := logicalActions[logicalAction]; !ok {
		return "", fmt.Errorf("unknown volc asset action %q", logicalAction)
	}
	if profile.Protocol == ProtocolDramart {
		if _, observed := dramartObservedActions[logicalAction]; !observed {
			return "", fmt.Errorf("volc asset action %q is not confirmed for protocol %q", logicalAction, profile.Protocol)
		}
	}
	return profile.ActionPrefix + logicalAction, nil
}

// ParseAction resolves either a canonical logical action or its exact upstream
// spelling to the canonical logical action. Unknown values are rejected.
func ParseAction(protocol, action string) (string, error) {
	profile, err := ResolveProfile(protocol)
	if err != nil {
		return "", err
	}
	if _, ok := logicalActions[action]; ok {
		return action, nil
	}
	if profile.ActionPrefix != "" {
		logicalAction := strings.TrimPrefix(action, profile.ActionPrefix)
		if logicalAction != action {
			if _, ok := logicalActions[logicalAction]; ok {
				return logicalAction, nil
			}
		}
	}
	return "", fmt.Errorf("unknown volc asset action %q for protocol %q", action, profile.Protocol)
}
