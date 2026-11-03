package volcasset

import (
	"fmt"
	"net/http"
	"strings"
	"time"
)

// SignConfig contains the upstream credentials and explicit protocol contract.
// SignedHeaders optionally replaces the official
// content-type;host;x-content-sha256;x-date default with a sorted lowercase
// list that still includes host, x-content-sha256, and x-date.
type SignConfig struct {
	AccessKey     string
	SecretKey     string
	Region        string
	Service       string
	Version       string
	Now           time.Time
	SignedHeaders []string
}

// SignRequest recomputes the body hash, X-Date, and Authorization for the
// original body and raw query, using req.Host as the upstream Host header.
func SignRequest(req *http.Request, body []byte, cfg SignConfig) error {
	if req == nil {
		return fmt.Errorf("missing request")
	}
	query, err := parseRequestQuery(req)
	if err != nil {
		return err
	}
	bodyHash := sha256Hex(body)
	xDate := cfg.Now.UTC().Format("20060102T150405Z")
	signedHeaders := cfg.SignedHeaders
	if len(signedHeaders) == 0 {
		signedHeaders = []string{"content-type", "host", "x-content-sha256", "x-date"}
	}
	date := cfg.Now.UTC().Format("20060102")
	scope := date + "/" + cfg.Region + "/" + cfg.Service + "/request"
	auth := Authorization{
		AccessKey:     cfg.AccessKey,
		Scope:         CredentialScope{Date: date, Region: cfg.Region, Service: cfg.Service},
		SignedHeaders: signedHeaders,
	}

	signingReq := new(http.Request)
	*signingReq = *req
	signingReq.Header = req.Header.Clone()
	if signingReq.Header == nil {
		signingReq.Header = make(http.Header)
	}
	signingReq.Header.Set("X-Content-Sha256", bodyHash)
	signingReq.Header.Set("X-Date", xDate)
	if err := validateRequestContract(signingReq, query, bodyHash, auth, VerifyConfig{
		AccessKey: cfg.AccessKey, Region: cfg.Region, Service: cfg.Service, Version: cfg.Version, Now: cfg.Now,
	}); err != nil {
		return err
	}
	canonical, err := canonicalRequestWithQuery(signingReq, query, bodyHash, signedHeaders)
	if err != nil {
		return err
	}
	stringToSign := "HMAC-SHA256\n" + xDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	signature := signVolc([]byte(cfg.SecretKey), date, cfg.Region, cfg.Service, stringToSign)
	credential := cfg.AccessKey + "/" + scope
	authorization := fmt.Sprintf("HMAC-SHA256 Credential=%s, SignedHeaders=%s, Signature=%x", credential, strings.Join(signedHeaders, ";"), signature)

	if req.Header == nil {
		req.Header = make(http.Header)
	}
	req.Header.Set("X-Content-Sha256", bodyHash)
	req.Header.Set("X-Date", xDate)
	req.Header.Set("Authorization", authorization)
	return nil
}
