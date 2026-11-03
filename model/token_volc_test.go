package model

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type legacyVolcToken struct {
	Id     int    `gorm:"primaryKey"`
	UserId int    `gorm:"index"`
	Key    string `gorm:"type:varchar(128);uniqueIndex"`
}

func (legacyVolcToken) TableName() string { return "tokens" }

func TestTokenVolcMigrationPreservesHistoricalNulls(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&legacyVolcToken{}))
	require.NoError(t, db.Create(&legacyVolcToken{UserId: 1, Key: "legacy-one"}).Error)
	require.NoError(t, db.Create(&legacyVolcToken{UserId: 2, Key: "legacy-two"}).Error)

	require.NoError(t, db.AutoMigrate(&Token{}))
	var columns []struct {
		Name string `gorm:"column:name"`
		Type string `gorm:"column:type"`
	}
	require.NoError(t, db.Raw("PRAGMA table_info(tokens)").Scan(&columns).Error)
	for _, column := range []struct {
		name     string
		wantType string
	}{
		{name: "volc_access_key", wantType: "varchar(128)"},
		{name: "volc_secret_key", wantType: "varchar(256)"},
	} {
		require.True(t, db.Migrator().HasColumn(&Token{}, column.name), column.name)
		found := false
		for _, actual := range columns {
			if actual.Name == column.name {
				found = true
				assert.True(t, strings.EqualFold(actual.Type, column.wantType), actual.Type)
			}
		}
		assert.True(t, found, column.name)
	}

	var historical []struct {
		VolcAccessKey *string
		VolcSecretKey *string
	}
	require.NoError(t, db.Raw("SELECT volc_access_key, volc_secret_key FROM tokens ORDER BY id").Scan(&historical).Error)
	require.Len(t, historical, 2)
	for _, row := range historical {
		assert.Nil(t, row.VolcAccessKey)
		assert.Nil(t, row.VolcSecretKey)
	}

	// The nullable unique column must not turn an upgrade of multiple historical
	// rows into a uniqueness conflict, and new legacy-style inserts stay valid.
	require.NoError(t, db.Create(&Token{UserId: 3, Key: "legacy-three"}).Error)
	require.NoError(t, db.Exec("UPDATE tokens SET volc_access_key = ?, volc_secret_key = ? WHERE id = 1", "NAK_duplicate", "secret-one").Error)
	assert.Error(t, db.Exec("UPDATE tokens SET volc_access_key = ?, volc_secret_key = ? WHERE id = 2", "NAK_duplicate", "secret-two").Error)
}

func TestTokenVolcCleanAndJSONHideCredentials(t *testing.T) {
	accessKey := "NAK_full_virtual_access_key"
	secretKey := "high-entropy-secret-that-must-stay-private"
	token := &Token{Key: "ordinary-api-key"}
	value := reflect.ValueOf(token).Elem()
	for name, credential := range map[string]string{"VolcAccessKey": accessKey, "VolcSecretKey": secretKey} {
		field := value.FieldByName(name)
		require.True(t, field.IsValid(), "Token.%s is missing", name)
		require.True(t, field.CanSet())
		field.Set(reflect.ValueOf(&credential))
	}

	encoded, err := json.Marshal(token)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), accessKey)
	assert.NotContains(t, string(encoded), secretKey)

	token.Clean()
	assert.Nil(t, value.FieldByName("VolcAccessKey").Interface())
	assert.Nil(t, value.FieldByName("VolcSecretKey").Interface())
	assert.Empty(t, token.Key)
}
