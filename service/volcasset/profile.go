package volcasset

import "fmt"

const (
	ProtocolArk       = "ark"
	ProtocolDramart   = "dramart"
	ActionCreateAsset = "CreateAsset"
)

// Profile contains the fixed signing and endpoint metadata for one protocol.
type Profile struct {
	Protocol       string
	Service        string
	Version        string
	ActionPrefix   string
	DefaultBaseURL string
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
		DefaultBaseURL: "https://dramart.volcengine-api.com",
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
	if logicalAction != ActionCreateAsset {
		return "", fmt.Errorf("unknown volc asset action %q", logicalAction)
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
	if action == ActionCreateAsset || action == profile.ActionPrefix+ActionCreateAsset {
		return ActionCreateAsset, nil
	}
	return "", fmt.Errorf("unknown volc asset action %q for protocol %q", action, profile.Protocol)
}
