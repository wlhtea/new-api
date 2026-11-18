package volcasset

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// CredentialScope identifies the date, region, and service used to derive a
// Volcengine signing key.
type CredentialScope struct {
	Date    string
	Region  string
	Service string
}

// Authorization is the parsed HMAC-SHA256 Authorization header. AccessKey is
// available before the caller resolves the corresponding secret key.
type Authorization struct {
	AccessKey     string
	Scope         CredentialScope
	SignedHeaders []string
	Signature     string
}

// VerifyConfig contains the explicitly resolved credential, protocol contract,
// and verification time.
type VerifyConfig struct {
	AccessKey string
	Region    string
	Service   string
	Version   string
	Now       time.Time
}

// VerifyRequest authenticates the original body and raw request query using the
// secret resolved from auth.AccessKey. It does not consume or rewrite req.Body.
func VerifyRequest(req *http.Request, body []byte, auth Authorization, secretKey string, cfg VerifyConfig) error {
	query, err := parseRequestQuery(req)
	if err != nil {
		return err
	}
	bodyHash := sha256Hex(body)
	if err := validateRequestContract(req, query, bodyHash, auth, cfg); err != nil {
		return err
	}
	signedHeaders := auth.SignedHeaders
	canonical, err := canonicalRequestWithQuery(req, query, bodyHash, signedHeaders)
	if err != nil {
		return err
	}
	xDate := req.Header.Get("X-Date")
	scope := auth.Scope.Date + "/" + auth.Scope.Region + "/" + auth.Scope.Service + "/request"
	stringToSign := "HMAC-SHA256\n" + xDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	signature := signVolc([]byte(secretKey), auth.Scope.Date, auth.Scope.Region, auth.Scope.Service, stringToSign)
	got, err := hex.DecodeString(auth.Signature)
	if err != nil {
		return fmt.Errorf("decode signature: %w", err)
	}
	if subtle.ConstantTimeCompare(got, signature) != 1 {
		return fmt.Errorf("signature mismatch")
	}
	return nil
}

func validateRequestContract(req *http.Request, query url.Values, bodyHash string, auth Authorization, cfg VerifyConfig) error {
	if req == nil || req.URL == nil {
		return fmt.Errorf("missing request")
	}
	if req.Method != http.MethodPost && req.Method != http.MethodPut &&
		req.Method != http.MethodDelete && req.Method != http.MethodPatch {
		return fmt.Errorf("Volcengine signing requires a body-carrying method")
	}
	if err := validateSignedHeaders(auth.SignedHeaders); err != nil {
		return err
	}
	if req.URL.Path != "/" || req.Host == "" {
		return fmt.Errorf("Volcengine signing requires the root path and an explicit host")
	}
	actions, versions := query["Action"], query["Version"]
	if len(actions) != 1 || actions[0] == "" {
		return fmt.Errorf("exactly one non-empty Action query parameter is required")
	}
	if len(versions) != 1 || versions[0] != cfg.Version {
		return fmt.Errorf("query Version does not match the explicit profile")
	}
	if auth.AccessKey != cfg.AccessKey {
		return fmt.Errorf("access key does not match the explicitly resolved credential")
	}
	if auth.Scope.Region != cfg.Region || auth.Scope.Service != cfg.Service {
		return fmt.Errorf("credential scope does not match the explicit profile")
	}
	xDate := req.Header.Get("X-Date")
	signedAt, err := time.Parse("20060102T150405Z", xDate)
	if err != nil {
		return fmt.Errorf("invalid X-Date: %w", err)
	}
	if auth.Scope.Date != signedAt.Format("20060102") {
		return fmt.Errorf("credential date does not match X-Date")
	}
	delta := cfg.Now.Sub(signedAt)
	if delta < 0 {
		delta = -delta
	}
	if delta > 5*time.Minute {
		return fmt.Errorf("X-Date is outside the five-minute verification window")
	}
	gotBodyHash, err := hex.DecodeString(req.Header.Get("X-Content-Sha256"))
	expectedBodyHash, _ := hex.DecodeString(bodyHash)
	if err != nil || subtle.ConstantTimeCompare(gotBodyHash, expectedBodyHash) != 1 {
		return fmt.Errorf("X-Content-Sha256 does not match the body")
	}
	required := map[string]bool{"host": false, "x-content-sha256": false, "x-date": false}
	for _, name := range auth.SignedHeaders {
		if _, ok := required[name]; ok {
			required[name] = true
		}
		if name != "host" && (len(req.Header.Values(name)) != 1 || strings.TrimSpace(req.Header.Get(name)) == "") {
			return fmt.Errorf("signed header %q must have exactly one non-empty value", name)
		}
	}
	for name, present := range required {
		if !present {
			return fmt.Errorf("required signed header %q is missing", name)
		}
	}
	return nil
}

func parseRequestQuery(req *http.Request) (url.Values, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("missing request")
	}
	query, err := url.ParseQuery(req.URL.RawQuery)
	if err != nil {
		return nil, fmt.Errorf("invalid URL query: %w", err)
	}
	return query, nil
}

func canonicalQuery(query url.Values) string {
	return strings.ReplaceAll(query.Encode(), "+", "%20")
}

func canonicalRequest(req *http.Request, bodyHash string, signedHeaders []string) (string, error) {
	query, err := parseRequestQuery(req)
	if err != nil {
		return "", err
	}
	return canonicalRequestWithQuery(req, query, bodyHash, signedHeaders)
}

func canonicalRequestWithQuery(req *http.Request, query url.Values, bodyHash string, signedHeaders []string) (string, error) {
	var canonicalHeaders strings.Builder
	for _, name := range signedHeaders {
		value := req.Header.Get(name)
		if name == "host" {
			value = req.Host
		}
		value = strings.TrimSpace(value)
		if name == "host" && strings.Contains(value, ":") {
			split := strings.Split(value, ":")
			port := split[1]
			if port == "80" || port == "443" {
				value = split[0]
			}
		}
		canonicalHeaders.WriteString(name)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(value)
		canonicalHeaders.WriteByte('\n')
	}
	signedHeaderList := strings.Join(signedHeaders, ";")
	return strings.Join([]string{
		req.Method,
		req.URL.Path,
		canonicalQuery(query),
		canonicalHeaders.String(),
		signedHeaderList,
		bodyHash,
	}, "\n"), nil
}

func sha256Hex(value []byte) string {
	digest := sha256.Sum256(value)
	return hex.EncodeToString(digest[:])
}

func signVolc(secretKey []byte, date, region, service, stringToSign string) []byte {
	kDate := hmacSHA256(secretKey, date)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	kSigning := hmacSHA256(kService, "request")
	return hmacSHA256(kSigning, stringToSign)
}

func hmacSHA256(key []byte, value string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(value))
	return mac.Sum(nil)
}

func validateSignedHeaders(signedHeaders []string) error {
	if len(signedHeaders) == 0 {
		return fmt.Errorf("empty signed headers")
	}
	for i, name := range signedHeaders {
		if name == "" || name != strings.ToLower(name) || i > 0 && signedHeaders[i-1] >= name {
			return fmt.Errorf("signed headers must be unique, lowercase, and sorted")
		}
		if name == "authorization" || name == "content-length" {
			return fmt.Errorf("signed header %q is not allowed", name)
		}
	}
	return nil
}

// ParseAuthorization parses an official HMAC-SHA256 Authorization header so
// middleware can resolve AccessKey before obtaining the corresponding secret.
func ParseAuthorization(value string) (Authorization, error) {
	const prefix = "HMAC-SHA256 "
	if !strings.HasPrefix(value, prefix) {
		return Authorization{}, fmt.Errorf("unsupported authorization algorithm")
	}
	parts := strings.Split(strings.TrimPrefix(value, prefix), ", ")
	if len(parts) != 3 || !strings.HasPrefix(parts[0], "Credential=") ||
		!strings.HasPrefix(parts[1], "SignedHeaders=") || !strings.HasPrefix(parts[2], "Signature=") {
		return Authorization{}, fmt.Errorf("malformed authorization header")
	}
	credential := strings.TrimPrefix(parts[0], "Credential=")
	credentialParts := strings.Split(credential, "/")
	if len(credentialParts) != 5 || credentialParts[4] != "request" {
		return Authorization{}, fmt.Errorf("malformed credential scope")
	}
	for _, part := range credentialParts[:4] {
		if part == "" {
			return Authorization{}, fmt.Errorf("empty credential component")
		}
	}
	headerList := strings.TrimPrefix(parts[1], "SignedHeaders=")
	if headerList == "" {
		return Authorization{}, fmt.Errorf("empty signed headers")
	}
	signedHeaders := strings.Split(headerList, ";")
	if err := validateSignedHeaders(signedHeaders); err != nil {
		return Authorization{}, err
	}
	signature := strings.TrimPrefix(parts[2], "Signature=")
	decodedSignature, err := hex.DecodeString(signature)
	if err != nil || len(decodedSignature) != sha256.Size {
		return Authorization{}, fmt.Errorf("malformed HMAC-SHA256 signature")
	}
	return Authorization{
		AccessKey: credentialParts[0],
		Scope: CredentialScope{
			Date:    credentialParts[1],
			Region:  credentialParts[2],
			Service: credentialParts[3],
		},
		SignedHeaders: signedHeaders,
		Signature:     signature,
	}, nil
}
