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
	"github.com/QuantumNous/new-api/i18n"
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
	volcAssetRegion                 = "cn-beijing"
)

// PrepareVolcAssetRequest exposes only routing metadata. The signed body stays
// byte-for-byte intact; Distribute reads the pseudo model from request context.
func PrepareVolcAssetRequest() gin.HandlerFunc {
	return func(c *gin.Context) {
		action, err := volcasset.ParseAction(volcasset.ProtocolDramart, c.Query("Action"))
		if err != nil {
			abortWithOpenAiMessage(c, http.StatusBadRequest, "unknown Volcengine asset action")
			return
		}
		c.Set(VolcAssetProtocolContextKey, volcasset.ProtocolDramart)
		c.Set(VolcAssetActionContextKey, action)
		c.Set(contextKeyTaskPluginEndpointModel, ModelRequest{Model: VolcAssetRoutingModel})
		c.Next()
	}
}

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

// ValidateVolcAssetJSONBody rejects null and non-object JSON on the Bearer
// asset route and pins routing to the fixed pseudo model. The official asset
// API has no "model" field, so clients may omit it; any model value a client
// still sends is ignored for token limits, channel selection and billing, and
// RelayVolcAsset strips it before signing the upstream request.
func ValidateVolcAssetJSONBody() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !strings.HasPrefix(c.Request.URL.Path, "/v1/assets/") {
			c.Next()
			return
		}
		storage, err := common.GetBodyStorage(c)
		if err != nil {
			volcasset.WriteError(c, http.StatusBadRequest, "InvalidRequest", "body must be a JSON object")
			c.Abort()
			return
		}
		body, err := io.ReadAll(storage)
		if err != nil {
			volcasset.WriteError(c, http.StatusBadRequest, "InvalidRequest", "body must be a JSON object")
			c.Abort()
			return
		}
		if len(bytes.TrimSpace(body)) > 0 {
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
				volcasset.WriteError(c, http.StatusBadRequest, "InvalidRequest", "body must be a JSON object")
				c.Abort()
				return
			}
		}
		if _, err = storage.Seek(0, io.SeekStart); err != nil {
			volcasset.WriteError(c, http.StatusBadRequest, "InvalidRequest", "body must be a JSON object")
			c.Abort()
			return
		}
		c.Request.Body = storage
		c.Set(contextKeyTaskPluginEndpointModel, ModelRequest{Model: VolcAssetRoutingModel})
		c.Next()
	}
}

// VolcAssetTokenAuth authenticates official Volcengine asset requests.
func VolcAssetTokenAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, err := volcasset.ParseAction(volcasset.ProtocolDramart, c.Query("Action")); err != nil {
			volcasset.WriteError(c, http.StatusNotFound, "InvalidAction", "unknown Volcengine asset action")
			return
		}
		auth, err := volcasset.ParseAuthorization(c.GetHeader("Authorization"))
		if err != nil {
			abortWithOpenAiMessage(c, http.StatusUnauthorized, common.TranslateMessage(c, i18n.MsgTokenInvalid))
			return
		}
		token, err := model.GetTokenByVolcAccessKey(auth.AccessKey)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				abortWithOpenAiMessage(c, http.StatusUnauthorized, common.TranslateMessage(c, i18n.MsgTokenInvalid))
			} else {
				common.SysLog(common.LogText("VolcAssetTokenAuth access key lookup failed: %s", err.Error()))
				abortWithOpenAiMessage(c, http.StatusInternalServerError, common.TranslateMessage(c, i18n.MsgDatabaseError))
			}
			return
		}
		if token.VolcSecretKey == nil || *token.VolcSecretKey == "" {
			abortWithOpenAiMessage(c, http.StatusUnauthorized, common.TranslateMessage(c, i18n.MsgTokenInvalid))
			return
		}
		storage, err := common.GetBodyStorage(c)
		if err != nil {
			abortWithOpenAiMessage(c, invalidRequestStatus(err), i18n.T(c, i18n.MsgDistributorInvalidRequest, map[string]any{"Error": err.Error()}))
			return
		}
		body, err := storage.Bytes()
		if err != nil {
			abortWithOpenAiMessage(c, http.StatusBadRequest, i18n.T(c, i18n.MsgDistributorInvalidRequest, map[string]any{"Error": err.Error()}))
			return
		}
		profile, err := volcasset.ResolveProfile(volcasset.ProtocolDramart)
		if err != nil {
			abortWithOpenAiMessage(c, http.StatusInternalServerError, "Volcengine asset profile is unavailable")
			return
		}
		if err = volcasset.VerifyRequest(c.Request, body, auth, *token.VolcSecretKey, volcasset.VerifyConfig{
			AccessKey: auth.AccessKey,
			Region:    volcAssetRegion,
			Service:   profile.Service,
			Version:   profile.Version,
			Now:       time.Now(),
		}); err != nil {
			abortWithOpenAiMessage(c, http.StatusUnauthorized, common.TranslateMessage(c, i18n.MsgTokenInvalid))
			return
		}
		validatedToken, err := model.ValidateUserToken(token.Key)
		if err != nil {
			if errors.Is(err, model.ErrDatabase) {
				common.SysLog(common.LogText("VolcAssetTokenAuth ValidateUserToken database error: %s", err.Error()))
				abortWithOpenAiMessage(c, http.StatusInternalServerError, common.TranslateMessage(c, i18n.MsgDatabaseError))
			} else {
				abortWithOpenAiMessage(c, http.StatusUnauthorized, common.TranslateMessage(c, i18n.MsgTokenInvalid))
			}
			return
		}
		c.Set(volcAssetOriginalBodyContextKey, bytes.Clone(body))
		if _, err = storage.Seek(0, io.SeekStart); err != nil {
			abortWithOpenAiMessage(c, http.StatusInternalServerError, "failed to replay signed request body")
			return
		}
		c.Request.Body = io.NopCloser(storage)
		if !authorizeTokenRequest(c, validatedToken) {
			return
		}
		c.Next()
	}
}
