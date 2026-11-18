package volcasset

import (
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// InboundVerifyConfig configures the lenient inbound signature check that
// mirrors the official endpoint exactly: a fifteen-minute clock window, the
// credential date may differ from X-Date, and x-content-sha256 is optional.
type InboundVerifyConfig struct {
	Now time.Time
}

// InboundVerifyRequest authenticates a client request the way the official
// Volcengine gateway does. The canonical request is built from the actual
// header values; when x-content-sha256 is present it must match the body.
func InboundVerifyRequest(req *http.Request, body []byte, auth Authorization, secretKey string, cfg InboundVerifyConfig) error {
	query, err := parseRequestQuery(req)
	if err != nil {
		return fmt.Errorf("invalid request query")
	}
	bodyHash := sha256Hex(body)
	if headerHash := strings.TrimSpace(req.Header.Get("X-Content-Sha256")); headerHash != "" {
		got, err := hex.DecodeString(headerHash)
		expected, _ := hex.DecodeString(bodyHash)
		if err != nil || subtle.ConstantTimeCompare(got, expected) != 1 {
			return fmt.Errorf("X-Content-Sha256 does not match the body")
		}
	}
	if err := validateInboundSignedHeaders(auth.SignedHeaders); err != nil {
		return err
	}
	canonical, err := canonicalRequestWithQuery(req, query, bodyHash, auth.SignedHeaders)
	if err != nil {
		return err
	}
	xDate := req.Header.Get("X-Date")
	scope := auth.Scope.Date + "/" + auth.Scope.Region + "/" + auth.Scope.Service + "/request"
	stringToSign := "HMAC-SHA256\n" + xDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	signature := signVolc([]byte(secretKey), auth.Scope.Date, auth.Scope.Region, auth.Scope.Service, stringToSign)
	got, err := hex.DecodeString(auth.Signature)
	if err != nil {
		return fmt.Errorf("decode signature")
	}
	if subtle.ConstantTimeCompare(got, signature) != 1 {
		return fmt.Errorf("signature mismatch")
	}
	return nil
}

func validateInboundSignedHeaders(signedHeaders []string) error {
	if len(signedHeaders) == 0 {
		return fmt.Errorf("empty signed headers")
	}
	seen := map[string]bool{}
	for i, name := range signedHeaders {
		if name == "" || name != strings.ToLower(name) || i > 0 && signedHeaders[i-1] >= name {
			return fmt.Errorf("signed headers must be unique, lowercase, and sorted")
		}
		if name == "authorization" || name == "content-length" {
			return fmt.Errorf("signed header %q is not allowed", name)
		}
		seen[name] = true
	}
	if !seen["host"] || !seen["x-date"] {
		return fmt.Errorf("host and x-date must be signed")
	}
	return nil
}

// InboundParseQuery is exported for middleware that needs the raw query map.
func InboundParseQuery(req *http.Request) (url.Values, error) {
	return parseRequestQuery(req)
}
