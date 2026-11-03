package volcasset

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSignRejectsInvalidRequestContract(t *testing.T) {
	fixture := loadSigningFixture(t, "../../tests/fixtures/volcassets/dramart/signing-requests.json")
	tests := []struct {
		name   string
		mutate func(req *http.Request, cfg *SignConfig)
	}{
		{name: "method", mutate: func(req *http.Request, _ *SignConfig) { req.Method = http.MethodGet }},
		{name: "non root path", mutate: func(req *http.Request, _ *SignConfig) { req.URL.Path = "/other" }},
		{name: "missing host", mutate: func(req *http.Request, _ *SignConfig) { req.Host = "" }},
		{name: "wrong query version", mutate: func(req *http.Request, _ *SignConfig) { req.URL.RawQuery = "Action=ArkListAssets&Version=1999-01-01" }},
		{name: "duplicate action", mutate: func(req *http.Request, _ *SignConfig) { req.URL.RawQuery += "&Action=Other" }},
		{name: "invalid action query escape", mutate: func(req *http.Request, _ *SignConfig) { req.URL.RawQuery += "&Action=%zz" }},
		{name: "invalid other query escape", mutate: func(req *http.Request, _ *SignConfig) { req.URL.RawQuery += "&Other=%zz" }},
		{name: "invalid action query separator", mutate: func(req *http.Request, _ *SignConfig) { req.URL.RawQuery += "&Action=Other;opaque=1" }},
		{name: "duplicate version", mutate: func(req *http.Request, _ *SignConfig) { req.URL.RawQuery += "&Version=" + fixture.Version }},
		{name: "missing required signed header", mutate: func(_ *http.Request, cfg *SignConfig) {
			cfg.SignedHeaders = []string{"content-type", "x-content-sha256", "x-date"}
		}},
		{name: "duplicate signed header", mutate: func(_ *http.Request, cfg *SignConfig) {
			cfg.SignedHeaders = []string{"content-type", "host", "host", "x-content-sha256", "x-date"}
		}},
		{name: "unsorted signed headers", mutate: func(_ *http.Request, cfg *SignConfig) {
			cfg.SignedHeaders = []string{"host", "content-type", "x-content-sha256", "x-date"}
		}},
		{name: "uppercase signed header", mutate: func(_ *http.Request, cfg *SignConfig) {
			cfg.SignedHeaders = []string{"content-type", "Host", "x-content-sha256", "x-date"}
		}},
		{name: "missing additional header value", mutate: func(req *http.Request, cfg *SignConfig) {
			req.Header.Del("X-Custom")
			cfg.SignedHeaders = []string{"content-type", "host", "x-content-sha256", "x-custom", "x-date"}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, body := fixtureRequest(t, fixture, 0)
			cfg := signConfigForFixture(fixture, fixtureNow(t, req))
			tt.mutate(req, &cfg)
			require.Error(t, SignRequest(req, body, cfg))
		})
	}
}

func TestSignRejectsNilRequest(t *testing.T) {
	var err error
	require.NotPanics(t, func() {
		err = SignRequest(nil, nil, SignConfig{})
	})
	require.Error(t, err)
}

func TestSignRejectsReservedSignedHeaders(t *testing.T) {
	fixture := loadSigningFixture(t, "../../tests/fixtures/volcassets/dramart/signing-requests.json")
	for _, reserved := range []string{"authorization", "content-length"} {
		t.Run(reserved, func(t *testing.T) {
			req, body := fixtureRequest(t, fixture, 0)
			cfg := signConfigForFixture(fixture, fixtureNow(t, req))
			req.Header.Set("Authorization", "stale")
			req.Header.Set("Content-Length", "999")
			cfg.SignedHeaders = []string{"content-type", "host", "x-content-sha256", "x-date"}
			if reserved == "authorization" {
				cfg.SignedHeaders = []string{"authorization", "content-type", "host", "x-content-sha256", "x-date"}
			} else {
				cfg.SignedHeaders = []string{"content-length", "content-type", "host", "x-content-sha256", "x-date"}
			}
			require.ErrorContains(t, SignRequest(req, body, cfg), "signed header \""+reserved+"\" is not allowed")
		})
	}
}

func TestSignFailureLeavesRequestUnchanged(t *testing.T) {
	fixture := loadSigningFixture(t, "../../tests/fixtures/volcassets/dramart/signing-requests.json")
	tests := []struct {
		name   string
		mutate func(req *http.Request, cfg *SignConfig)
	}{
		{name: "invalid method", mutate: func(req *http.Request, _ *SignConfig) { req.Method = http.MethodGet }},
		{name: "wrong version", mutate: func(req *http.Request, _ *SignConfig) {
			req.URL.RawQuery = "Action=ArkListAssets&Version=1999-01-01"
		}},
		{name: "reserved header", mutate: func(_ *http.Request, cfg *SignConfig) {
			cfg.SignedHeaders = []string{"authorization", "content-type", "host", "x-content-sha256", "x-date"}
		}},
		{name: "missing additional header", mutate: func(req *http.Request, cfg *SignConfig) {
			req.Header.Del("X-Custom")
			cfg.SignedHeaders = []string{"content-type", "host", "x-content-sha256", "x-custom", "x-date"}
		}},
		{name: "nil URL", mutate: func(req *http.Request, _ *SignConfig) { req.URL = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, body := fixtureRequest(t, fixture, 0)
			cfg := signConfigForFixture(fixture, fixtureNow(t, req))
			req.Header.Set("X-Date", "19990101T000000Z")
			req.Header.Set("X-Content-Sha256", "stale")
			req.Header.Set("Authorization", "stale")
			req.Header.Set("X-Custom", "  keep  ")
			tt.mutate(req, &cfg)
			originalHeader := req.Header.Clone()
			originalHost, originalMethod := req.Host, req.Method
			originalBody := append([]byte(nil), body...)
			var originalURL *url.URL
			if req.URL != nil {
				copy := *req.URL
				originalURL = &copy
			}
			require.Error(t, SignRequest(req, body, cfg))
			require.Equal(t, originalHeader, req.Header)
			require.Equal(t, originalHost, req.Host)
			require.Equal(t, originalMethod, req.Method)
			require.Equal(t, originalBody, body)
			if originalURL == nil {
				require.Nil(t, req.URL)
			} else {
				require.Equal(t, *originalURL, *req.URL)
			}
		})
	}
}

func TestSignIndependentArkReference(t *testing.T) {
	fixture := loadSigningFixture(t, "../../tests/fixtures/volcassets/ark/signing-request.json")
	req, body := fixtureRequest(t, fixture, 0)
	now := fixtureNow(t, req)
	req.Header.Set("X-Date", "19990101T000000Z")
	req.Header.Set("X-Content-Sha256", "stale")
	req.Header.Set("Authorization", "stale")
	cfg := signConfigForFixture(fixture, now)
	cfg.SignedHeaders = []string{"content-type", "host", "x-content-sha256", "x-custom", "x-date"}
	require.NoError(t, SignRequest(req, body, cfg))
	require.Equal(t, "20260102T030405Z", req.Header.Get("X-Date"))
	require.Equal(t, fixture.Cases[0].Request.Headers["x-content-sha256"], req.Header.Get("X-Content-Sha256"))
	require.Equal(t, fixture.Cases[0].Expected.Authorization, req.Header.Get("Authorization"))
}

func TestSignOfficialFixtures(t *testing.T) {
	fixture := loadSigningFixture(t, "../../tests/fixtures/volcassets/dramart/signing-requests.json")
	require.Len(t, fixture.Cases, 2)
	for i := range fixture.Cases {
		t.Run(fixture.Cases[i].Action, func(t *testing.T) {
			req, body := fixtureRequest(t, fixture, i)
			now := fixtureNow(t, req)
			req.URL.Host = "ignored-url-host.invalid"
			req.Header.Del("Authorization")
			req.Header.Set("X-Date", "19990101T000000Z")
			req.Header.Set("X-Content-Sha256", "stale")
			err := SignRequest(req, body, SignConfig{
				AccessKey: fixture.FakeCredentials.AccessKey,
				SecretKey: fixture.FakeCredentials.SecretKey,
				Region:    fixture.Region, Service: fixture.Service, Version: fixture.Version,
				Now: now,
			})
			require.NoError(t, err)
			require.Equal(t, fixture.Cases[i].Expected.Authorization, req.Header.Get("Authorization"))
			require.Equal(t, fixture.Cases[i].Request.Headers["x-content-sha256"], req.Header.Get("X-Content-Sha256"))
		})
	}
}
