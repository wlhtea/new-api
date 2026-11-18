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
	// ActionCreateVisualValidateSession and ActionGetVisualValidateResult are
	// the real-person (LivenessFace) verification actions of the official
	// private-domain asset API.
	ActionCreateVisualValidateSession = "CreateVisualValidateSession"
	ActionGetVisualValidateResult     = "GetVisualValidateResult"
)

// Profile contains the fixed signing and endpoint metadata for one protocol.
type Profile struct {
	Protocol       string
	Service        string
	Version        string
	ActionPrefix   string
	DefaultBaseURL string
}

// ProfileVersionArk / ProfileVersionDramart are the only versions each service
// exposes on the official endpoint.
const (
	ProfileVersionArk     = "2024-01-01"
	ProfileVersionDramart = "2026-01-12"
)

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
	ActionCreateVisualValidateSession: {},
	ActionGetVisualValidateResult:     {},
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
		Version:        ProfileVersionArk,
		ActionPrefix:   "",
		DefaultBaseURL: "https://open.volcengineapi.com",
	},
	ProtocolDramart: {
		Protocol:       ProtocolDramart,
		Service:        "dramart",
		Version:        ProfileVersionDramart,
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

// ResolveServiceProfile maps the credential scope service to its profile.
// Only ark and dramart exist on this gateway; anything else mirrors the
// official ServiceNotFound response.
func ResolveServiceProfile(service string) (Profile, bool) {
	profile, ok := profiles[service]
	return profile, ok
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

// IsOfficialAssetUpstream reports whether the host belongs to the official
// Volcengine API endpoints. Responses from official hosts pass through byte
// for byte; third-party (supplier fork) hosts get the key whitelist and error
// redaction applied.
func IsOfficialAssetUpstream(baseURL string) bool {
	host := strings.TrimSpace(baseURL)
	if idx := strings.Index(host, "://"); idx >= 0 {
		host = host[idx+3:]
	}
	if idx := strings.IndexAny(host, "/?#"); idx >= 0 {
		host = host[:idx]
	}
	host = strings.ToLower(strings.Split(host, ":")[0])
	return strings.HasSuffix(host, "volcengineapi.com") || strings.HasSuffix(host, "volces.com")
}
