package controller

import (
	"bytes"
	"context"
	"encoding/json"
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
	bodyMap := map[string]any{"PageSize": 1}
	if projectName, ok := otherInfo["project_name"].(string); ok && strings.TrimSpace(projectName) != "" {
		bodyMap["ProjectName"] = strings.TrimSpace(projectName)
	}
	body, err := json.Marshal(bodyMap)
	if err != nil {
		return fmt.Errorf("failed to encode volc asset probe")
	}
	baseURL := channel.GetBaseURL()
	if strings.TrimSpace(baseURL) == "" {
		baseURL = profile.DefaultBaseURL
	}
	upstreamURL, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || upstreamURL.Scheme == "" || upstreamURL.Host == "" {
		return fmt.Errorf("invalid volc asset channel base URL")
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
		return fmt.Errorf("failed to build volc asset probe")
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
		return fmt.Errorf("failed to sign volc asset probe")
	}
	client, err := service.GetHttpClientWithProxySettings(channel.GetSetting().Proxy, channel.GetSetting())
	if err != nil {
		return fmt.Errorf("failed to configure volc asset probe client")
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("volc asset probe request failed")
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("failed to read volc asset probe response")
	}
	probeErr := parseVolcAssetProbeResponse(response.StatusCode, responseBody)
	if probeErr == nil {
		return nil
	}
	if !probeErr.listUnsupported() {
		return probeErr
	}
	fallbackErr := testVolcAssetGetFallback(ctx, channel, profile, strings.TrimSpace(keyParts[0]), keyParts[1], region, otherInfo)
	if fallbackErr == nil || fallbackErr.resourceNotFound() {
		return nil
	}
	return fallbackErr
}

// testVolcAssetGetFallback is a probe-only exception to the relay whitelist:
// a fake read-only ID can distinguish valid credentials from authorization
// failures without creating or modifying an asset.
func testVolcAssetGetFallback(ctx context.Context, channel *model.Channel, profile volcasset.Profile,
	accessKey, secretKey, region string, otherInfo map[string]any) *volcAssetProbeError {
	bodyMap := map[string]any{"Id": "newapi-volc-asset-probe-nonexistent"}
	if projectName, ok := otherInfo["project_name"].(string); ok && strings.TrimSpace(projectName) != "" {
		bodyMap["ProjectName"] = strings.TrimSpace(projectName)
	}
	body, err := json.Marshal(bodyMap)
	if err != nil {
		return &volcAssetProbeError{code: "RequestEncodingFailed"}
	}
	baseURL := channel.GetBaseURL()
	if strings.TrimSpace(baseURL) == "" {
		baseURL = profile.DefaultBaseURL
	}
	upstreamURL, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || upstreamURL.Scheme == "" || upstreamURL.Host == "" {
		return &volcAssetProbeError{code: "InvalidEndpoint"}
	}
	if upstreamURL.Path == "" {
		upstreamURL.Path = "/"
	}
	query := upstreamURL.Query()
	query.Set("Action", profile.ActionPrefix+volcasset.ActionGetAssetGroup)
	query.Set("Version", profile.Version)
	upstreamURL.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, upstreamURL.String(), bytes.NewReader(body))
	if err != nil {
		return &volcAssetProbeError{code: "RequestBuildFailed"}
	}
	request.Host = upstreamURL.Host
	request.Header.Set("Content-Type", "application/json")
	if err = volcasset.SignRequest(request, body, volcasset.SignConfig{
		AccessKey: accessKey, SecretKey: secretKey, Region: region,
		Service: profile.Service, Version: profile.Version, Now: time.Now(),
	}); err != nil {
		return &volcAssetProbeError{code: "SigningFailed"}
	}
	client, err := service.GetHttpClientWithProxySettings(channel.GetSetting().Proxy, channel.GetSetting())
	if err != nil {
		return &volcAssetProbeError{code: "ClientConfigFailed"}
	}
	response, err := client.Do(request)
	if err != nil {
		return &volcAssetProbeError{code: "RequestFailed"}
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return &volcAssetProbeError{status: response.StatusCode, code: "ResponseReadFailed"}
	}
	return parseVolcAssetProbeResponse(response.StatusCode, responseBody)
}

func volcAssetRequestedIDs(body map[string]any, key string) ([]string, bool, error) {
	value, exists := body[key]
	if !exists {
		return nil, false, nil
	}
	raw, ok := value.([]any)
	if !ok {
		return nil, true, fmt.Errorf("%s must be an array of strings", key)
	}
	ids := make([]string, 0, len(raw))
	for _, entry := range raw {
		id, ok := entry.(string)
		if !ok {
			return nil, true, fmt.Errorf("%s must be an array of strings", key)
		}
		ids = append(ids, id)
	}
	return ids, true, nil
}

func volcAssetOwnedCandidateIDs(scope model.AssetResourceListScope, resourceType string) ([]string, error) {
	ids := make([]string, 0)
	cursor := uint(0)
	for {
		batch, nextID, done, err := model.ListOwnedAssetResourceIDsBatchWithTx(model.DB, scope, resourceType, cursor, 1000)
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

// prepareVolcAssetListFilter applies ownership before any upstream call. The
// returned set is also used to reject unexpected IDs in an upstream response.
func prepareVolcAssetListFilter(logicalAction string, body map[string]any, scope model.AssetResourceListScope) (map[string]struct{}, error) {
	allowed := make(map[string]struct{})
	if scope.BackendID == "" || scope.ProjectName == "" {
		return allowed, fmt.Errorf("asset list ownership scope is incomplete")
	}
	var resourceType, filterKey string
	switch logicalAction {
	case volcasset.ActionListAssetGroups:
		resourceType = model.AssetResourceTypeGroup
		filterKey = "GroupIds"
	case volcasset.ActionListAssets:
		resourceType = model.AssetResourceTypeAsset
		filterKey = "AssetIds"
		if rawGroupID, exists := body["GroupId"]; exists {
			groupID, ok := rawGroupID.(string)
			if !ok {
				return allowed, fmt.Errorf("GroupId must be a string")
			}
			scope.GroupID = strings.TrimSpace(groupID)
		}
	default:
		return allowed, fmt.Errorf("unsupported asset list action")
	}
	candidates, requested, err := volcAssetRequestedIDs(body, filterKey)
	if err != nil {
		return allowed, err
	}
	if !requested {
		candidates, err = volcAssetOwnedCandidateIDs(scope, resourceType)
		if err != nil {
			return allowed, err
		}
	}
	ids := candidates
	if requested {
		var owned model.AssetResourceIDSet
		if resourceType == model.AssetResourceTypeGroup {
			owned, err = model.FilterOwnedAssetResourceIDsWithTx(model.DB, scope, candidates, nil)
		} else {
			owned, err = model.FilterOwnedAssetResourceIDsWithTx(model.DB, scope, nil, candidates)
		}
		if err != nil {
			return allowed, err
		}
		ids = owned.GroupIDs
		if resourceType == model.AssetResourceTypeAsset {
			ids = owned.AssetIDs
		}
	}
	for _, id := range ids {
		allowed[id] = struct{}{}
	}
	body[filterKey] = ids
	return allowed, nil
}

func writeEmptyVolcAssetList(c *gin.Context, body map[string]any) {
	pageNumber := any(1)
	if value, exists := body["PageNumber"]; exists {
		pageNumber = value
	}
	pageSize := any(10)
	if value, exists := body["PageSize"]; exists {
		pageSize = value
	}
	c.AbortWithStatusJSON(http.StatusOK, gin.H{
		"ResponseMetadata": gin.H{"RequestId": c.GetString(common.RequestIdKey)},
		"Result":           gin.H{"Items": []any{}, "PageNumber": pageNumber, "PageSize": pageSize, "TotalCount": 0},
	})
}

func filterVolcAssetListResponse(responseBody []byte, allowed map[string]struct{}) ([]byte, error) {
	var envelope map[string]any
	if err := json.Unmarshal(responseBody, &envelope); err != nil || envelope == nil {
		return nil, fmt.Errorf("invalid upstream list response")
	}

	sanitized := make(map[string]any)
	hasUpstreamError := false
	if rawMetadata, exists := envelope["ResponseMetadata"]; exists {
		metadata, ok := rawMetadata.(map[string]any)
		if !ok || metadata == nil {
			return nil, fmt.Errorf("invalid upstream response metadata")
		}
		safeMetadata := make(map[string]any)
		if rawRequestID, exists := metadata["RequestId"]; exists {
			requestID, ok := rawRequestID.(string)
			if !ok {
				return nil, fmt.Errorf("invalid upstream request ID")
			}
			safeMetadata["RequestId"] = requestID
		}
		if rawError, exists := metadata["Error"]; exists {
			upstreamError, ok := rawError.(map[string]any)
			if !ok || upstreamError == nil {
				return nil, fmt.Errorf("invalid upstream response error")
			}
			code, ok := upstreamError["Code"].(string)
			if !ok {
				return nil, fmt.Errorf("invalid upstream response error code")
			}
			hasUpstreamError = true
			safeMetadata["Error"] = map[string]any{
				"Code": code, "Message": "upstream asset list request failed",
			}
		}
		sanitized["ResponseMetadata"] = safeMetadata
	}

	rawResult, hasResult := envelope["Result"]
	if !hasResult || rawResult == nil {
		if !hasUpstreamError {
			return nil, fmt.Errorf("upstream list response has no result or error")
		}
		return json.Marshal(sanitized)
	}
	result, ok := rawResult.(map[string]any)
	if !ok || result == nil {
		return nil, fmt.Errorf("invalid upstream list result")
	}
	rawItems, exists := result["Items"]
	if !exists || rawItems == nil {
		return nil, fmt.Errorf("invalid upstream list items")
	}
	items, ok := rawItems.([]any)
	if !ok {
		return nil, fmt.Errorf("invalid upstream list items")
	}
	filtered := make([]any, 0, len(items))
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok || item == nil {
			return nil, fmt.Errorf("invalid upstream list item")
		}
		id, ok := item["Id"].(string)
		if !ok || id == "" {
			return nil, fmt.Errorf("invalid upstream list item ID")
		}
		if _, owned := allowed[id]; owned {
			filtered = append(filtered, item)
		}
	}
	safeResult := map[string]any{"Items": filtered}
	for _, key := range []string{"PageNumber", "PageSize", "TotalCount"} {
		if value, exists := result[key]; exists {
			number, ok := value.(float64)
			if !ok || number < 0 {
				return nil, fmt.Errorf("invalid upstream list pagination")
			}
			safeResult[key] = value
		}
	}
	sanitized["Result"] = safeResult
	return json.Marshal(sanitized)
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
		writeVolcAssetError(c, http.StatusBadRequest, "InvalidAction", "unsupported Volcengine asset action")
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
		writeVolcAssetError(c, http.StatusForbidden, "permission_denied", "asset action is not enabled for this channel protocol")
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
	bodyMap := make(map[string]any)
	if len(bytes.TrimSpace(body)) > 0 {
		if err = json.Unmarshal(body, &bodyMap); err != nil {
			writeVolcAssetError(c, http.StatusBadRequest, "InvalidRequest", "body must be a JSON object")
			return
		}
	}
	if bodyMap == nil {
		writeVolcAssetError(c, http.StatusBadRequest, "InvalidRequest", "body must be a JSON object")
		return
	}
	delete(bodyMap, "model")
	projectName, _ := otherInfo["project_name"].(string)
	projectName = strings.TrimSpace(projectName)
	if requestedProject, exists := bodyMap["ProjectName"]; exists && requestedProject != "" && requestedProject != projectName {
		writeVolcAssetError(c, http.StatusNotFound, "ResourceNotFound", "asset resource not found")
		return
	}
	if projectName != "" {
		bodyMap["ProjectName"] = projectName
	}

	listAction := logicalAction == volcasset.ActionListAssetGroups || logicalAction == volcasset.ActionListAssets
	var listAllowed map[string]struct{}
	if listAction {
		backendID, _ := otherInfo["backend_id"].(string)
		listAllowed, err = prepareVolcAssetListFilter(logicalAction, bodyMap, model.AssetResourceListScope{
			UserID: common.GetContextKeyInt(c, constant.ContextKeyUserId), ChannelID: channel.Id,
			BackendID: strings.TrimSpace(backendID), ProjectName: projectName,
		})
		if err != nil {
			writeVolcAssetError(c, http.StatusBadRequest, "InvalidRequest", "asset list cannot be safely scoped to owned resources")
			return
		}
	}

	resourceType := ""
	switch logicalAction {
	case volcasset.ActionGetAssetGroup, volcasset.ActionUpdateAssetGroup, volcasset.ActionDeleteAssetGroup:
		resourceType = model.AssetResourceTypeGroup
	case volcasset.ActionGetAsset, volcasset.ActionUpdateAsset, volcasset.ActionDeleteAsset:
		resourceType = model.AssetResourceTypeAsset
	}
	if resourceType != "" {
		resourceID, _ := bodyMap["Id"].(string)
		backendID, _ := otherInfo["backend_id"].(string)
		_, err = model.AuthorizeAssetResourceWithTx(model.DB, model.AssetResourceAccess{
			UserID: common.GetContextKeyInt(c, constant.ContextKeyUserId), ChannelID: channel.Id,
			BackendID: strings.TrimSpace(backendID), ProjectName: projectName,
			ResourceType: resourceType, ResourceID: strings.TrimSpace(resourceID),
		})
		if err != nil {
			writeVolcAssetError(c, http.StatusNotFound, "ResourceNotFound", "asset resource not found")
			return
		}
	}
	if (strings.HasPrefix(logicalAction, "Update") && !settings.AllowAssetUpdate) ||
		(strings.HasPrefix(logicalAction, "Delete") && !settings.AllowAssetDelete) {
		writeVolcAssetError(c, http.StatusForbidden, "permission_denied", "asset update/delete is disabled for this channel")
		return
	}
	channelPinned := false
	if logicalAction == volcasset.ActionCreateAsset {
		groupID, _ := bodyMap["GroupId"].(string)
		backendID, _ := otherInfo["backend_id"].(string)
		fixedChannelID, resolveErr := model.ResolveAssetCreateChannelWithTx(model.DB, model.AssetCreateScope{
			UserID:    common.GetContextKeyInt(c, constant.ContextKeyUserId),
			BackendID: strings.TrimSpace(backendID), ProjectName: projectName, GroupID: strings.TrimSpace(groupID),
		})
		if resolveErr != nil {
			writeVolcAssetError(c, http.StatusNotFound, "ResourceNotFound", "asset resource not found")
			return
		}
		usingGroup := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
		if usingGroup == "auto" {
			usingGroup = common.GetContextKeyString(c, constant.ContextKeyAutoGroup)
		}
		if !model.IsChannelEnabledForGroupModel(usingGroup, middleware.VolcAssetRoutingModel, fixedChannelID) {
			writeVolcAssetError(c, http.StatusNotFound, "ResourceNotFound", "asset resource not found")
			return
		}
		if fixedChannelID != channel.Id {
			fixedChannel, channelErr := model.CacheGetChannel(fixedChannelID)
			if channelErr != nil || fixedChannel.Type != constant.ChannelTypeVolcAssets || fixedChannel.Status != common.ChannelStatusEnabled {
				writeVolcAssetError(c, http.StatusNotFound, "ResourceNotFound", "asset resource not found")
				return
			}
			fixedOtherInfo := fixedChannel.GetOtherInfo()
			fixedBackendID, _ := fixedOtherInfo["backend_id"].(string)
			fixedProjectName, _ := fixedOtherInfo["project_name"].(string)
			fixedProtocol, _ := fixedOtherInfo["protocol"].(string)
			fixedProfile, profileErr := volcasset.ResolveProfile(fixedProtocol)
			if profileErr != nil || fixedProfile.Protocol != profile.Protocol ||
				strings.TrimSpace(fixedBackendID) != strings.TrimSpace(backendID) || strings.TrimSpace(fixedProjectName) != projectName {
				writeVolcAssetError(c, http.StatusNotFound, "ResourceNotFound", "asset resource not found")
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
	keyParts := strings.SplitN(strings.TrimSpace(channelKey), "|", 2)
	if len(keyParts) != 2 || strings.TrimSpace(keyParts[0]) == "" || keyParts[1] == "" {
		writeVolcAssetError(c, http.StatusBadGateway, "InvalidChannelCredential", "channel key must use AccessKey|SecretKey format")
		return
	}
	accessKey := strings.TrimSpace(keyParts[0])
	secretKey := keyParts[1]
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
		customName, _ := bodyMap["Name"].(string)
		bodyMap["Name"] = buildVolcAssetName(c, customName)
	}
	forwardBody, err := json.Marshal(bodyMap)
	if err != nil {
		writeVolcAssetError(c, http.StatusBadRequest, "InvalidRequest", "request body cannot be encoded")
		return
	}

	baseURL := common.GetContextKeyString(c, constant.ContextKeyChannelBaseUrl)
	if baseURL == "" {
		baseURL = channel.GetBaseURL()
	}
	if strings.TrimSpace(baseURL) == "" {
		baseURL = profile.DefaultBaseURL
	}
	upstreamURL, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || upstreamURL.Scheme == "" || upstreamURL.Host == "" {
		writeVolcAssetError(c, http.StatusBadGateway, "InvalidChannelEndpoint", "channel base URL is invalid")
		return
	}
	query := upstreamURL.Query()
	if upstreamURL.Path == "" {
		upstreamURL.Path = "/"
	}
	query.Set("Action", upstreamAction)
	query.Set("Version", profile.Version)
	upstreamURL.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(c.Request.Context(), http.MethodPost, upstreamURL.String(), bytes.NewReader(forwardBody))
	if err != nil {
		writeVolcAssetError(c, http.StatusBadGateway, "UpstreamRequestFailed", "failed to build upstream request")
		return
	}
	request.Host = upstreamURL.Host
	request.Header.Set("Content-Type", "application/json")
	region := volcAssetDefaultRegion
	if configuredRegion, ok := otherInfo["region"].(string); ok && strings.TrimSpace(configuredRegion) != "" {
		region = strings.TrimSpace(configuredRegion)
	}
	if err = volcasset.SignRequest(request, forwardBody, volcasset.SignConfig{
		AccessKey: accessKey,
		SecretKey: secretKey,
		Region:    region,
		Service:   profile.Service,
		Version:   profile.Version,
		Now:       time.Now(),
	}); err != nil {
		writeVolcAssetError(c, http.StatusBadGateway, "UpstreamRequestFailed", "failed to sign upstream request")
		return
	}

	billingInfo, billingStarted := beginVolcAssetBilling(c)
	if !billingStarted {
		return
	}
	defer finishVolcAssetBilling(c, billingInfo)
	if listAction && len(listAllowed) == 0 {
		writeEmptyVolcAssetList(c, bodyMap)
		return
	}

	client, err := service.GetHttpClientWithProxySettings(channel.GetSetting().Proxy, channel.GetSetting())
	if err != nil {
		writeVolcAssetError(c, http.StatusBadGateway, "UpstreamRequestFailed", "failed to configure upstream client")
		return
	}
	response, err := client.Do(request)
	if err != nil {
		writeVolcAssetError(c, http.StatusBadGateway, "UpstreamRequestFailed", "upstream request failed")
		return
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, volcAssetMaxResponseBytes+1))
	if err != nil {
		writeVolcAssetError(c, http.StatusBadGateway, "UpstreamResponseFailed", "failed to read upstream response")
		return
	}
	if len(responseBody) > volcAssetMaxResponseBytes {
		writeVolcAssetError(c, http.StatusBadGateway, "UpstreamResponseTooLarge", "upstream response exceeded the 8 MiB limit")
		return
	}
	if listAction {
		responseBody, err = filterVolcAssetListResponse(responseBody, listAllowed)
		if err != nil {
			writeVolcAssetError(c, http.StatusBadGateway, "UpstreamResponseFailed", "failed to validate upstream list response")
			return
		}
	}
	createAsset := logicalAction == volcasset.ActionCreateAsset
	createGroup := logicalAction == volcasset.ActionCreateAssetGroup
	if (createAsset || createGroup) && parseVolcAssetProbeResponse(response.StatusCode, responseBody) == nil {
		var envelope struct {
			Result struct {
				ID string `json:"Id"`
			} `json:"Result"`
		}
		_ = json.Unmarshal(responseBody, &envelope)
		resourceID := strings.TrimSpace(envelope.Result.ID)
		if resourceID == "" {
			if createAsset {
				auditVolcAssetCreateOrphan(c, billingInfo, http.StatusBadGateway, "", "upstream success response has no asset ID")
			} else {
				auditVolcAssetCreateGroupOrphan(c, billingInfo, http.StatusBadGateway, "", "upstream success response has no group ID")
			}
			writeVolcAssetError(c, http.StatusBadGateway, "UpstreamResponseFailed", "upstream create response did not include a resource ID")
			return
		}
		projectName, _ := bodyMap["ProjectName"].(string)
		backendID, _ := otherInfo["backend_id"].(string)
		resourceType := model.AssetResourceTypeGroup
		groupID := ""
		if createAsset {
			resourceType = model.AssetResourceTypeAsset
			groupID, _ = bodyMap["GroupId"].(string)
		}
		recordErr := model.DB.Transaction(func(tx *gorm.DB) error {
			return model.RecordAssetResourceWithTx(tx, &model.AssetResource{
				UserID: billingInfo.UserId, CreatorTokenID: billingInfo.TokenId, ChannelID: billingInfo.ChannelId,
				BackendID: strings.TrimSpace(backendID), ProjectName: strings.TrimSpace(projectName),
				ResourceType: resourceType, ResourceID: resourceID, GroupID: strings.TrimSpace(groupID),
			})
		})
		if recordErr != nil {
			if createAsset {
				auditVolcAssetCreateOrphan(c, billingInfo, http.StatusInternalServerError, resourceID, recordErr.Error())
			} else {
				auditVolcAssetCreateGroupOrphan(c, billingInfo, http.StatusInternalServerError, resourceID, recordErr.Error())
			}
			writeVolcAssetError(c, http.StatusInternalServerError, "AssetOwnershipRegistrationFailed", "failed to register upstream resource ownership")
			return
		}
	}
	service.IOCopyBytesGracefully(c, response, responseBody)
}
