package model

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"

	"gorm.io/gorm"
)

// VolcAccessKeyPrefix distinguishes gateway-issued virtual credentials from
// real upstream Volcengine access keys, which use a different prefix.
const VolcAccessKeyPrefix = "NAK_"

// GenerateVolcCredentials returns a 192-bit virtual access key identifier and
// a 256-bit secret. Neither value is derived from the ordinary API token key.
func GenerateVolcCredentials() (accessKey string, secretKey string, err error) {
	accessKeyBytes := make([]byte, 24)
	if _, err = rand.Read(accessKeyBytes); err != nil {
		return "", "", fmt.Errorf("generate virtual access key: %w", err)
	}
	secretKeyBytes := make([]byte, 32)
	if _, err = rand.Read(secretKeyBytes); err != nil {
		return "", "", fmt.Errorf("generate virtual secret key: %w", err)
	}
	accessKey = VolcAccessKeyPrefix + base64.RawURLEncoding.EncodeToString(accessKeyBytes)
	secretKey = base64.RawURLEncoding.EncodeToString(secretKeyBytes)
	return accessKey, secretKey, nil
}

// GetTokenByVolcAccessKey resolves the virtual access key for HMAC authentication.
// Soft-deleted tokens remain excluded by GORM's normal Token query scope.
func GetTokenByVolcAccessKey(accessKey string) (*Token, error) {
	if accessKey == "" {
		return nil, gorm.ErrRecordNotFound
	}
	token := &Token{}
	if err := DB.Where("volc_access_key = ?", accessKey).First(token).Error; err != nil {
		return nil, err
	}
	return token, nil
}

func completeVolcCredentials(token *Token) bool {
	return token.VolcAccessKey != nil && *token.VolcAccessKey != "" &&
		token.VolcSecretKey != nil && *token.VolcSecretKey != ""
}

func getCurrentTokenVolcCredentials(id int, userID int) (*Token, error) {
	token, err := GetTokenByIds(id, userID)
	if err != nil {
		return nil, err
	}
	if !completeVolcCredentials(token) {
		return nil, errors.New("token has an incomplete Volc credential pair")
	}
	return token, nil
}

// GetOrCreateTokenVolcCredentials atomically fills a legacy token's NULL
// credential pair. A conditional single-row update lets only one concurrent
// caller win; all other callers return the committed winning pair.
func GetOrCreateTokenVolcCredentials(id int, userID int) (*Token, error) {
	token, err := GetTokenByIds(id, userID)
	if err != nil {
		return nil, err
	}
	if completeVolcCredentials(token) {
		return getCurrentTokenVolcCredentials(id, userID)
	}
	if token.VolcAccessKey != nil || token.VolcSecretKey != nil {
		return nil, errors.New("token has an incomplete Volc credential pair")
	}

	accessKey, secretKey, err := GenerateVolcCredentials()
	if err != nil {
		return nil, err
	}
	result := DB.Model(&Token{}).
		Where("id = ? AND user_id = ? AND volc_access_key IS NULL AND volc_secret_key IS NULL", id, userID).
		Updates(map[string]any{"volc_access_key": accessKey, "volc_secret_key": secretKey})
	if result.Error != nil {
		return nil, result.Error
	}
	return getCurrentTokenVolcCredentials(id, userID)
}

// RegenerateTokenVolcCredentials explicitly replaces both values in one
// owner-scoped update. The previous access key stops resolving at commit.
func RegenerateTokenVolcCredentials(id int, userID int) (*Token, error) {
	accessKey, secretKey, err := GenerateVolcCredentials()
	if err != nil {
		return nil, err
	}
	result := DB.Model(&Token{}).
		Where("id = ? AND user_id = ?", id, userID).
		Updates(map[string]any{"volc_access_key": accessKey, "volc_secret_key": secretKey})
	if result.Error != nil {
		return nil, result.Error
	}
	if result.RowsAffected == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	return getCurrentTokenVolcCredentials(id, userID)
}
