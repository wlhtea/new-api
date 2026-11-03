package relay

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
)

const maxAssetReferenceIDs = 64

var assetReferenceSchemePattern = regexp.MustCompile(`(?i)asset(?:%3a|\s*:)`)

func assetReferenceAuthorizationError() *dto.TaskError {
	taskErr := service.TaskErrorWrapperLocal(errors.New("asset reference is not authorized"), "asset_reference_forbidden", http.StatusForbidden)
	taskErr.NoRetry = true
	return taskErr
}

func collectAssetReferenceIDs(value any, ids *[]string, seen map[string]struct{}) error {
	switch typed := value.(type) {
	case string:
		if !strings.HasPrefix(typed, "asset://") {
			if assetReferenceSchemePattern.MatchString(typed) {
				return errors.New("malformed asset reference")
			}
			return nil
		}
		id := strings.TrimPrefix(typed, "asset://")
		if id == "" || len(id) > 191 || strings.HasPrefix(id, "/") || strings.Contains(id, `\`) ||
			!utf8.ValidString(id) || strings.ContainsFunc(id, unicode.IsSpace) || strings.ContainsFunc(id, unicode.IsControl) {
			return errors.New("malformed asset reference")
		}
		if _, exists := seen[id]; exists {
			return nil
		}
		if len(seen) >= maxAssetReferenceIDs {
			return errors.New("too many asset references")
		}
		seen[id] = struct{}{}
		*ids = append(*ids, id)
	case []any:
		for _, entry := range typed {
			if err := collectAssetReferenceIDs(entry, ids, seen); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, entry := range typed {
			if err := collectAssetReferenceIDs(entry, ids, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

func authorizeTaskAssetReferences(info *relaycommon.RelayInfo, requestBody []byte) *dto.TaskError {
	var decoded any
	if err := json.Unmarshal(requestBody, &decoded); err != nil {
		return assetReferenceAuthorizationError()
	}
	ids := make([]string, 0)
	if err := collectAssetReferenceIDs(decoded, &ids, make(map[string]struct{})); err != nil {
		return assetReferenceAuthorizationError()
	}
	if len(ids) == 0 {
		return nil
	}
	channel, err := model.CacheGetChannel(info.ChannelId)
	if err != nil {
		return assetReferenceAuthorizationError()
	}
	otherInfo := channel.GetOtherInfo()
	backendID, _ := otherInfo["backend_id"].(string)
	projectName, _ := otherInfo["project_name"].(string)
	if err = model.AuthorizeAssetReferencesWithTx(model.DB, model.AssetReferenceScope{
		UserID: info.UserId, BackendID: strings.TrimSpace(backendID), ProjectName: strings.TrimSpace(projectName),
	}, ids); err != nil {
		return assetReferenceAuthorizationError()
	}
	return nil
}
