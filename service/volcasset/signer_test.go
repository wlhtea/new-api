package volcasset

import (
	"net/http"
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
