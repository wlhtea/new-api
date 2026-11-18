package middleware

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/volcasset"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	VolcAssetProtocolContextKey     = "volc_asset_protocol"
	VolcAssetActionContextKey       = "volc_asset_action"
	VolcAssetRoutingModel           = "seedance-assets"
	volcAssetOriginalBodyContextKey = "volc_asset_original_body"

	inboundSignatureWindow = 15 * time.Minute
)

// GetVolcAssetOriginalBody returns a copy of the body authenticated by HMAC.
func GetVolcAssetOriginalBody(c *gin.Context) ([]byte, bool) {
	value, exists := c.Get(volcAssetOriginalBodyContextKey)
	if !exists {
		return nil, false
	}
	body, ok := value.([]byte)
	if !ok {
		return nil, false
	}
	return bytes.Clone(body), true
}

// GetVolcAssetAction returns the logical action resolved by the middleware.
func GetVolcAssetAction(c *gin.Context) (string, bool) {
	value, exists := c.Get(VolcAssetActionContextKey)
	if !exists {
		return "", false
	}
	action, ok := value.(string)
	return action, ok
}

// GetVolcAssetProtocol returns the protocol profile key resolved by the
// middleware.
func GetVolcAssetProtocol(c *gin.Context) (string, bool) {
	value, exists := c.Get(VolcAssetProtocolContextKey)
	if !exists {
		return "", false
	}
	protocol, ok := value.(string)
	return protocol, ok
}

// PrepareVolcAssetRequest keeps routing metadata for the root endpoint after
// VolcAssetTokenAuth has already resolved the protocol and action.
func PrepareVolcAssetRequest() gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, err := volcasset.ParseAction(volcasset.ProtocolDramart, c.Query("Action")); err == nil {
			// Keep legacy context values for requests that did not pass the
			// signed middleware (defensive; the ladder normally resolves it).
			if _, ok := GetVolcAssetProtocol(c); !ok {
				c.Set(VolcAssetProtocolContextKey, volcasset.ProtocolDramart)
				c.Set(VolcAssetActionContextKey, c.Query("Action"))
			}
		}
		c.Next()
	}
}

// foldKnownAction reports whether the action matches a known action of the
// profile case-insensitively but not exactly: the official gateway defers the
// rejection to the business layer (400 InvalidAction) after authentication.
func foldKnownAction(protocol, action string) bool {
	if _, err := volcasset.ParseAction(protocol, action); err == nil {
		return false
	}
	profile, err := volcasset.ResolveProfile(protocol)
	if err != nil {
		return false
	}
	candidates := []string{
		"CreateAssetGroup", "ListAssetGroups", "GetAssetGroup", "UpdateAssetGroup", "DeleteAssetGroup",
		"CreateAsset", "GetAsset", "ListAssets", "UpdateAsset", "DeleteAsset",
		"CreateVisualValidateSession", "GetVisualValidateResult",
	}
	for _, candidate := range candidates {
		names := []string{candidate}
		if profile.ActionPrefix != "" {
			names = append(names, profile.ActionPrefix+candidate)
		}
		for _, name := range names {
			if strings.EqualFold(name, action) {
				return true
			}
		}
	}
	return false
}

// VolcAssetTokenAuth authenticates official Volcengine asset requests on the
// root endpoint with the official gateway error ladder:
//
//	missing Action/Version → missing Authorization → malformed Authorization →
//	missing X-Date → unparseable X-Date → unknown service → unknown
//	action/version → expired signature → wrong region → unknown access key →
//	signature mismatch → (business) case-variant action.
func VolcAssetTokenAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		actionParam := c.Query("Action")
		versionParam := c.Query("Version")
		volcasset.SetInbound(c, volcasset.Inbound{Action: actionParam, Version: versionParam})

		if actionParam == "" {
			volcasset.WriteContractError(c, volcasset.GatewayMissingActionParameter())
			return
		}
		if versionParam == "" {
			volcasset.WriteContractError(c, volcasset.GatewayMissingVersionParameter())
			return
		}
		authHeader := c.GetHeader("Authorization")
		if authHeader == "" {
			volcasset.WriteContractError(c, volcasset.GatewayInvalidCredential())
			return
		}
		auth, err := volcasset.ParseAuthorization(authHeader)
		if err != nil {
			volcasset.WriteContractError(c, volcasset.GatewayInvalidAuthorization())
			return
		}
		current := volcasset.GetInbound(c)
		current.Service = auth.Scope.Service
		current.Region = auth.Scope.Region
		volcasset.SetInbound(c, current)

		xDate := c.GetHeader("X-Date")
		if xDate == "" {
			volcasset.WriteContractError(c, volcasset.GatewayMissingTimestamp())
			return
		}
		signedAt, dateErr := time.Parse("20060102T150405Z", xDate)
		if dateErr != nil {
			volcasset.WriteContractError(c, volcasset.GatewayInvalidTimestampParse())
			return
		}

		profile, serviceKnown := volcasset.ResolveServiceProfile(auth.Scope.Service)
		if !serviceKnown {
			volcasset.WriteContractError(c, volcasset.GatewayServiceNotFound(auth.Scope.Service))
			return
		}
		logical, actionErr := volcasset.ParseAction(profile.Protocol, actionParam)
		caseMismatch := false
		if actionErr != nil {
			if !foldKnownAction(profile.Protocol, actionParam) {
				volcasset.WriteContractError(c, volcasset.GatewayInvalidActionOrVersion(actionParam, versionParam))
				return
			}
			caseMismatch = true
		}
		if versionParam != profile.Version {
			volcasset.WriteContractError(c, volcasset.GatewayInvalidActionOrVersion(actionParam, versionParam))
			return
		}
		now := time.Now()
		delta := now.Sub(signedAt)
		if delta < 0 {
			delta = -delta
		}
		if delta > inboundSignatureWindow {
			volcasset.WriteContractError(c, volcasset.GatewaySignatureExpired())
			return
		}
		if auth.Scope.Region != volcasset.DefaultRegion {
			volcasset.WriteContractError(c, volcasset.GatewayInvalidEndpoint())
			return
		}

		token, err := model.GetTokenByVolcAccessKey(auth.AccessKey)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				volcasset.WriteContractError(c, volcasset.GatewayInvalidAccessKey(auth.AccessKey))
			} else {
				common.SysLog(common.LogText("VolcAssetTokenAuth access key lookup failed: %s", err.Error()))
				abortWithOpenAiMessage(c, http.StatusInternalServerError, "access key lookup failed")
			}
			return
		}
		if token.VolcSecretKey == nil || *token.VolcSecretKey == "" {
			volcasset.WriteContractError(c, volcasset.GatewayInvalidAccessKey(auth.AccessKey))
			return
		}

		storage, err := common.GetBodyStorage(c)
		if err != nil {
			abortWithOpenAiMessage(c, invalidRequestStatus(err), err.Error())
			return
		}
		body, err := storage.Bytes()
		if err != nil {
			abortWithOpenAiMessage(c, http.StatusBadRequest, err.Error())
			return
		}
		if err := volcasset.InboundVerifyRequest(c.Request, body, auth, *token.VolcSecretKey, volcasset.InboundVerifyConfig{Now: now}); err != nil {
			volcasset.WriteContractError(c, volcasset.GatewaySignatureDoesNotMatch())
			return
		}

		validatedToken, err := model.ValidateUserToken(token.Key)
		if err != nil {
			if errors.Is(err, model.ErrDatabase) {
				common.SysLog(common.LogText("VolcAssetTokenAuth ValidateUserToken database error: %s", err.Error()))
				abortWithOpenAiMessage(c, http.StatusInternalServerError, "database error")
			} else {
				volcasset.WriteContractError(c, volcasset.GatewayInvalidAccessKey(auth.AccessKey))
			}
			return
		}
		if caseMismatch {
			// Official business-level rejection of a case-variant known action.
			c.Set(volcAssetOriginalBodyContextKey, bytes.Clone(body))
			volcasset.WriteContractError(c, &volcasset.ContractError{Status: http.StatusBadRequest, Code: "InvalidAction", Message: "The specified action is invalid."})
			return
		}

		c.Set(volcAssetOriginalBodyContextKey, bytes.Clone(body))
		if _, err = storage.Seek(0, io.SeekStart); err != nil {
			abortWithOpenAiMessage(c, http.StatusInternalServerError, "failed to replay signed request body")
			return
		}
		c.Request.Body = io.NopCloser(storage)
		c.Set(VolcAssetProtocolContextKey, profile.Protocol)
		c.Set(VolcAssetActionContextKey, logical)
		c.Set(contextKeyTaskPluginEndpointModel, ModelRequest{Model: VolcAssetRoutingModel})
		if !authorizeTokenRequest(c, validatedToken) {
			return
		}
		c.Next()
	}
}

// ValidateVolcAssetJSONBody guards the Bearer asset route (/v1/assets/:action):
// it pins the inbound descriptor, rejects null and non-object bodies with the
// official body-format error, and pins routing to the fixed pseudo model.
func ValidateVolcAssetJSONBody() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !strings.HasPrefix(c.Request.URL.Path, "/v1/assets/") {
			c.Next()
			return
		}
		action := c.Param("action")
		if _, err := volcasset.ParseAction(volcasset.ProtocolArk, action); err != nil {
			if foldKnownAction(volcasset.ProtocolArk, action) {
				volcasset.SetInbound(c, volcasset.Inbound{Action: action})
				volcasset.WriteContractError(c, &volcasset.ContractError{Status: http.StatusBadRequest, Code: "InvalidAction", Message: "The specified action is invalid."})
				return
			}
			volcasset.SetInbound(c, volcasset.Inbound{Action: action})
			volcasset.WriteContractError(c, volcasset.GatewayInvalidActionOrVersion(action, volcasset.ProfileVersionArk))
			return
		}
		volcasset.SetInbound(c, volcasset.Inbound{Action: action, Version: volcasset.ProfileVersionArk, Service: "ark", Region: volcasset.DefaultRegion})
		storage, err := common.GetBodyStorage(c)
		if err != nil {
			volcasset.WriteContractError(c, &volcasset.ContractError{Status: invalidRequestStatus(err), Code: "InvalidRequest", Message: "request body could not be read"})
			return
		}
		body, err := io.ReadAll(storage)
		if err != nil {
			volcasset.WriteContractError(c, &volcasset.ContractError{Status: http.StatusBadRequest, Code: "InvalidRequest", Message: "request body could not be read"})
			return
		}
		if len(bytes.TrimSpace(body)) > 0 {
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
				volcasset.WriteContractError(c, &volcasset.ContractError{Status: http.StatusBadRequest, Code: "InvalidParameter.BodyFormat", Message: "The format of parameter in body is invalid."})
				return
			}
		}
		if _, err = storage.Seek(0, io.SeekStart); err != nil {
			volcasset.WriteContractError(c, &volcasset.ContractError{Status: http.StatusBadRequest, Code: "InvalidRequest", Message: "request body could not be replayed"})
			return
		}
		c.Request.Body = storage
		c.Set(contextKeyTaskPluginEndpointModel, ModelRequest{Model: VolcAssetRoutingModel})
		c.Next()
	}
}
