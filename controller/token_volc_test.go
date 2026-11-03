package controller

import (
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTokenVolcAddGeneratesCredentialsWithoutChangingResponse(t *testing.T) {
	db := setupTokenControllerTestDB(t)
	accessKeys := map[string]bool{}
	secretKeys := map[string]bool{}
	for _, name := range []string{"volc-create-one", "volc-create-two"} {
		body := map[string]any{"name": name, "expired_time": -1, "unlimited_quota": true}
		ctx, recorder := newAuthenticatedContext(t, http.MethodPost, "/api/token/", body, 1)
		AddToken(ctx)

		require.Equal(t, http.StatusOK, recorder.Code)
		assert.JSONEq(t, `{"success":true,"message":""}`, recorder.Body.String(), "AddToken response contract must stay unchanged")
		var stored struct {
			Key           string
			VolcAccessKey sql.NullString
			VolcSecretKey sql.NullString
		}
		require.NoError(t, db.Raw("SELECT key, volc_access_key, volc_secret_key FROM tokens WHERE name = ?", name).Scan(&stored).Error)
		require.NotEmpty(t, stored.Key)
		require.True(t, stored.VolcAccessKey.Valid, "new token has no virtual AK")
		require.True(t, stored.VolcSecretKey.Valid, "new token has no virtual SK")
		assert.True(t, strings.HasPrefix(stored.VolcAccessKey.String, "NAK_"), stored.VolcAccessKey.String)
		assert.False(t, strings.HasPrefix(stored.VolcAccessKey.String, "AKLT"), "virtual AK must be distinguishable from a real upstream AK")
		assert.GreaterOrEqual(t, len(stored.VolcAccessKey.String), 32)
		assert.GreaterOrEqual(t, len(stored.VolcSecretKey.String), 43, "SK must encode at least 256 bits")
		accessKeys[stored.VolcAccessKey.String] = true
		secretKeys[stored.VolcSecretKey.String] = true
	}
	assert.Len(t, accessKeys, 2)
	assert.Len(t, secretKeys, 2)
}

func TestTokenVolcOrdinaryResponsesHideCredentials(t *testing.T) {
	db := setupTokenControllerTestDB(t)
	t.Setenv("LOG_SQL_DSN", "")
	require.NoError(t, model.InitLogDB(), "initialize production key-column quoting")
	token := seedToken(t, db, 1, "ordinary-volc-response", "ordinary-response-key")
	accessKey := "NAK_ordinary_response_full_access_key"
	secretKey := "ordinary-response-full-secret-key"
	require.NoError(t, db.Exec("UPDATE tokens SET volc_access_key = ?, volc_secret_key = ? WHERE id = ?", accessKey, secretKey, token.Id).Error)

	tests := []struct {
		name    string
		method  string
		target  string
		body    any
		params  gin.Params
		handler func(*gin.Context)
	}{
		{name: "list", method: http.MethodGet, target: "/api/token/?p=1&size=10", handler: GetAllTokens},
		{name: "search", method: http.MethodGet, target: "/api/token/search?keyword=ordinary-volc-response&p=1&size=10", handler: SearchTokens},
		{name: "detail", method: http.MethodGet, target: "/api/token/" + strconv.Itoa(token.Id), params: gin.Params{{Key: "id", Value: strconv.Itoa(token.Id)}}, handler: GetToken},
		{name: "batch keys", method: http.MethodPost, target: "/api/token/batch/keys", body: map[string]any{"ids": []int{token.Id}}, handler: GetTokenKeysBatch},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx, recorder := newAuthenticatedContext(t, test.method, test.target, test.body, 1)
			ctx.Params = test.params
			test.handler(ctx)
			response := decodeAPIResponse(t, recorder)
			require.True(t, response.Success, response.Message)
			assert.NotContains(t, recorder.Body.String(), accessKey)
			assert.NotContains(t, recorder.Body.String(), secretKey)
			assert.NotContains(t, recorder.Body.String(), "volc_access_key")
			assert.NotContains(t, recorder.Body.String(), "volc_secret_key")
		})
	}

	var stored model.Token
	require.NoError(t, db.First(&stored, token.Id).Error)
	stored.Clean()
	encoded, err := common.Marshal(stored)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), accessKey)
	assert.NotContains(t, string(encoded), secretKey)
}
