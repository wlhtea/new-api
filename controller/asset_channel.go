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
	"github.com/gin-gonic/gin"
)

const volcAssetDefaultRegion = "cn-beijing"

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

func auditVolcAssetCreateOrphan(c *gin.Context, info *relaycommon.RelayInfo, status int, resourceID, cause string) {
	common.SysError(common.LogText("Volcengine CreateAsset orphan fail-closed: resource_id=%q cause=%s", resourceID, cause))
	model.RecordAuditLog(c, model.AuditLog{
		UserId: info.UserId, ActorRole: c.GetInt("role"), Category: model.AuditCategorySecurity,
		Action: "volc_asset.create_asset_orphan", Content: "upstream CreateAsset succeeded without durable ownership registration",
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
	if (strings.HasPrefix(logicalAction, "Update") && !settings.AllowAssetUpdate) ||
		(strings.HasPrefix(logicalAction, "Delete") && !settings.AllowAssetDelete) {
		writeVolcAssetError(c, http.StatusForbidden, "permission_denied", "asset update/delete is disabled for this channel")
		return
	}

	channelKey := common.GetContextKeyString(c, constant.ContextKeyChannelKey)
	if channelKey == "" {
		key, _, apiErr := channel.GetNextEnabledKey()
		if apiErr != nil {
			writeVolcAssetError(c, http.StatusBadGateway, "ChannelUnavailable", "no enabled channel key is available")
			return
		}
		channelKey = key
	}
	keyParts := strings.SplitN(strings.TrimSpace(channelKey), "|", 2)
	if len(keyParts) != 2 || strings.TrimSpace(keyParts[0]) == "" || keyParts[1] == "" {
		writeVolcAssetError(c, http.StatusBadGateway, "InvalidChannelCredential", "channel key must use AccessKey|SecretKey format")
		return
	}
	accessKey := strings.TrimSpace(keyParts[0])
	secretKey := keyParts[1]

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
	delete(bodyMap, "model")
	if logicalAction == volcasset.ActionCreateAsset {
		customName, _ := bodyMap["Name"].(string)
		bodyMap["Name"] = buildVolcAssetName(c, customName)
	}
	if projectName, ok := otherInfo["project_name"].(string); ok && strings.TrimSpace(projectName) != "" {
		if current, exists := bodyMap["ProjectName"]; !exists || current == "" {
			bodyMap["ProjectName"] = strings.TrimSpace(projectName)
		}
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
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		writeVolcAssetError(c, http.StatusBadGateway, "UpstreamResponseFailed", "failed to read upstream response")
		return
	}
	if logicalAction == volcasset.ActionCreateAsset && parseVolcAssetProbeResponse(response.StatusCode, responseBody) == nil {
		var envelope struct {
			Result struct {
				ID string `json:"Id"`
			} `json:"Result"`
		}
		_ = json.Unmarshal(responseBody, &envelope)
		if strings.TrimSpace(envelope.Result.ID) == "" {
			auditVolcAssetCreateOrphan(c, billingInfo, http.StatusBadGateway, "", "upstream success response has no asset ID")
			writeVolcAssetError(c, http.StatusBadGateway, "UpstreamResponseFailed", "upstream CreateAsset response did not include an asset ID")
			return
		}
		projectName, _ := bodyMap["ProjectName"].(string)
		groupID, _ := bodyMap["GroupId"].(string)
		backendID, _ := otherInfo["backend_id"].(string)
		resourceID := strings.TrimSpace(envelope.Result.ID)
		recordErr := model.RecordAssetResourceWithTx(model.DB, &model.AssetResource{
			UserID: billingInfo.UserId, CreatorTokenID: billingInfo.TokenId, ChannelID: billingInfo.ChannelId,
			BackendID: strings.TrimSpace(backendID), ProjectName: strings.TrimSpace(projectName),
			ResourceType: model.AssetResourceTypeAsset, ResourceID: resourceID,
			GroupID: strings.TrimSpace(groupID),
		})
		if recordErr != nil {
			auditVolcAssetCreateOrphan(c, billingInfo, http.StatusInternalServerError, resourceID, recordErr.Error())
			writeVolcAssetError(c, http.StatusInternalServerError, "AssetOwnershipRegistrationFailed", "failed to register upstream asset ownership")
			return
		}
	}
	service.IOCopyBytesGracefully(c, response, responseBody)
}
