package volcasset

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type signingFixture struct {
	Algorithm       string `json:"algorithm"`
	Region          string `json:"region"`
	Service         string `json:"service"`
	Version         string `json:"version"`
	FakeCredentials struct {
		AccessKey string `json:"access_key"`
		SecretKey string `json:"secret_key"`
	} `json:"fake_credentials"`
	Cases []struct {
		Action   string `json:"action"`
		Expected struct {
			Authorization  string `json:"authorization"`
			CanonicalQuery string `json:"canonical_query"`
			Signature      string `json:"signature"`
		} `json:"expected"`
		Request struct {
			Body           string            `json:"body"`
			RawQuery       string            `json:"raw_query"`
			CanonicalQuery string            `json:"canonical_query"`
			Headers        map[string]string `json:"headers"`
			Host           string            `json:"host"`
			Method         string            `json:"method"`
			Path           string            `json:"path"`
		} `json:"request"`
	} `json:"cases"`
}

func loadSigningFixture(t *testing.T, path string) signingFixture {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var fixture signingFixture
	require.NoError(t, json.Unmarshal(data, &fixture))
	require.NotEmpty(t, fixture.Cases)
	return fixture
}

func fixtureRequest(t *testing.T, fixture signingFixture, index int) (*http.Request, []byte) {
	t.Helper()
	item := fixture.Cases[index]
	body := []byte(item.Request.Body)
	rawQuery := item.Request.CanonicalQuery
	if item.Request.RawQuery != "" {
		rawQuery = item.Request.RawQuery
	}
	req, err := http.NewRequest(item.Request.Method, "https://"+item.Request.Host+item.Request.Path+"?"+rawQuery, bytes.NewReader(body))
	require.NoError(t, err)
	req.Host = item.Request.Host
	for name, value := range item.Request.Headers {
		req.Header.Set(name, value)
	}
	return req, body
}

func fixtureNow(t *testing.T, req *http.Request) time.Time {
	t.Helper()
	now, err := time.Parse("20060102T150405Z", req.Header.Get("X-Date"))
	require.NoError(t, err)
	return now
}

func TestVerifyOfficialFixtures(t *testing.T) {
	fixture := loadSigningFixture(t, "../../tests/fixtures/volcassets/dramart/signing-requests.json")
	require.Len(t, fixture.Cases, 2)
	for i := range fixture.Cases {
		t.Run(fixture.Cases[i].Action, func(t *testing.T) {
			req, body := fixtureRequest(t, fixture, i)
			originalBody := append([]byte(nil), body...)
			originalRawQuery := req.URL.RawQuery
			req.RequestURI = req.URL.RequestURI()
			originalRequestURI := req.RequestURI
			auth, err := ParseAuthorization(fixture.Cases[i].Expected.Authorization)
			require.NoError(t, err)
			require.Equal(t, fixture.FakeCredentials.AccessKey, auth.AccessKey)
			err = VerifyRequest(req, body, auth, fixture.FakeCredentials.SecretKey, VerifyConfig{
				AccessKey: fixture.FakeCredentials.AccessKey,
				Region:    fixture.Region, Service: fixture.Service, Version: fixture.Version, Now: fixtureNow(t, req),
			})
			require.NoError(t, err)
			require.Equal(t, originalBody, body)
			require.Equal(t, originalRawQuery, req.URL.RawQuery)
			require.Equal(t, originalRequestURI, req.RequestURI)
		})
	}
}

func TestVerifyRejectsInvalidQuery(t *testing.T) {
	fixture := loadSigningFixture(t, "../../tests/fixtures/volcassets/dramart/signing-requests.json")
	tests := []struct {
		name      string
		suffix    string
		wantError bool
	}{
		{name: "untampered"},
		{name: "invalid action escape", suffix: "&Action=%zz", wantError: true},
		{name: "invalid other escape", suffix: "&Other=%zz", wantError: true},
		{name: "invalid action separator", suffix: "&Action=Other;opaque=1", wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, body := fixtureRequest(t, fixture, 0)
			originalRawQuery := req.URL.RawQuery
			req.URL.RawQuery += tt.suffix
			require.Equal(t, originalRawQuery+tt.suffix, req.URL.RawQuery)
			_, parseErr := url.ParseQuery(req.URL.RawQuery)
			if tt.wantError {
				require.Error(t, parseErr)
			} else {
				require.NoError(t, parseErr)
			}
			auth, err := ParseAuthorization(fixture.Cases[0].Expected.Authorization)
			require.NoError(t, err)
			err = VerifyRequest(req, body, auth, fixture.FakeCredentials.SecretKey,
				verifyConfigForFixture(fixture, fixtureNow(t, req)))
			if tt.wantError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestVerifyIndependentArkReference(t *testing.T) {
	fixture := loadSigningFixture(t, "../../tests/fixtures/volcassets/ark/signing-request.json")
	req, body := fixtureRequest(t, fixture, 0)
	require.Empty(t, body)
	require.Contains(t, req.URL.RawQuery, "dup=space%20value")
	auth, err := ParseAuthorization(fixture.Cases[0].Expected.Authorization)
	require.NoError(t, err)
	require.Contains(t, auth.SignedHeaders, "x-custom")
	require.NoError(t, VerifyRequest(req, body, auth, fixture.FakeCredentials.SecretKey,
		verifyConfigForFixture(fixture, fixtureNow(t, req))))
}

func TestCanonicalRequestHostMatchesOfficialSDK(t *testing.T) {
	fixture := loadSigningFixture(t, "../../tests/fixtures/volcassets/dramart/signing-requests.json")
	tests := []struct {
		name, scheme, host, want string
	}{
		{name: "http default 80", scheme: "http", host: "example.com:80", want: "example.com"},
		{name: "https default 443", scheme: "https", host: "example.com:443", want: "example.com"},
		{name: "http 443 also stripped", scheme: "http", host: "example.com:443", want: "example.com"},
		{name: "https 80 also stripped", scheme: "https", host: "example.com:80", want: "example.com"},
		{name: "http nondefault", scheme: "http", host: "example.com:8080", want: "example.com:8080"},
		{name: "https nondefault", scheme: "https", host: "example.com:8443", want: "example.com:8443"},
		{name: "IPv6 literal", scheme: "https", host: "[2001:db8::1]", want: "[2001:db8::1]"},
		{name: "IPv6 http 80 official behavior", scheme: "http", host: "[2001:db8::1]:80", want: "[2001:db8::1]:80"},
		{name: "IPv6 https 443 official behavior", scheme: "https", host: "[2001:db8::1]:443", want: "[2001:db8::1]:443"},
		{name: "IPv6 nondefault", scheme: "https", host: "[2001:db8::1]:8443", want: "[2001:db8::1]:8443"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, body := fixtureRequest(t, fixture, 0)
			req.Host = tt.host
			req.URL.Scheme = tt.scheme
			req.URL.Host = tt.host
			canonical, err := canonicalRequest(req, sha256Hex(body), []string{"content-type", "host", "x-content-sha256", "x-date"})
			require.NoError(t, err)
			parts := strings.Split(canonical, "\n")
			require.Greater(t, len(parts), 4)
			require.Equal(t, "host:"+tt.want, parts[4])
		})
	}
}

const officialArkCanonicalQuery = "Action=CreateAsset&Version=2024-01-01&dup=space%20value&dup=a%2Bb&dup=~&dup=A&encoded%20key=x%2Fy&plus=a%20b&z=last"
const legacyRawPlusArkAuthorization = "HMAC-SHA256 Credential=FAKEAK0000ARK00INDEPENDENT0000001/20260102/cn-beijing/ark/request, SignedHeaders=content-type;host;x-content-sha256;x-custom;x-date, Signature=b52d2d6477160bec28cd374e16c16f0ea3aa60f40530adff4dece4e264775a66"

func TestIndependentArkQueryMatchesOfficialSDK(t *testing.T) {
	fixture := loadSigningFixture(t, "../../tests/fixtures/volcassets/ark/signing-request.json")
	req, body := fixtureRequest(t, fixture, 0)
	canonical, err := canonicalRequest(req, sha256Hex(body), []string{"content-type", "host", "x-content-sha256", "x-custom", "x-date"})
	require.NoError(t, err)
	parts := strings.Split(canonical, "\n")
	require.Greater(t, len(parts), 2)
	require.Equal(t, officialArkCanonicalQuery, parts[2])
	require.NotContains(t, parts[2], "plus=a%2Bb")
}

func TestIndependentArkRejectsLegacyRawPlusSignature(t *testing.T) {
	fixture := loadSigningFixture(t, "../../tests/fixtures/volcassets/ark/signing-request.json")
	req, body := fixtureRequest(t, fixture, 0)
	auth, err := ParseAuthorization(legacyRawPlusArkAuthorization)
	require.NoError(t, err)
	require.Error(t, VerifyRequest(req, body, auth, fixture.FakeCredentials.SecretKey,
		verifyConfigForFixture(fixture, fixtureNow(t, req))))
}

func signConfigForFixture(fixture signingFixture, now time.Time) SignConfig {
	return SignConfig{
		AccessKey: fixture.FakeCredentials.AccessKey,
		SecretKey: fixture.FakeCredentials.SecretKey,
		Region:    fixture.Region,
		Service:   fixture.Service,
		Version:   fixture.Version,
		Now:       now,
	}
}

func verifyConfigForFixture(fixture signingFixture, now time.Time) VerifyConfig {
	return VerifyConfig{AccessKey: fixture.FakeCredentials.AccessKey, Region: fixture.Region, Service: fixture.Service, Version: fixture.Version, Now: now}
}

func resignForContractTest(req *http.Request, body []byte, auth *Authorization, secretKey string) {
	bodyHash := sha256Hex(body)
	canonical, _ := canonicalRequest(req, bodyHash, auth.SignedHeaders)
	xDate := req.Header.Get("X-Date")
	scope := auth.Scope.Date + "/" + auth.Scope.Region + "/" + auth.Scope.Service + "/request"
	stringToSign := "HMAC-SHA256\n" + xDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	signature := signVolc([]byte(secretKey), auth.Scope.Date, auth.Scope.Region, auth.Scope.Service, stringToSign)
	auth.Signature = fmt.Sprintf("%x", signature)
	req.Header.Set("Authorization", fmt.Sprintf("HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%x",
		auth.AccessKey, scope, strings.Join(auth.SignedHeaders, ";"), signature))
}

func TestVerifyRejectsTamperingAndWrongExplicitConfig(t *testing.T) {
	fixture := loadSigningFixture(t, "../../tests/fixtures/volcassets/dramart/signing-requests.json")
	tests := []struct {
		name   string
		mutate func(req *http.Request, body *[]byte, auth *Authorization, secret *string, cfg *VerifyConfig)
	}{
		{name: "wrong secret", mutate: func(_ *http.Request, _ *[]byte, _ *Authorization, secret *string, _ *VerifyConfig) {
			*secret += "wrong"
		}},
		{name: "wrong access key", mutate: func(_ *http.Request, _ *[]byte, auth *Authorization, _ *string, _ *VerifyConfig) {
			auth.AccessKey = "AKLT_WRONG"
		}},
		{name: "body", mutate: func(_ *http.Request, body *[]byte, _ *Authorization, _ *string, _ *VerifyConfig) { (*body)[1] ^= 1 }},
		{name: "query", mutate: func(req *http.Request, _ *[]byte, _ *Authorization, _ *string, _ *VerifyConfig) {
			req.URL.RawQuery += "&Other=1"
		}},
		{name: "host", mutate: func(req *http.Request, _ *[]byte, _ *Authorization, _ *string, _ *VerifyConfig) {
			req.Host = "attacker.invalid"
		}},
		{name: "region config", mutate: func(_ *http.Request, _ *[]byte, _ *Authorization, _ *string, cfg *VerifyConfig) {
			cfg.Region = "cn-shanghai"
		}},
		{name: "service config", mutate: func(_ *http.Request, _ *[]byte, _ *Authorization, _ *string, cfg *VerifyConfig) { cfg.Service = "ark" }},
		{name: "version config", mutate: func(_ *http.Request, _ *[]byte, _ *Authorization, _ *string, cfg *VerifyConfig) {
			cfg.Version = "1999-01-01"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, body := fixtureRequest(t, fixture, 0)
			auth, err := ParseAuthorization(fixture.Cases[0].Expected.Authorization)
			require.NoError(t, err)
			secret := fixture.FakeCredentials.SecretKey
			cfg := verifyConfigForFixture(fixture, fixtureNow(t, req))
			originalBody := append([]byte(nil), body...)
			originalQuery, originalHost := req.URL.RawQuery, req.Host
			originalAccessKey := auth.AccessKey
			tt.mutate(req, &body, &auth, &secret, &cfg)
			switch tt.name {
			case "wrong access key":
				require.NotEqual(t, originalAccessKey, auth.AccessKey)
			case "body":
				require.NotEqual(t, originalBody, body)
			case "query":
				require.NotEqual(t, originalQuery, req.URL.RawQuery)
			case "host":
				require.NotEqual(t, originalHost, req.Host)
			}
			require.Error(t, VerifyRequest(req, body, auth, secret, cfg))
		})
	}
}

func TestVerifyEnforcesSignedRequestContract(t *testing.T) {
	fixture := loadSigningFixture(t, "../../tests/fixtures/volcassets/dramart/signing-requests.json")
	tests := []struct {
		name   string
		mutate func(req *http.Request, body []byte, auth *Authorization, cfg *VerifyConfig)
	}{
		{name: "method", mutate: func(req *http.Request, _ []byte, _ *Authorization, _ *VerifyConfig) { req.Method = http.MethodGet }},
		{name: "non root path", mutate: func(req *http.Request, _ []byte, _ *Authorization, _ *VerifyConfig) { req.URL.Path = "/other" }},
		{name: "wrong query version", mutate: func(req *http.Request, _ []byte, _ *Authorization, _ *VerifyConfig) {
			req.URL.RawQuery = strings.Replace(req.URL.RawQuery, fixture.Version, "1999-01-01", 1)
		}},
		{name: "duplicate action", mutate: func(req *http.Request, _ []byte, _ *Authorization, _ *VerifyConfig) {
			req.URL.RawQuery += "&Action=Other"
		}},
		{name: "duplicate version", mutate: func(req *http.Request, _ []byte, _ *Authorization, _ *VerifyConfig) {
			req.URL.RawQuery += "&Version=" + fixture.Version
		}},
		{name: "body hash mismatch", mutate: func(req *http.Request, _ []byte, _ *Authorization, _ *VerifyConfig) {
			req.Header.Set("X-Content-Sha256", strings.Repeat("0", 64))
		}},
		{name: "credential date differs from x-date", mutate: func(_ *http.Request, _ []byte, auth *Authorization, _ *VerifyConfig) { auth.Scope.Date = "20260103" }},
		{name: "credential region differs from config", mutate: func(_ *http.Request, _ []byte, auth *Authorization, _ *VerifyConfig) {
			auth.Scope.Region = "cn-shanghai"
		}},
		{name: "credential service differs from config", mutate: func(_ *http.Request, _ []byte, auth *Authorization, _ *VerifyConfig) { auth.Scope.Service = "ark" }},
		{name: "malformed x-date", mutate: func(req *http.Request, _ []byte, _ *Authorization, _ *VerifyConfig) {
			req.Header.Set("X-Date", "not-a-date")
		}},
		{name: "expired", mutate: func(_ *http.Request, _ []byte, _ *Authorization, cfg *VerifyConfig) {
			cfg.Now = cfg.Now.Add(5*time.Minute + time.Second)
		}},
		{name: "future", mutate: func(_ *http.Request, _ []byte, _ *Authorization, cfg *VerifyConfig) {
			cfg.Now = cfg.Now.Add(-5*time.Minute - time.Second)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, body := fixtureRequest(t, fixture, 0)
			now := fixtureNow(t, req)
			cfg := verifyConfigForFixture(fixture, now)
			require.NoError(t, SignRequest(req, body, signConfigForFixture(fixture, now)))
			auth, err := ParseAuthorization(req.Header.Get("Authorization"))
			require.NoError(t, err)
			tt.mutate(req, body, &auth, &cfg)
			resignForContractTest(req, body, &auth, fixture.FakeCredentials.SecretKey)
			require.Error(t, VerifyRequest(req, body, auth, fixture.FakeCredentials.SecretKey, cfg))
		})
	}
}

func TestVerifyRejectsReservedSignedHeaders(t *testing.T) {
	fixture := loadSigningFixture(t, "../../tests/fixtures/volcassets/dramart/signing-requests.json")
	for _, reserved := range []string{"authorization", "content-length"} {
		t.Run(reserved, func(t *testing.T) {
			req, body := fixtureRequest(t, fixture, 0)
			now := fixtureNow(t, req)
			require.NoError(t, SignRequest(req, body, signConfigForFixture(fixture, now)))
			auth, err := ParseAuthorization(req.Header.Get("Authorization"))
			require.NoError(t, err)
			if reserved == "authorization" {
				auth.SignedHeaders = []string{"authorization", "content-type", "host", "x-content-sha256", "x-date"}
			} else {
				req.Header.Set("Content-Length", "999")
				auth.SignedHeaders = []string{"content-length", "content-type", "host", "x-content-sha256", "x-date"}
			}
			resignForContractTest(req, body, &auth, fixture.FakeCredentials.SecretKey)
			require.ErrorContains(t, VerifyRequest(req, body, auth, fixture.FakeCredentials.SecretKey,
				verifyConfigForFixture(fixture, now)), "signed header \""+reserved+"\" is not allowed")
		})
	}
}

func TestVerifyParseAuthorizationRejectsMalformed(t *testing.T) {
	validCredential := "Credential=AKLTFAKE/20260102/cn-beijing/dramart/request"
	validHeaders := "SignedHeaders=content-type;host;x-content-sha256;x-date"
	validSignature := "Signature=51c8c07470592f0caf2d3eb930172a4d013e8477c75735a614ef5ceae0b675d2"
	tests := []string{
		"",
		"AWS4-HMAC-SHA256 " + validCredential + ", " + validHeaders + ", " + validSignature,
		"HMAC-SHA256 AKLTFAKE/20260102/cn-beijing/dramart/request, " + validHeaders + ", " + validSignature,
		"HMAC-SHA256 " + validCredential + ", content-type;host;x-content-sha256;x-date, " + validSignature,
		"HMAC-SHA256 " + validCredential + ", " + validHeaders + ", 51c8c07470592f0caf2d3eb930172a4d013e8477c75735a614ef5ceae0b675d2",
		"HMAC-SHA256 Credential=/20260102/cn-beijing/dramart/request, " + validHeaders + ", " + validSignature,
		"HMAC-SHA256 Credential=AKLTFAKE//cn-beijing/dramart/request, " + validHeaders + ", " + validSignature,
		"HMAC-SHA256 Credential=AKLTFAKE/20260102//dramart/request, " + validHeaders + ", " + validSignature,
		"HMAC-SHA256 Credential=AKLTFAKE/20260102/cn-beijing//request, " + validHeaders + ", " + validSignature,
		"HMAC-SHA256 Credential=AKLTFAKE/20260102/cn-beijing/dramart/other, " + validHeaders + ", " + validSignature,
		"HMAC-SHA256 " + validCredential + ", SignedHeaders=, " + validSignature,
		"HMAC-SHA256 " + validCredential + ", SignedHeaders=content-type;host;host;x-content-sha256;x-date, " + validSignature,
		"HMAC-SHA256 " + validCredential + ", SignedHeaders=content-type;Host;x-content-sha256;x-date, " + validSignature,
		"HMAC-SHA256 " + validCredential + ", SignedHeaders=host;content-type;x-content-sha256;x-date, " + validSignature,
		"HMAC-SHA256 " + validCredential + ", " + validHeaders + ", Signature=",
		"HMAC-SHA256 " + validCredential + ", " + validHeaders + ", Signature=not-hex",
	}
	for _, value := range tests {
		t.Run(value, func(t *testing.T) {
			auth, err := ParseAuthorization(value)
			require.Error(t, err)
			require.Equal(t, Authorization{}, auth)
		})
	}
}

func TestVerifyParseAuthorization(t *testing.T) {
	auth, err := ParseAuthorization("HMAC-SHA256 Credential=AKLTFAKE/20260102/cn-beijing/dramart/request, SignedHeaders=content-type;host;x-content-sha256;x-date, Signature=51c8c07470592f0caf2d3eb930172a4d013e8477c75735a614ef5ceae0b675d2")
	require.NoError(t, err)
	require.Equal(t, "AKLTFAKE", auth.AccessKey)
	require.Equal(t, CredentialScope{Date: "20260102", Region: "cn-beijing", Service: "dramart"}, auth.Scope)
	require.Equal(t, []string{"content-type", "host", "x-content-sha256", "x-date"}, auth.SignedHeaders)
	require.Equal(t, "51c8c07470592f0caf2d3eb930172a4d013e8477c75735a614ef5ceae0b675d2", auth.Signature)
}
