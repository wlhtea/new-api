package relay

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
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
const maxAssetReferenceDecodePasses = 8

const assetReferenceSchemeStemToken = `(?:a|%61)(?:s|%73)(?:s|%73)(?:e|%65)(?:t|%74)`
const assetReferenceSchemeToken = assetReferenceSchemeStemToken + `(?:%3a|\s*:)`

var (
	assetReferenceSchemePattern          = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])` + assetReferenceSchemeToken)
	assetReferenceSchemePrefix           = regexp.MustCompile(`(?i)^` + assetReferenceSchemeToken)
	assetReferenceSchemeStemPattern      = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])` + assetReferenceSchemeStemToken)
	assetReferencePercentSequencePattern = regexp.MustCompile(`%.{0,2}`)
)

func assetReferenceAuthorizationError() *dto.TaskError {
	taskErr := service.TaskErrorWrapperLocal(errors.New("asset reference is not authorized"), "asset_reference_forbidden", http.StatusForbidden)
	taskErr.NoRetry = true
	return taskErr
}

func collectAssetReferenceIDs(value any, ids *[]string, seen map[string]struct{}) error {
	return collectAssetReferenceIDsWithField(value, ids, seen, false)
}

func collectAssetReferenceIDsWithField(value any, ids *[]string, seen map[string]struct{}, mediaURLField bool) error {
	switch typed := value.(type) {
	case string:
		if !strings.HasPrefix(typed, "asset://") {
			candidate := typed
			compactCandidate := !strings.ContainsFunc(typed, unicode.IsSpace)
			decodeFailed := false
			for pass := 0; pass <= maxAssetReferenceDecodePasses; pass++ {
				wholeStringCandidate := false
				if prefix := assetReferenceSchemePrefix.FindStringIndex(candidate); prefix != nil {
					// Prose such as "asset: URI scheme" is not a URI. A compact
					// scheme-led token is a malformed reference wherever it appears.
					wholeStringCandidate = !strings.ContainsFunc(candidate[prefix[1]:], unicode.IsSpace)
				}
				// The original compact input remains a candidate even if a later
				// decoding layer introduces whitespace; only original prose may be prose.
				if assetReferenceSchemePattern.MatchString(candidate) && (mediaURLField || compactCandidate || wholeStringCandidate) {
					return errors.New("malformed asset reference")
				}

				decoded, decodeErr := url.PathUnescape(candidate)
				if decodeErr != nil {
					decodeFailed = true
					// A bad escape must not hide valid encoded sequences in another
					// layer. This fallback is only a detection copy; the request body
					// always retains the original string.
					decoded = assetReferencePercentSequencePattern.ReplaceAllStringFunc(candidate, func(encoded string) string {
						unescaped, err := url.PathUnescape(encoded)
						if err != nil {
							return ""
						}
						return unescaped
					})
				}
				if decodeFailed && (mediaURLField || compactCandidate) &&
					(assetReferenceSchemeStemPattern.MatchString(candidate) || assetReferenceSchemeStemPattern.MatchString(decoded)) {
					// Removing a malformed escape may also remove the colon. Once a
					// suspicious media/compact value exposes the asset stem, fail
					// closed instead of treating the sanitized copy as harmless.
					return errors.New("malformed asset reference")
				}
				if decoded == candidate {
					return nil
				}
				if pass == maxAssetReferenceDecodePasses {
					if mediaURLField || compactCandidate {
						// Never assume a candidate is safe merely because the bounded
						// decoder stopped before exposing all of its layers.
						return errors.New("malformed asset reference")
					}
					return nil
				}
				candidate = decoded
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
			if err := collectAssetReferenceIDsWithField(entry, ids, seen, mediaURLField); err != nil {
				return err
			}
		}
	case map[string]any:
		for key, entry := range typed {
			if err := collectAssetReferenceIDsWithField(entry, ids, seen, isAssetReferenceMediaField(key)); err != nil {
				return err
			}
		}
	}
	return nil
}

func isAssetReferenceMediaField(key string) bool {
	normalized := strings.ToLower(strings.TrimSpace(key))
	return normalized == "url" || normalized == "uri" ||
		strings.HasSuffix(normalized, "_url") || strings.HasSuffix(normalized, "_uri")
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
	if info == nil || info.ChannelMeta == nil {
		return assetReferenceAuthorizationError()
	}
	backendID, _ := info.ChannelOtherInfo["backend_id"].(string)
	projectName, _ := info.ChannelOtherInfo["project_name"].(string)
	if err := model.AuthorizeAssetReferencesWithTx(model.DB, model.AssetReferenceScope{
		UserID: info.UserId, BackendID: strings.TrimSpace(backendID), ProjectName: strings.TrimSpace(projectName),
	}, ids); err != nil {
		return assetReferenceAuthorizationError()
	}
	return nil
}
