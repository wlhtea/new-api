package controller

import (
	"encoding/json"
	"io"
	"reflect"
	"strings"

	"github.com/QuantumNous/new-api/model"
)

// taskPluginHasAssetOwnershipScope reports whether a type 61 channel's old or
// new state can contain asset ownership configuration. Malformed non-empty JSON
// fails closed because the classifier cannot prove that the state is unrelated.
func taskPluginHasAssetOwnershipScope(channelType int, setting *string, otherInfo string) bool {
	if channelType != 61 {
		return false
	}
	if setting != nil && strings.TrimSpace(*setting) != "" {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(*setting), &fields); err != nil || fields == nil {
			return true
		}
		if raw, ok := fields["enforce_asset_ownership"]; ok {
			switch strings.TrimSpace(string(raw)) {
			case "true":
				return true
			case "false":
			default:
				return true
			}
		}
	}
	if strings.TrimSpace(otherInfo) != "" {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(otherInfo), &fields); err != nil || fields == nil {
			return true
		}
		if _, ok := fields["backend_id"]; ok {
			return true
		}
		if _, ok := fields["project_name"]; ok {
			return true
		}
	}
	return false
}

// taskPluginJSONObjectsSemanticallyEqual ignores JSON whitespace and object key
// order without allowing malformed or non-object values to fail open.
func taskPluginJSONObjectsSemanticallyEqual(a, b string) bool {
	decode := func(raw string) (map[string]any, bool) {
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		var value map[string]any
		if err := decoder.Decode(&value); err != nil || value == nil {
			return nil, false
		}
		if err := decoder.Decode(&struct{}{}); err != io.EOF {
			return nil, false
		}
		return value, true
	}
	aValue, aOK := decode(a)
	bValue, bOK := decode(b)
	return aOK && bOK && reflect.DeepEqual(aValue, bValue)
}

func channelHasSensitiveChanges(channel *PatchChannel, origin *model.Channel, requestData map[string]any) bool {
	effectiveType := channel.Type
	if _, ok := requestData["type"]; !ok {
		effectiveType = origin.Type
	}
	effectiveSetting := channel.Setting
	if _, ok := requestData["setting"]; !ok {
		effectiveSetting = origin.Setting
	}
	effectiveOtherInfo := channel.OtherInfo
	if _, ok := requestData["other_info"]; !ok {
		effectiveOtherInfo = origin.OtherInfo
	}

	if _, ok := requestData["type"]; ok && channel.Type != origin.Type {
		return true
	}
	if _, ok := requestData["key"]; ok && channel.Key != "" && channel.Key != origin.Key {
		return true
	}
	if _, ok := requestData["base_url"]; ok && !equalStringPtr(channel.BaseURL, origin.BaseURL) {
		return true
	}
	if _, ok := requestData["openai_organization"]; ok && !equalStringPtr(channel.OpenAIOrganization, origin.OpenAIOrganization) {
		return true
	}
	if _, ok := requestData["header_override"]; ok && !equalStringPtr(channel.HeaderOverride, origin.HeaderOverride) {
		return true
	}
	if _, ok := requestData["param_override"]; ok && !equalStringPtr(channel.ParamOverride, origin.ParamOverride) {
		return true
	}
	if _, ok := requestData["setting"]; ok && !equalStringPtr(channel.Setting, origin.Setting) {
		originScoped := taskPluginHasAssetOwnershipScope(origin.Type, origin.Setting, origin.OtherInfo)
		updatedScoped := taskPluginHasAssetOwnershipScope(effectiveType, effectiveSetting, effectiveOtherInfo)
		semanticallyEqual := origin.Setting != nil && channel.Setting != nil &&
			taskPluginJSONObjectsSemanticallyEqual(*origin.Setting, *channel.Setting)
		if origin.Type != 61 || effectiveType != 61 || (!originScoped && !updatedScoped) || !semanticallyEqual {
			return true
		}
	}
	if _, ok := requestData["other"]; ok && channel.Other != origin.Other {
		return true
	}
	if _, ok := requestData["settings"]; ok && channel.OtherSettings != origin.OtherSettings {
		return true
	}
	if _, ok := requestData["other_info"]; ok && channel.OtherInfo != origin.OtherInfo {
		if origin.Type == 64 || effectiveType == 64 {
			return true
		}
		originScoped := taskPluginHasAssetOwnershipScope(origin.Type, origin.Setting, origin.OtherInfo)
		updatedScoped := taskPluginHasAssetOwnershipScope(effectiveType, effectiveSetting, effectiveOtherInfo)
		if originScoped || updatedScoped {
			if origin.Type != 61 || effectiveType != 61 ||
				!taskPluginJSONObjectsSemanticallyEqual(origin.OtherInfo, channel.OtherInfo) {
				return true
			}
		}
	}
	if _, ok := requestData["key_mode"]; ok && channel.KeyMode != nil {
		return true
	}
	// Fail closed: any field present in the request that is neither a known
	// sensitive field (gated above) nor an explicitly classified non-sensitive
	// field must be treated as sensitive. This keeps a newly added channel field
	// from silently becoming editable by ChannelWrite-only admins until it is
	// consciously classified in channelNonSensitiveFields.
	for field := range requestData {
		if _, ok := channelSensitiveFields[field]; ok {
			continue
		}
		if _, ok := channelNonSensitiveFields[field]; ok {
			continue
		}
		if _, ok := channelOperationalFields[field]; ok {
			continue
		}
		if _, ok := channelReadOnlyFields[field]; ok {
			continue
		}
		return true
	}
	return false
}

// channelSensitiveFields lists the channel fields whose modification requires
// ChannelSensitiveWrite. They are each checked individually in
// channelHasSensitiveChanges with a precise old-vs-new comparison; this set is
// used to exclude them from the fail-closed scan for unknown fields.
var channelSensitiveFields = map[string]struct{}{
	"type":                {},
	"key":                 {},
	"base_url":            {},
	"openai_organization": {},
	"header_override":     {},
	"param_override":      {},
	"setting":             {},
	"other":               {},
	"settings":            {},
	"key_mode":            {},
}

// channelOperationalFields lists fields managed by operation endpoints instead
// of the general channel edit endpoint.
var channelOperationalFields = map[string]struct{}{
	"status": {},
}

// channelReadOnlyFields lists server-managed/accounting fields that the general
// channel edit endpoint must ignore even if a client sends them.
var channelReadOnlyFields = map[string]struct{}{
	"created_time":         {},
	"test_time":            {},
	"response_time":        {},
	"balance":              {},
	"balance_updated_time": {},
	"used_quota":           {},
}

func clearChannelReadOnlyFields(channel *PatchChannel, requestData map[string]any) {
	if _, ok := requestData["created_time"]; ok {
		channel.CreatedTime = 0
	}
	if _, ok := requestData["test_time"]; ok {
		channel.TestTime = 0
	}
	if _, ok := requestData["response_time"]; ok {
		channel.ResponseTime = 0
	}
	if _, ok := requestData["balance"]; ok {
		channel.Balance = 0
	}
	if _, ok := requestData["balance_updated_time"]; ok {
		channel.BalanceUpdatedTime = 0
	}
	if _, ok := requestData["used_quota"]; ok {
		channel.UsedQuota = 0
	}
}

// channelNonSensitiveFields lists routing / server-managed channel
// fields a ChannelWrite admin may edit without ChannelSensitiveWrite. When a new
// field is added to model.Channel it must be added to either this set or
// channelSensitiveFields or channelOperationalFields; otherwise it falls through
// to the fail-closed branch and is treated as sensitive. The
// TestChannelFieldsAreClassified guard test enforces this.
var channelNonSensitiveFields = map[string]struct{}{
	"id":                  {},
	"test_model":          {},
	"name":                {},
	"weight":              {},
	"models":              {},
	"group":               {},
	"model_mapping":       {},
	"status_code_mapping": {},
	"priority":            {},
	"auto_ban":            {},
	"other_info":          {},
	"tag":                 {},
	"remark":              {},
	"channel_info":        {},
	"multi_key_mode":      {},
}
