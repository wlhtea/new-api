package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	relaytypes "github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/volcasset"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	volcAssetDefaultRegion    = "cn-beijing"
	volcAssetMaxResponseBytes = 8 << 20
	volcAssetNameLimit        = 64
)

var volcAssetUnsafeNameRun = regexp.MustCompile(`[^\p{L}\p{N}-]+`)

func sanitizeVolcAssetNamePart(value, fallback string) string {
	value = strings.Trim(volcAssetUnsafeNameRun.ReplaceAllString(strings.TrimSpace(value), "-"), "-")
	if value == "" {
		return fallback
	}
	return value
}

func buildVolcAssetName(c *gin.Context, custom string) string {
	username := sanitizeVolcAssetNamePart(common.GetContextKeyString(c, constant.ContextKeyUserName), "unknown")
	tokenKey := strings.TrimPrefix(common.GetContextKeyString(c, constant.ContextKeyTokenKey), "sk-")
	tokenTail := "nokey"
	if len(tokenKey) > 6 {
		tokenTail = sanitizeVolcAssetNamePart(tokenKey[len(tokenKey)-6:], "nokey")
	}
	name := fmt.Sprintf("%s_%s_%s", username, tokenTail, time.Now().Format("20060102-150405"))
	if custom = sanitizeVolcAssetNamePart(custom, ""); custom != "" {
		name += "_" + custom
	}
	// The official API rejects asset names longer than 64 characters; the
	// provenance prefix must never push a valid client name over that limit.
	runes := []rune(name)
	if len(runes) > volcAssetNameLimit {
		name = string(runes[:volcAssetNameLimit])
	}
	return name
}

func writeVolcAssetError(c *gin.Context, status int, code, message string) {
	volcasset.WriteError(c, status, code, message)
}

func beginVolcAssetBilling(c *gin.Context) (*relaycommon.RelayInfo, bool) {
	info, err := relaycommon.GenRelayInfo(c, relaytypes.RelayFormatTask, nil, nil)
	if err != nil {
		writeVolcAssetError(c, http.StatusInternalServerError, "BillingUnavailable", "failed to initialize billing")
		return nil, false
	}
	info.InitChannelMeta(c)
	if _, configured := ratio_setting.GetModelPrice(info.OriginModelName, false); !configured {
		writeVolcAssetError(c, http.StatusBadRequest, "model_price_error", "model price is not configured")
		return nil, false
	}
	priceData, err := helper.ModelPriceHelperPerCall(c, info)
	if err != nil {
		writeVolcAssetError(c, http.StatusBadRequest, "model_price_error", "model price is not configured")
		return nil, false
	}
	info.PriceData = priceData
	if apiErr := service.PreConsumeBilling(c, priceData.Quota, info); apiErr != nil {
		status := apiErr.StatusCode
		if status == 0 {
			status = http.StatusForbidden
		}
		writeVolcAssetError(c, status, string(apiErr.GetErrorCode()), "billing pre-consume failed")
		return nil, false
	}
	return info, true
}

func finishVolcAssetBilling(c *gin.Context, info *relaycommon.RelayInfo) {
	priceData := info.PriceData
	if err := service.SettleBilling(c, info, priceData.Quota); err != nil {
		common.SysError(common.LogText("settle Volcengine asset billing error: %s", err.Error()))
	}
	info.FirstResponseTime = time.Now()
	other := service.GenerateTextOtherInfo(c, info, priceData.ModelRatio, priceData.GroupRatioInfo.GroupRatio,
		priceData.CompletionRatio, 0, priceData.CacheRatio, priceData.ModelPrice, priceData.GroupRatioInfo.GroupSpecialRatio)
	model.RecordConsumeLog(c, info.UserId, model.RecordConsumeLogParams{
		ChannelId: info.ChannelId,
		ModelName: info.OriginModelName,
		TokenName: common.GetContextKeyString(c, "token_name"),
		Quota:     priceData.Quota,
		TokenId:   info.TokenId,
		Group:     info.UsingGroup,
		Other:     other,
	})
	model.UpdateUserUsedQuotaAndRequestCount(info.UserId, priceData.Quota)
	model.UpdateChannelUsedQuota(info.ChannelId, priceData.Quota)
}

func volcAssetAuditContent(action, resourceID string, info *relaycommon.RelayInfo) string {
	content, _ := json.Marshal(struct {
		Action     string `json:"action"`
		ResourceID string `json:"resource_id"`
		ChannelID  int    `json:"channel_id"`
	}{Action: action, ResourceID: resourceID, ChannelID: info.ChannelId})
	return string(content)
}

func auditVolcAssetCreateOrphan(c *gin.Context, info *relaycommon.RelayInfo, status int, resourceID, cause string) {
	common.SysError(common.LogText("Volcengine CreateAsset orphan fail-closed: resource_id=%q cause=%s", resourceID, cause))
	model.RecordAuditLog(c, model.AuditLog{
		UserId: info.UserId, ActorRole: c.GetInt("role"), Category: model.AuditCategorySecurity,
		Action: "volc_asset.create_asset_orphan", Content: volcAssetAuditContent(volcasset.ActionCreateAsset, resourceID, info),
		Status: status, Success: false,
	})
}

func auditVolcAssetCreateGroupOrphan(c *gin.Context, info *relaycommon.RelayInfo, status int, resourceID, cause string) {
	common.SysError(common.LogText("Volcengine CreateAssetGroup orphan fail-closed: resource_id=%q cause=%s", resourceID, cause))
	model.RecordAuditLog(c, model.AuditLog{
		UserId: info.UserId, ActorRole: c.GetInt("role"), Category: model.AuditCategorySecurity,
		Action: "volc_asset.create_asset_group_orphan", Content: volcAssetAuditContent(volcasset.ActionCreateAssetGroup, resourceID, info),
		Status: status, Success: false,
	})
}

type volcAssetProbeError struct {
	status int
	code   string
}

func (e *volcAssetProbeError) Error() string {
	if e == nil {
		return ""
	}
	if e.status != 0 {
		return fmt.Sprintf("volc asset probe failed (HTTP %d, code %s)", e.status, e.code)
	}
	return fmt.Sprintf("volc asset probe failed (code %s)", e.code)
}

func (e *volcAssetProbeError) listUnsupported() bool {
	if (e.status == http.StatusNotFound || e.status == http.StatusMethodNotAllowed) && (e.code == "" || e.code == "HTTPError") {
		return true
	}
	code := strings.ToLower(strings.ReplaceAll(e.code, "_", ""))
	return strings.Contains(code, "invalidaction") || strings.Contains(code, "actionnotfound") ||
		strings.Contains(code, "unsupportedaction") || strings.Contains(code, "unsupportedoperation")
}

func (e *volcAssetProbeError) resourceNotFound() bool {
	code := strings.ToLower(e.code)
	return strings.Contains(code, "notfound") && !strings.Contains(code, "action")
}

func parseVolcAssetProbeResponse(status int, body []byte) *volcAssetProbeError {
	var envelope struct {
		ResponseMetadata struct {
			Error *struct {
				Code string `json:"Code"`
			} `json:"Error"`
		} `json:"ResponseMetadata"`
	}
	_ = json.Unmarshal(body, &envelope)
	code := ""
	if envelope.ResponseMetadata.Error != nil {
		code = envelope.ResponseMetadata.Error.Code
	}
	if status >= http.StatusOK && status < http.StatusMultipleChoices && code == "" {
		return nil
	}
	if code == "" {
		code = "HTTPError"
	}
	return &volcAssetProbeError{status: status, code: code}
}

func testVolcAssetsChannel(ctx context.Context, channel *model.Channel) error {
	if channel == nil {
		return fmt.Errorf("volc asset channel is nil")
	}
	otherInfo := channel.GetOtherInfo()
	protocol, _ := otherInfo["protocol"].(string)
	profile, err := volcasset.ResolveProfile(protocol)
	if err != nil {
		return fmt.Errorf("invalid volc asset channel profile")
	}
	upstreamAction, err := volcasset.UpstreamAction(profile.Protocol, volcasset.ActionListAssetGroups)
	if err != nil {
		return fmt.Errorf("list asset groups probe is unavailable")
	}
	channelKey, _, apiErr := channel.GetNextEnabledKey()
	if apiErr != nil {
		return fmt.Errorf("no enabled volc asset channel key")
	}
	keyParts := strings.SplitN(strings.TrimSpace(channelKey), "|", 2)
	if len(keyParts) != 2 || strings.TrimSpace(keyParts[0]) == "" || keyParts[1] == "" {
		return fmt.Errorf("volc asset channel key must use AccessKey|SecretKey format")
	}
	bodyMap := map[string]any{"Filter": map[string]any{"GroupType": "AIGC"}, "PageSize": 1}
	if projectName, ok := otherInfo["project_name"].(string); ok && strings.TrimSpace(projectName) != "" {
		bodyMap["ProjectName"] = strings.TrimSpace(projectName)
	}
	body, err := json.Marshal(bodyMap)
	if err != nil {
		return fmt.Errorf("failed to encode volc asset probe")
	}
	status, responseBody, callErr := volcAssetUpstreamCall(ctx, channel, profile, otherInfo, channelKey, upstreamAction, body, "list-probe")
	if callErr != nil {
		return fmt.Errorf("volc asset probe request failed")
	}
	probeErr := parseVolcAssetProbeResponse(status, responseBody)
	if probeErr == nil {
		return nil
	}
	if !probeErr.listUnsupported() {
		return probeErr
	}
	fallbackErr := testVolcAssetGetFallback(ctx, channel, profile, strings.TrimSpace(keyParts[0]), keyParts[1], otherInfo)
	if fallbackErr == nil || fallbackErr.resourceNotFound() {
		return nil
	}
	return fallbackErr
}

// testVolcAssetGetFallback is a probe-only exception to the relay whitelist:
// a fake read-only ID can distinguish valid credentials from authorization
// failures without creating or modifying an asset.
func testVolcAssetGetFallback(ctx context.Context, channel *model.Channel, profile volcasset.Profile,
	accessKey, secretKey string, otherInfo map[string]any) *volcAssetProbeError {
	bodyMap := map[string]any{"Id": "newapi-volc-asset-probe-nonexistent"}
	if projectName, ok := otherInfo["project_name"].(string); ok && strings.TrimSpace(projectName) != "" {
		bodyMap["ProjectName"] = strings.TrimSpace(projectName)
	}
	body, err := json.Marshal(bodyMap)
	if err != nil {
		return &volcAssetProbeError{code: "RequestEncodingFailed"}
	}
	// Probe-only exception: the read-only fake-ID Get bypasses the relay
	// whitelist exactly like the base implementation did.
	upstreamAction := profile.ActionPrefix + volcasset.ActionGetAssetGroup
	status, responseBody, callErr := volcAssetUpstreamCall(ctx, channel, profile, otherInfo, accessKey+"|"+secretKey, upstreamAction, body, "get-probe")
	if callErr != nil {
		return &volcAssetProbeError{code: "RequestFailed"}
	}
	return parseVolcAssetProbeResponse(status, responseBody)
}

// errVolcAssetResponseTooLarge marks an upstream body over the hard size cap.
var errVolcAssetResponseTooLarge = errors.New("upstream response exceeded the size limit")

// volcAssetUpstreamCall signs and performs one upstream asset API call and
// returns the raw status and body.
func volcAssetUpstreamCall(ctx context.Context, channel *model.Channel, profile volcasset.Profile, otherInfo map[string]any,
	channelKey, upstreamAction string, body []byte, purpose string) (int, []byte, error) {
	keyParts := strings.SplitN(strings.TrimSpace(channelKey), "|", 2)
	if len(keyParts) != 2 || strings.TrimSpace(keyParts[0]) == "" || keyParts[1] == "" {
		return 0, nil, fmt.Errorf("channel key must use AccessKey|SecretKey format")
	}
	baseURL := channel.GetBaseURL()
	if strings.TrimSpace(baseURL) == "" {
		baseURL = profile.DefaultBaseURL
	}
	upstreamURL, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || upstreamURL.Scheme == "" || upstreamURL.Host == "" {
		return 0, nil, fmt.Errorf("invalid channel base URL")
	}
	if upstreamURL.Path == "" {
		upstreamURL.Path = "/"
	}
	query := upstreamURL.Query()
	query.Set("Action", upstreamAction)
	query.Set("Version", profile.Version)
	upstreamURL.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, upstreamURL.String(), bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	request.Host = upstreamURL.Host
	request.Header.Set("Content-Type", "application/json")
	region := volcAssetDefaultRegion
	if configuredRegion, ok := otherInfo["region"].(string); ok && strings.TrimSpace(configuredRegion) != "" {
		region = strings.TrimSpace(configuredRegion)
	}
	if err = volcasset.SignRequest(request, body, volcasset.SignConfig{
		AccessKey: strings.TrimSpace(keyParts[0]), SecretKey: keyParts[1], Region: region,
		Service: profile.Service, Version: profile.Version, Now: time.Now(),
	}); err != nil {
		return 0, nil, err
	}
	client, err := service.GetHttpClientWithProxySettings(channel.GetSetting().Proxy, channel.GetSetting())
	if err != nil {
		return 0, nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, volcAssetMaxResponseBytes+1))
	if err != nil {
		return response.StatusCode, nil, err
	}
	if len(responseBody) > volcAssetMaxResponseBytes {
		return response.StatusCode, nil, errVolcAssetResponseTooLarge
	}
	return response.StatusCode, responseBody, nil
}

func volcAssetOwnedGroupIDs(scope model.AssetResourceListScope) ([]string, error) {
	ids := make([]string, 0)
	cursor := uint(0)
	for {
		batch, nextID, done, err := model.ListOwnedAssetResourceIDsBatchWithTx(model.DB, scope, model.AssetResourceTypeGroup, cursor, 1000)
		if err != nil {
			return nil, err
		}
		ids = append(ids, batch...)
		if done {
			return ids, nil
		}
		if nextID <= cursor {
			return nil, fmt.Errorf("asset ownership pagination did not advance")
		}
		cursor = nextID
	}
}

// volcAssetFilterOwnedGroups chunks caller-supplied group IDs past the model's
// 1000-item anti-abuse limit while preserving the official behavior for
// oversized requests (101 or 1001 IDs are accepted upstream).
func volcAssetFilterOwnedGroups(scope model.AssetResourceListScope, requested []string) ([]string, error) {
	owned := make([]string, 0, len(requested))
	for start := 0; start < len(requested); start += 1000 {
		end := start + 1000
		if end > len(requested) {
			end = len(requested)
		}
		batch, err := model.FilterOwnedAssetResourceIDsWithTx(model.DB, scope, requested[start:end], nil)
		if err != nil {
			return nil, err
		}
		owned = append(owned, batch.GroupIDs...)
	}
	return owned, nil
}

// volcListPlan decides how a list action is narrowed and echoed.
type volcListPlan struct {
	assets        bool
	public        bool // GroupType=Public passthrough on an official upstream
	localEmpty    bool // answer locally with the official empty shape
	forwardIDs    []string
	allowedGroups map[string]bool
	pageMode      bool
	pageNumber    int64
	pageSize      int64
}

func buildVolcListPlan(assets bool, requested []string, requestedPresent bool, publicType bool, official bool,
	pageNumber, pageSize *int64, scope model.AssetResourceListScope) (*volcListPlan, error) {
	plan := &volcListPlan{assets: assets, public: publicType && official, allowedGroups: map[string]bool{}}
	if plan.pageMode = pageNumber != nil || pageSize != nil; plan.pageMode {
		plan.pageNumber, plan.pageSize = 1, 10
		if pageNumber != nil {
			plan.pageNumber = *pageNumber
		}
		if pageSize != nil {
			plan.pageSize = *pageSize
		}
	}
	if plan.public {
		// Forward the client's own filter untouched; only Public items are
		// echoed back (groups) or the upstream filter is trusted (assets).
		return plan, nil
	}
	if !requestedPresent || len(requested) == 0 {
		owned, err := volcAssetOwnedGroupIDs(scope)
		if err != nil {
			return nil, err
		}
		if len(owned) == 0 {
			plan.localEmpty = true
			return plan, nil
		}
		plan.forwardIDs = owned
		for _, id := range owned {
			plan.allowedGroups[id] = true
		}
		return plan, nil
	}
	normalized := normalizeVolcAssetIDList(requested)
	if len(normalized) == 0 {
		// Explicit but entirely blank entries match nothing upstream.
		plan.localEmpty = true
		return plan, nil
	}
	owned, err := volcAssetFilterOwnedGroups(scope, normalized)
	if err != nil {
		return nil, err
	}
	if len(owned) == 0 {
		plan.localEmpty = true
		return plan, nil
	}
	plan.forwardIDs = owned
	for _, id := range owned {
		plan.allowedGroups[id] = true
	}
	return plan, nil
}

func normalizeVolcAssetIDList(input []string) []string {
	ids := make([]string, 0, len(input))
	seen := make(map[string]struct{}, len(input))
	for _, id := range input {
		if strings.TrimSpace(id) == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids
}

var (
	volcAssetGroupItemWhitelist = map[string]bool{
		"Id": true, "Name": true, "Description": true, "GroupType": true,
		"ProjectName": true, "CreateTime": true, "UpdateTime": true,
	}
	volcAssetItemWhitelist = map[string]bool{
		"Id": true, "GroupId": true, "AssetType": true, "Status": true, "ProjectName": true,
		"Name": true, "URL": true, "CreateTime": true, "UpdateTime": true, "LastInferenceTime": true,
		"Error": true, "Moderation": true,
	}
	// Official member orders (probe25 + live probe 2026-11-18). Applied on the
	// non-official upstream path so map-sorted (alphabetical) JSON from the
	// shim is rewritten to the official order; the official passthrough
	// already matches these sequences.
	volcAssetGroupItemOrder = []string{
		"Id", "Name", "GroupType", "ProjectName", "CreateTime", "UpdateTime",
	}
	volcAssetAssetItemOrder = []string{
		"Id", "Name", "URL", "AssetType", "GroupId", "Status", "Moderation",
		"CreateTime", "UpdateTime", "LastInferenceTime", "ProjectName",
	}
	volcAssetListResultOrderAssets = []string{"Items", "TotalCount", "PageNumber", "PageSize"}
	volcAssetListResultOrderGroups = []string{"TotalCount", "Items", "PageNumber", "PageSize"}
)

// writeVolcAssetEmptyList answers a narrowed-empty list locally with the
// official per-action Result key order.
func writeVolcAssetEmptyList(c *gin.Context, plan *volcListPlan) {
	var result []volcasset.Field
	items := volcasset.Field{Key: "Items", Value: json.RawMessage("[]")}
	if plan.assets {
		if plan.pageMode {
			// Official ListAssets page-mode order (probe25): Items, TotalCount,
			// PageNumber, PageSize.
			result = []volcasset.Field{
				items,
				{Key: "TotalCount", Value: json.RawMessage("0")},
				{Key: "PageNumber", Value: mustJSONController(plan.pageNumber)},
				{Key: "PageSize", Value: mustJSONController(plan.pageSize)},
			}
		} else {
			result = []volcasset.Field{items}
		}
	} else {
		if plan.pageMode {
			result = []volcasset.Field{
				{Key: "TotalCount", Value: json.RawMessage("0")},
				items,
				{Key: "PageNumber", Value: mustJSONController(plan.pageNumber)},
				{Key: "PageSize", Value: mustJSONController(plan.pageSize)},
			}
		} else {
			result = []volcasset.Field{items}
		}
	}
	volcasset.WriteResult(c, http.StatusOK, volcasset.EncodeObject(result))
}

func mustJSONController(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage("null")
	}
	return encoded
}

// volcAssetListTransform filters upstream list items down to the ownership
// plan and, on third-party upstreams, whitelists the item keys.
// volcAssetListResultKeys is the official List Result member set. Other
// members are dropped so a backend cannot smuggle identifiers through them.
var volcAssetListResultKeys = map[string]bool{
	"Items": true, "PageNumber": true, "PageSize": true, "TotalCount": true, "NextToken": true,
}

func volcAssetListTransform(plan *volcListPlan, official bool) func(json.RawMessage) (json.RawMessage, error) {
	return func(result json.RawMessage) (json.RawMessage, error) {
		fields, err := volcasset.ParseObject(result)
		if err != nil {
			return nil, fmt.Errorf("invalid upstream list result")
		}
		out := make([]volcasset.Field, 0, len(fields))
		sawItems := false
		sawNextToken := false
		for _, field := range fields {
			if !volcAssetListResultKeys[field.Key] {
				continue
			}
			if field.Key != "Items" {
				if !volcAssetValidListScalar(field) {
					return nil, fmt.Errorf("invalid upstream list pagination")
				}
				if field.Key == "NextToken" {
					sawNextToken = true
				}
				out = append(out, field)
				continue
			}
			sawItems = true
			elements, err := parseJSONArray(field.Value)
			if err != nil {
				return nil, fmt.Errorf("invalid upstream list items")
			}
			kept := make([]json.RawMessage, 0, len(elements))
			for _, element := range elements {
				itemFields, err := volcasset.ParseObject(element)
				if err != nil {
					return nil, fmt.Errorf("invalid upstream list item")
				}
				if volcasset.StringField(itemFields, "Id") == "" {
					return nil, fmt.Errorf("invalid upstream list item ID")
				}
				if !volcAssetItemAllowed(plan, itemFields) {
					continue
				}
				if !official {
					whitelist := volcAssetItemWhitelist
					order := volcAssetAssetItemOrder
					if !plan.assets {
						whitelist = volcAssetGroupItemWhitelist
						order = volcAssetGroupItemOrder
					}
					itemFields = volcasset.OrderFields(
						volcasset.FilterFields(itemFields, whitelist), order)
				}
				kept = append(kept, volcasset.EncodeObject(itemFields))
			}
			out = append(out, volcasset.Field{Key: "Items", Value: volcasset.EncodeArray(kept)})
		}
		if !sawItems {
			return nil, fmt.Errorf("invalid upstream list items")
		}
		if !official {
			order := []string{"Items", "NextToken"}
			if !sawNextToken && plan.pageMode {
				if plan.assets {
					order = volcAssetListResultOrderAssets
				} else {
					order = volcAssetListResultOrderGroups
				}
			}
			out = volcasset.OrderFields(out, order)
		}
		return volcasset.EncodeObject(out), nil
	}
}

// volcAssetObjectTransform reorders a single-object Result (Get/Create) to
// the official member order. Keys outside the canonical order are kept after
// it, so the member set is never changed by this transform.
func volcAssetObjectTransform(order []string) func(json.RawMessage) (json.RawMessage, error) {
	return func(result json.RawMessage) (json.RawMessage, error) {
		fields, err := volcasset.ParseObject(result)
		if err != nil {
			return nil, fmt.Errorf("invalid upstream object result")
		}
		return volcasset.EncodeObject(volcasset.OrderFields(fields, order)), nil
	}
}

// volcAssetValidListScalar checks pagination members: NextToken is a string,
// the counters are non-negative numbers.
func volcAssetValidListScalar(field volcasset.Field) bool {
	if field.Key == "NextToken" {
		var token string
		return json.Unmarshal(field.Value, &token) == nil
	}
	var number float64
	return json.Unmarshal(field.Value, &number) == nil && number >= 0
}

func parseJSONArray(raw json.RawMessage) ([]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := token.(json.Delim); !ok || delim != '[' {
		return nil, fmt.Errorf("not an array")
	}
	elements := make([]json.RawMessage, 0)
	for decoder.More() {
		var element json.RawMessage
		if err := decoder.Decode(&element); err != nil {
			return nil, err
		}
		elements = append(elements, element)
	}
	return elements, nil
}

func volcAssetItemAllowed(plan *volcListPlan, item []volcasset.Field) bool {
	if plan.public && !plan.assets {
		return volcasset.StringField(item, "GroupType") == "Public"
	}
	if plan.public {
		return true
	}
	if plan.assets {
		return plan.allowedGroups[volcasset.StringField(item, "GroupId")]
	}
	return plan.allowedGroups[volcasset.StringField(item, "Id")]
}

// RelayVolcAsset relays one logical asset action through the selected channel.
// The official signed root route and the Bearer /v1/assets route share this
// handler after their respective authentication and distribution middleware.
func RelayVolcAsset(c *gin.Context) {
	action := c.GetString(middleware.VolcAssetActionContextKey)
	if action == "" {
		action = c.Param("action")
	}
	logicalAction, err := volcasset.ParseAction(volcasset.ProtocolArk, action)
	if err != nil {
		volcasset.WriteContractError(c, &volcasset.ContractError{Status: http.StatusBadRequest, Code: "InvalidAction", Message: "The specified action is invalid."})
		return
	}

	channelID := common.GetContextKeyInt(c, constant.ContextKeyChannelId)
	if channelID == 0 {
		writeVolcAssetError(c, http.StatusInternalServerError, "ChannelNotSelected", "channel not selected")
		return
	}
	channel, err := model.CacheGetChannel(channelID)
	if err != nil || channel.Type != constant.ChannelTypeVolcAssets {
		writeVolcAssetError(c, http.StatusBadGateway, "ChannelUnavailable", "Volcengine asset channel is unavailable")
		return
	}
	otherInfo := channel.GetOtherInfo()
	protocol, _ := otherInfo["protocol"].(string)
	profile, err := volcasset.ResolveProfile(protocol)
	if err != nil {
		writeVolcAssetError(c, http.StatusBadGateway, "InvalidChannelProfile", "Volcengine asset channel profile is invalid")
		return
	}
	upstreamAction, err := volcasset.UpstreamAction(profile.Protocol, logicalAction)
	if err != nil {
		volcasset.WriteContractError(c, volcasset.ContractAccessDenied(profile.Service, volcasset.GetInbound(c).Action, volcAssetChannelAccount(otherInfo), volcAssetChannelProject(otherInfo)))
		return
	}
	settings := channel.GetSetting()

	var body []byte
	if originalBody, ok := middleware.GetVolcAssetOriginalBody(c); ok {
		body = originalBody
	} else {
		storage, storageErr := common.GetBodyStorage(c)
		if storageErr != nil {
			writeVolcAssetError(c, http.StatusBadRequest, "InvalidRequest", "request body is unavailable")
			return
		}
		body, err = storage.Bytes()
		if err != nil {
			writeVolcAssetError(c, http.StatusBadRequest, "InvalidRequest", "request body is unavailable")
			return
		}
	}

	projectName := volcAssetChannelProject(otherInfo)
	backendID := volcAssetChannelBackend(otherInfo)

	if (strings.HasPrefix(logicalAction, "Update") && !settings.AllowAssetUpdate) ||
		(strings.HasPrefix(logicalAction, "Delete") && !settings.AllowAssetDelete) {
		volcasset.WriteContractError(c, volcasset.ContractAccessDenied(profile.Service, volcasset.GetInbound(c).Action, volcAssetChannelAccount(otherInfo), projectName))
		return
	}

	request, contractErr := volcasset.ValidateAssetContract(logicalAction, body, volcasset.ContractOptions{
		Project: projectName, Account: volcAssetChannelAccount(otherInfo), Service: profile.Service,
	})
	if contractErr != nil {
		volcasset.WriteContractError(c, contractErr)
		return
	}

	userID := common.GetContextKeyInt(c, constant.ContextKeyUserId)
	scope := model.AssetResourceListScope{UserID: userID, ChannelID: channel.Id, BackendID: backendID, ProjectName: projectName}
	official := volcasset.IsOfficialAssetUpstream(channel.GetBaseURL())

	var listPlan *volcListPlan
	switch logicalAction {
	case volcasset.ActionListAssetGroups, volcasset.ActionListAssets:
		assets := logicalAction == volcasset.ActionListAssets
		var requested []string
		requestedPresent := false
		publicType := false
		if request.GroupsList != nil && request.GroupsList.Filter != nil {
			requested = request.GroupsList.Filter.GroupIds
			requestedPresent = requested != nil
			publicType = strings.TrimSpace(derefString(request.GroupsList.Filter.GroupType)) == "Public"
		}
		if request.AssetsList != nil && request.AssetsList.Filter != nil {
			requested = request.AssetsList.Filter.GroupIds
			requestedPresent = requested != nil
			publicType = strings.TrimSpace(derefString(request.AssetsList.Filter.GroupType)) == "Public"
		}
		var pageNumber, pageSize *int64
		if request.GroupsList != nil {
			pageNumber, pageSize = request.GroupsList.PageNumber, request.GroupsList.PageSize
		}
		if request.AssetsList != nil {
			pageNumber, pageSize = request.AssetsList.PageNumber, request.AssetsList.PageSize
		}
		if !official {
			publicType = false
		}
		listPlan, err = buildVolcListPlan(assets, requested, requestedPresent, publicType, official, pageNumber, pageSize, scope)
		if err != nil {
			writeVolcAssetError(c, http.StatusBadRequest, "InvalidRequest", "asset list cannot be safely scoped to owned resources")
			return
		}
		if !listPlan.public && !listPlan.localEmpty {
			if request.GroupsList != nil && request.GroupsList.Filter != nil {
				request.GroupsList.Filter.GroupIds = listPlan.forwardIDs
			}
			if request.AssetsList != nil && request.AssetsList.Filter != nil {
				request.AssetsList.Filter.GroupIds = listPlan.forwardIDs
			}
		}
	case volcasset.ActionGetAssetGroup, volcasset.ActionUpdateAssetGroup, volcasset.ActionDeleteAssetGroup:
		if !volcAssetAuthorizeOwned(c, scope, model.AssetResourceTypeGroup, request.GroupID) {
			if logicalAction == volcasset.ActionGetAssetGroup && official {
				volcAssetPublicGroupRead(c, channel, profile, otherInfo, request)
				return
			}
			volcasset.WriteContractError(c, volcasset.ContractGroupNotFound(request.GroupID))
			return
		}
	case volcasset.ActionGetAsset, volcasset.ActionUpdateAsset, volcasset.ActionDeleteAsset:
		if !volcAssetAuthorizeOwned(c, scope, model.AssetResourceTypeAsset, request.AssetID) {
			if logicalAction == volcasset.ActionGetAsset && official {
				volcAssetPublicAssetRead(c, channel, profile, otherInfo, request)
				return
			}
			volcasset.WriteContractError(c, volcasset.ContractAssetNotFound(request.AssetID))
			return
		}
	case volcasset.ActionGetVisualValidateResult:
		if !volcAssetAuthorizeOwned(c, scope, model.AssetResourceTypeVisualSession, request.VisualToken) {
			volcasset.WriteContractError(c, volcasset.ContractVisualTokenNotFound(request.VisualToken))
			return
		}
	}

	channelPinned := false
	if logicalAction == volcasset.ActionCreateAsset {
		fixedChannelID, resolveErr := model.ResolveAssetCreateChannelWithTx(model.DB, model.AssetCreateScope{
			UserID: userID, BackendID: backendID, ProjectName: projectName, GroupID: strings.TrimSpace(derefString(request.CreateAsset.GroupId)),
		})
		if resolveErr != nil {
			volcasset.WriteContractError(c, volcasset.ContractGroupNotFound(derefString(request.CreateAsset.GroupId)))
			return
		}
		usingGroup := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
		if usingGroup == "auto" {
			usingGroup = common.GetContextKeyString(c, constant.ContextKeyAutoGroup)
		}
		if !model.IsChannelEnabledForGroupModel(usingGroup, middleware.VolcAssetRoutingModel, fixedChannelID) {
			volcasset.WriteContractError(c, volcasset.ContractGroupNotFound(derefString(request.CreateAsset.GroupId)))
			return
		}
		if fixedChannelID != channel.Id {
			fixedChannel, channelErr := model.CacheGetChannel(fixedChannelID)
			if channelErr != nil || fixedChannel.Type != constant.ChannelTypeVolcAssets || fixedChannel.Status != common.ChannelStatusEnabled {
				volcasset.WriteContractError(c, volcasset.ContractGroupNotFound(derefString(request.CreateAsset.GroupId)))
				return
			}
			fixedOtherInfo := fixedChannel.GetOtherInfo()
			fixedBackendID, _ := fixedOtherInfo["backend_id"].(string)
			fixedProjectName, _ := fixedOtherInfo["project_name"].(string)
			fixedProtocol, _ := fixedOtherInfo["protocol"].(string)
			fixedProfile, profileErr := volcasset.ResolveProfile(fixedProtocol)
			if profileErr != nil || fixedProfile.Protocol != profile.Protocol ||
				strings.TrimSpace(fixedBackendID) != backendID || strings.TrimSpace(fixedProjectName) != projectName {
				volcasset.WriteContractError(c, volcasset.ContractGroupNotFound(derefString(request.CreateAsset.GroupId)))
				return
			}
			channel = fixedChannel
			otherInfo = fixedOtherInfo
			profile = fixedProfile
			settings = channel.GetSetting()
			channelPinned = true
		}
	}

	channelKey := ""
	keyIndex := 0
	if !channelPinned {
		channelKey = common.GetContextKeyString(c, constant.ContextKeyChannelKey)
		keyIndex = common.GetContextKeyInt(c, constant.ContextKeyChannelMultiKeyIndex)
	}
	if channelKey == "" {
		key, index, apiErr := channel.GetNextEnabledKey()
		if apiErr != nil {
			writeVolcAssetError(c, http.StatusBadGateway, "ChannelUnavailable", "no enabled channel key is available")
			return
		}
		channelKey = key
		keyIndex = index
	}
	common.SetContextKey(c, constant.ContextKeyChannelId, channel.Id)
	common.SetContextKey(c, constant.ContextKeyChannelName, channel.Name)
	common.SetContextKey(c, constant.ContextKeyChannelType, channel.Type)
	common.SetContextKey(c, constant.ContextKeyChannelCreateTime, channel.CreatedTime)
	common.SetContextKey(c, constant.ContextKeyChannelSetting, channel.GetSetting())
	common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, channel.GetOtherSettings())
	common.SetContextKey(c, constant.ContextKeyChannelKey, channelKey)
	common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, channel.GetBaseURL())
	common.SetContextKey(c, constant.ContextKeyChannelIsMultiKey, channel.ChannelInfo.IsMultiKey)
	common.SetContextKey(c, constant.ContextKeyChannelMultiKeyIndex, keyIndex)

	if logicalAction == volcasset.ActionCreateAsset {
		request.CreateAsset.Name = ptrString(buildVolcAssetName(c, derefString(request.CreateAsset.Name)))
	}
	forwardBody := request.ForwardBody()

	billingInfo, billingStarted := beginVolcAssetBilling(c)
	if !billingStarted {
		return
	}
	defer finishVolcAssetBilling(c, billingInfo)

	if listPlan != nil && listPlan.localEmpty {
		writeVolcAssetEmptyList(c, listPlan)
		return
	}

	status, responseBody, callErr := volcAssetUpstreamCall(c.Request.Context(), channel, profile, otherInfo, channelKey, upstreamAction, forwardBody, "relay")
	if callErr != nil {
		if errors.Is(callErr, errVolcAssetResponseTooLarge) {
			writeVolcAssetError(c, http.StatusBadGateway, "UpstreamResponseTooLarge", "upstream response exceeded the 8 MiB limit")
		} else {
			writeVolcAssetError(c, http.StatusBadGateway, "UpstreamRequestFailed", "upstream request failed")
		}
		return
	}

	listAction := logicalAction == volcasset.ActionListAssetGroups || logicalAction == volcasset.ActionListAssets
	redact := listAction && !official
	var transform func(json.RawMessage) (json.RawMessage, error)
	if listAction {
		transform = volcAssetListTransform(listPlan, official)
	} else if !official {
		switch logicalAction {
		case volcasset.ActionGetAssetGroup, volcasset.ActionCreateAssetGroup:
			transform = volcAssetObjectTransform(volcAssetGroupItemOrder)
		case volcasset.ActionGetAsset, volcasset.ActionCreateAsset:
			transform = volcAssetObjectTransform(volcAssetAssetItemOrder)
		}
	}
	rewritten, rewriteErr := volcasset.RewriteUpstreamEnvelope(c, responseBody, redact, true, transform)
	if rewriteErr != nil {
		writeVolcAssetError(c, http.StatusBadGateway, "UpstreamResponseFailed", "failed to validate upstream response")
		return
	}
	if status == http.StatusOK {
		if !volcAssetRecordCreatedResources(c, billingInfo, channel, request, rewritten) {
			return
		}
	}
	volcasset.WriteRawEnvelope(c, status, rewritten)
}

func volcAssetRecordCreatedResources(c *gin.Context, info *relaycommon.RelayInfo, channel *model.Channel, request *volcasset.ContractRequest, envelopeBody []byte) bool {
	otherInfo := channel.GetOtherInfo()
	backendID := volcAssetChannelBackend(otherInfo)
	projectName := volcAssetChannelProject(otherInfo)
	register := func(resourceType, resourceID, groupID string) error {
		return model.DB.Transaction(func(tx *gorm.DB) error {
			return model.RecordAssetResourceWithTx(tx, &model.AssetResource{
				UserID: info.UserId, CreatorTokenID: info.TokenId, ChannelID: channel.Id,
				BackendID: backendID, ProjectName: projectName,
				ResourceType: resourceType, ResourceID: strings.TrimSpace(resourceID), GroupID: strings.TrimSpace(groupID),
			})
		})
	}
	var resultMarker struct {
		Result struct {
			ID         string `json:"Id"`
			BytedToken string `json:"BytedToken"`
			GroupID    string `json:"GroupId"`
		} `json:"Result"`
	}
	_ = json.Unmarshal(envelopeBody, &resultMarker)
	failClosed := func(createAsset bool, resourceID, cause string, status int, code, message string) bool {
		if createAsset {
			auditVolcAssetCreateOrphan(c, info, status, resourceID, cause)
		} else {
			auditVolcAssetCreateGroupOrphan(c, info, status, resourceID, cause)
		}
		writeVolcAssetError(c, status, code, message)
		return false
	}
	switch {
	case request.CreateGroup != nil:
		resourceID := strings.TrimSpace(resultMarker.Result.ID)
		if resourceID == "" {
			return failClosed(false, "", "upstream success response has no group ID", http.StatusBadGateway,
				"UpstreamResponseFailed", "upstream create response did not include a resource ID")
		}
		if registerErr := register(model.AssetResourceTypeGroup, resourceID, ""); registerErr != nil {
			return failClosed(false, resourceID, registerErr.Error(), http.StatusInternalServerError,
				"AssetOwnershipRegistrationFailed", "failed to register upstream resource ownership")
		}
	case request.CreateAsset != nil:
		resourceID := strings.TrimSpace(resultMarker.Result.ID)
		if resourceID == "" {
			return failClosed(true, "", "upstream success response has no asset ID", http.StatusBadGateway,
				"UpstreamResponseFailed", "upstream create response did not include a resource ID")
		}
		// The parent group can vanish while the upstream call is in flight;
		// RecordAssetResourceWithTx re-verifies it inside the transaction, so a
		// vanished parent fails closed here instead of creating an orphan.
		if registerErr := register(model.AssetResourceTypeAsset, resourceID, derefString(request.CreateAsset.GroupId)); registerErr != nil {
			return failClosed(true, resourceID, registerErr.Error(), http.StatusInternalServerError,
				"AssetOwnershipRegistrationFailed", "failed to register upstream resource ownership")
		}
	case request.VisualSession != nil:
		// The caller becomes the only party allowed to poll this token.
		_ = register(model.AssetResourceTypeVisualSession, strings.TrimSpace(resultMarker.Result.BytedToken), "")
	case request.VisualResult != nil && strings.TrimSpace(resultMarker.Result.GroupID) != "":
		// A completed validation hands the caller the LivenessFace group.
		_ = register(model.AssetResourceTypeGroup, strings.TrimSpace(resultMarker.Result.GroupID), "")
	}
	return true
}

// volcAssetPublicGroupRead serves GetAssetGroup for public groups on official
// upstreams: the upstream answer is returned only when it is Public.
func volcAssetPublicGroupRead(c *gin.Context, channel *model.Channel, profile volcasset.Profile, otherInfo map[string]any, request *volcasset.ContractRequest) {
	channelKey, _, apiErr := channel.GetNextEnabledKey()
	if apiErr != nil {
		volcasset.WriteContractError(c, volcasset.ContractGroupNotFound(request.GroupID))
		return
	}
	upstreamAction, err := volcasset.UpstreamAction(profile.Protocol, volcasset.ActionGetAssetGroup)
	if err != nil {
		volcasset.WriteContractError(c, volcasset.ContractGroupNotFound(request.GroupID))
		return
	}
	status, responseBody, callErr := volcAssetUpstreamCall(c.Request.Context(), channel, profile, otherInfo, channelKey, upstreamAction, request.ForwardBody(), "public-group-read")
	if callErr != nil || status != http.StatusOK {
		volcasset.WriteContractError(c, volcasset.ContractGroupNotFound(request.GroupID))
		return
	}
	var envelope struct {
		Result struct {
			GroupType string `json:"GroupType"`
		} `json:"Result"`
	}
	if json.Unmarshal(responseBody, &envelope) != nil || envelope.Result.GroupType != "Public" {
		volcasset.WriteContractError(c, volcasset.ContractGroupNotFound(request.GroupID))
		return
	}
	rewritten, err := volcasset.RewriteUpstreamEnvelope(c, responseBody, false, true, nil)
	if err != nil {
		volcasset.WriteContractError(c, volcasset.ContractGroupNotFound(request.GroupID))
		return
	}
	volcasset.WriteRawEnvelope(c, status, rewritten)
}

// volcAssetPublicAssetRead serves GetAsset for assets in public groups on
// official upstreams: the asset's group must resolve to a Public group.
func volcAssetPublicAssetRead(c *gin.Context, channel *model.Channel, profile volcasset.Profile, otherInfo map[string]any, request *volcasset.ContractRequest) {
	channelKey, _, apiErr := channel.GetNextEnabledKey()
	if apiErr != nil {
		volcasset.WriteContractError(c, volcasset.ContractAssetNotFound(request.AssetID))
		return
	}
	assetAction, err := volcasset.UpstreamAction(profile.Protocol, volcasset.ActionGetAsset)
	if err != nil {
		volcasset.WriteContractError(c, volcasset.ContractAssetNotFound(request.AssetID))
		return
	}
	status, responseBody, callErr := volcAssetUpstreamCall(c.Request.Context(), channel, profile, otherInfo, channelKey, assetAction, request.ForwardBody(), "public-asset-read")
	if callErr != nil || status != http.StatusOK {
		volcasset.WriteContractError(c, volcasset.ContractAssetNotFound(request.AssetID))
		return
	}
	var envelope struct {
		Result struct {
			GroupID string `json:"GroupId"`
		} `json:"Result"`
	}
	if json.Unmarshal(responseBody, &envelope) != nil || strings.TrimSpace(envelope.Result.GroupID) == "" {
		volcasset.WriteContractError(c, volcasset.ContractAssetNotFound(request.AssetID))
		return
	}
	groupRequest := &volcasset.ContractRequest{Action: volcasset.ActionGetAssetGroup, Project: request.Project, GroupID: envelope.Result.GroupID}
	groupAction, err := volcasset.UpstreamAction(profile.Protocol, volcasset.ActionGetAssetGroup)
	if err != nil {
		volcasset.WriteContractError(c, volcasset.ContractAssetNotFound(request.AssetID))
		return
	}
	groupStatus, groupBody, groupErr := volcAssetUpstreamCall(c.Request.Context(), channel, profile, otherInfo, channelKey, groupAction, groupRequest.ForwardBody(), "public-asset-group-read")
	if groupErr != nil || groupStatus != http.StatusOK {
		volcasset.WriteContractError(c, volcasset.ContractAssetNotFound(request.AssetID))
		return
	}
	var groupEnvelope struct {
		Result struct {
			GroupType string `json:"GroupType"`
		} `json:"Result"`
	}
	if json.Unmarshal(groupBody, &groupEnvelope) != nil || groupEnvelope.Result.GroupType != "Public" {
		volcasset.WriteContractError(c, volcasset.ContractAssetNotFound(request.AssetID))
		return
	}
	rewritten, err := volcasset.RewriteUpstreamEnvelope(c, responseBody, false, true, nil)
	if err != nil {
		volcasset.WriteContractError(c, volcasset.ContractAssetNotFound(request.AssetID))
		return
	}
	volcasset.WriteRawEnvelope(c, status, rewritten)
}

func volcAssetAuthorizeOwned(c *gin.Context, scope model.AssetResourceListScope, resourceType, resourceID string) bool {
	if strings.TrimSpace(resourceID) == "" {
		return false
	}
	_, err := model.AuthorizeAssetResourceWithTx(model.DB, model.AssetResourceAccess{
		UserID: scope.UserID, ChannelID: scope.ChannelID, BackendID: scope.BackendID, ProjectName: scope.ProjectName,
		ResourceType: resourceType, ResourceID: strings.TrimSpace(resourceID),
	})
	return err == nil
}

func volcAssetChannelProject(otherInfo map[string]any) string {
	projectName, _ := otherInfo["project_name"].(string)
	return strings.TrimSpace(projectName)
}

// volcAssetChannelAccount is the account rendered in AccessDenied resources
// (trn:iam::<account>:project/...). The official gateway prints the numeric
// upstream account id; channels set it as other_info.account_id. Without it
// the backend id is used.
func volcAssetChannelAccount(otherInfo map[string]any) string {
	if accountID, ok := otherInfo["account_id"].(string); ok && strings.TrimSpace(accountID) != "" {
		return strings.TrimSpace(accountID)
	}
	return volcAssetChannelBackend(otherInfo)
}

func volcAssetChannelBackend(otherInfo map[string]any) string {
	backendID, _ := otherInfo["backend_id"].(string)
	return strings.TrimSpace(backendID)
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func ptrString(value string) *string {
	return &value
}
