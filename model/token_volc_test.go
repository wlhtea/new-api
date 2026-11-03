package model

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

type tokenVolcCallResult struct {
	token *Token
	err   error
}

func setupTokenVolcConcurrencyTest(t *testing.T) (*gorm.DB, *Token) {
	t.Helper()
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(16)

	previousDB := DB
	DB = db
	t.Cleanup(func() {
		DB = previousDB
		_ = sqlDB.Close()
	})
	require.NoError(t, db.AutoMigrate(&Token{}))
	token := &Token{UserId: 1, Key: "volc-concurrency-ordinary-key", Status: 1, ExpiredTime: -1}
	require.NoError(t, db.Create(token).Error)
	return db, token
}

func blockFirstTokenVolcUpdateAfterCommit(t *testing.T, db *gorm.DB) (<-chan struct{}, func()) {
	t.Helper()
	committed := make(chan struct{})
	release := make(chan struct{})
	var updates atomic.Int32
	var releaseOnce sync.Once
	releaseFirst := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseFirst)

	callbackName := "test:block-first-token-volc-update"
	require.NoError(t, db.Callback().Update().After("gorm:commit_or_rollback_transaction").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table != "tokens" || tx.Error != nil || tx.RowsAffected != 1 {
			return
		}
		if updates.Add(1) == 1 {
			close(committed)
			<-release
		}
	}))
	return committed, releaseFirst
}

func blockFirstTokenVolcQuery(t *testing.T, db *gorm.DB) (<-chan struct{}, func()) {
	t.Helper()
	queried := make(chan struct{})
	release := make(chan struct{})
	var queries atomic.Int32
	var releaseOnce sync.Once
	releaseFirst := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseFirst)

	callbackName := "test:block-first-token-volc-query"
	require.NoError(t, db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table != "tokens" || tx.Error != nil {
			return
		}
		if queries.Add(1) == 1 {
			close(queried)
			<-release
		}
	}))
	return queried, releaseFirst
}

func waitForTokenVolcSignal(t *testing.T, signal <-chan struct{}, description string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", description)
	}
}

func waitForTokenVolcCall(t *testing.T, result <-chan tokenVolcCallResult) tokenVolcCallResult {
	t.Helper()
	select {
	case call := <-result:
		return call
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for Volc credential call")
		return tokenVolcCallResult{}
	}
}

func requireCurrentTokenVolcCredentials(t *testing.T, db *gorm.DB, tokenID int, calls ...tokenVolcCallResult) *Token {
	t.Helper()
	for _, call := range calls {
		require.NoError(t, call.err)
		require.NotNil(t, call.token)
	}
	current := &Token{}
	require.NoError(t, db.First(current, tokenID).Error)
	require.True(t, completeVolcCredentials(current))
	for _, call := range calls {
		require.True(t, completeVolcCredentials(call.token))
		assert.Equal(t, *current.VolcAccessKey, *call.token.VolcAccessKey)
		assert.Equal(t, *current.VolcSecretKey, *call.token.VolcSecretKey)
	}
	return current
}

func TestTokenVolcConcurrentRegenerateReturnsCurrentCredentials(t *testing.T) {
	db, token := setupTokenVolcConcurrencyTest(t)
	initialAccessKey := "NAK_before_concurrent_regenerate"
	initialSecretKey := "before-concurrent-regenerate-secret"
	require.NoError(t, db.Model(&Token{}).Where("id = ?", token.Id).Updates(map[string]any{
		"volc_access_key": initialAccessKey,
		"volc_secret_key": initialSecretKey,
	}).Error)
	firstCommitted, releaseFirst := blockFirstTokenVolcUpdateAfterCommit(t, db)

	firstResult := make(chan tokenVolcCallResult, 1)
	go func() {
		rotated, err := RegenerateTokenVolcCredentials(token.Id, token.UserId)
		firstResult <- tokenVolcCallResult{token: rotated, err: err}
	}()
	waitForTokenVolcSignal(t, firstCommitted, "first rotation commit")

	second, secondErr := RegenerateTokenVolcCredentials(token.Id, token.UserId)
	releaseFirst()
	first := waitForTokenVolcCall(t, firstResult)
	current := requireCurrentTokenVolcCredentials(t, db, token.Id,
		first, tokenVolcCallResult{token: second, err: secondErr})
	assert.NotEqual(t, initialAccessKey, *current.VolcAccessKey)
	assert.NotEqual(t, initialSecretKey, *current.VolcSecretKey)
	_, err := GetTokenByVolcAccessKey(initialAccessKey)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound, "the old virtual AK must stop resolving immediately")
}

func TestTokenVolcIssueConcurrentRegenerateReturnsCurrentCredentials(t *testing.T) {
	db, token := setupTokenVolcConcurrencyTest(t)
	firstCommitted, releaseFirst := blockFirstTokenVolcUpdateAfterCommit(t, db)

	issueResult := make(chan tokenVolcCallResult, 1)
	go func() {
		issued, err := GetOrCreateTokenVolcCredentials(token.Id, token.UserId)
		issueResult <- tokenVolcCallResult{token: issued, err: err}
	}()
	waitForTokenVolcSignal(t, firstCommitted, "legacy credential issue commit")

	rotated, rotateErr := RegenerateTokenVolcCredentials(token.Id, token.UserId)
	releaseFirst()
	issued := waitForTokenVolcCall(t, issueResult)
	requireCurrentTokenVolcCredentials(t, db, token.Id,
		issued, tokenVolcCallResult{token: rotated, err: rotateErr})
}

func TestTokenVolcReadConcurrentRegenerateReturnsCurrentCredentials(t *testing.T) {
	db, token := setupTokenVolcConcurrencyTest(t)
	initialAccessKey := "NAK_before_read_regenerate"
	initialSecretKey := "before-read-regenerate-secret"
	require.NoError(t, db.Model(&Token{}).Where("id = ?", token.Id).Updates(map[string]any{
		"volc_access_key": initialAccessKey,
		"volc_secret_key": initialSecretKey,
	}).Error)
	firstQueried, releaseFirst := blockFirstTokenVolcQuery(t, db)

	readResult := make(chan tokenVolcCallResult, 1)
	go func() {
		read, err := GetOrCreateTokenVolcCredentials(token.Id, token.UserId)
		readResult <- tokenVolcCallResult{token: read, err: err}
	}()
	waitForTokenVolcSignal(t, firstQueried, "credential read")

	rotated, rotateErr := RegenerateTokenVolcCredentials(token.Id, token.UserId)
	releaseFirst()
	read := waitForTokenVolcCall(t, readResult)
	current := requireCurrentTokenVolcCredentials(t, db, token.Id,
		read, tokenVolcCallResult{token: rotated, err: rotateErr})
	assert.NotEqual(t, initialAccessKey, *current.VolcAccessKey)
	_, err := GetTokenByVolcAccessKey(initialAccessKey)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound, "the old virtual AK must stop resolving immediately")
}
