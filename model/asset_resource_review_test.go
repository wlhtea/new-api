package model

import (
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openAssetResourceMockDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock) {
	t.Helper()
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	db, err := gorm.Open(mysql.New(mysql.Config{
		Conn:                      sqlDB,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{DisableAutomaticPing: true, Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	return db, mock
}

func expectAssetResourceRow(mock sqlmock.Sqlmock, resource *AssetResource) {
	rows := sqlmock.NewRows([]string{
		"id", "user_id", "creator_token_id", "channel_id", "backend_id", "project_name",
		"resource_type", "resource_id", "group_id", "created_at", "updated_at",
	}).AddRow(
		resource.ID, resource.UserID, resource.CreatorTokenID, resource.ChannelID,
		resource.BackendID, resource.ProjectName, resource.ResourceType, resource.ResourceID,
		resource.GroupID, resource.CreatedAt, resource.UpdatedAt,
	)
	mock.ExpectQuery("SELECT").WillReturnRows(rows)
}

func TestAssetResourceAuthorizationRejectsCollationMatches(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*AssetResourceAccess)
	}{
		{name: "backend case", mutate: func(a *AssetResourceAccess) { a.BackendID = "BACKEND-A" }},
		{name: "backend accent", mutate: func(a *AssetResourceAccess) { a.BackendID = "backend-á" }},
		{name: "project trailing space", mutate: func(a *AssetResourceAccess) { a.ProjectName = "project-a " }},
		{name: "resource case", mutate: func(a *AssetResourceAccess) { a.ResourceID = "GROUP-1" }},
		{name: "resource accent", mutate: func(a *AssetResourceAccess) { a.ResourceID = "group-á" }},
		{name: "resource trailing space", mutate: func(a *AssetResourceAccess) { a.ResourceID = "group-1 " }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock := openAssetResourceMockDB(t)
			stored := validAssetGroup()
			stored.ID = 1
			stored.CreatedAt = 1
			stored.UpdatedAt = 1
			expectAssetResourceRow(mock, stored)
			access := accessForAssetResource(stored)
			tt.mutate(&access)

			got, err := AuthorizeAssetResourceWithTx(db, access)
			require.ErrorIs(t, err, ErrAssetResourceNotFound)
			require.Nil(t, got)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestAssetResourceCreateResolutionRejectsCollationMatches(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*AssetCreateScope)
	}{
		{name: "backend case", mutate: func(s *AssetCreateScope) { s.BackendID = "BACKEND-A" }},
		{name: "backend accent", mutate: func(s *AssetCreateScope) { s.BackendID = "backend-á" }},
		{name: "project trailing space", mutate: func(s *AssetCreateScope) { s.ProjectName = "project-a " }},
		{name: "group case", mutate: func(s *AssetCreateScope) { s.GroupID = "GROUP-1" }},
		{name: "group accent", mutate: func(s *AssetCreateScope) { s.GroupID = "group-á" }},
		{name: "group trailing space", mutate: func(s *AssetCreateScope) { s.GroupID = "group-1 " }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock := openAssetResourceMockDB(t)
			stored := validAssetGroup()
			stored.ID = 1
			stored.CreatedAt = 1
			stored.UpdatedAt = 1
			expectAssetResourceRow(mock, stored)
			scope := AssetCreateScope{
				UserID:      stored.UserID,
				ChannelID:   stored.ChannelID,
				BackendID:   stored.BackendID,
				ProjectName: stored.ProjectName,
				GroupID:     stored.ResourceID,
			}
			tt.mutate(&scope)

			channelID, err := ResolveAssetCreateChannelWithTx(db, scope)
			require.ErrorIs(t, err, ErrAssetResourceNotFound)
			require.Zero(t, channelID)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestAssetResourceRecordReadsBackNewInsert(t *testing.T) {
	db := openAssetResourceTestDB(t)
	queryCount := 0
	require.NoError(t, db.Callback().Query().After("gorm:query").Register(
		"test:count_record_readback",
		func(tx *gorm.DB) {
			if tx.Statement.Table == "asset_resources" {
				queryCount++
			}
		},
	))

	resource := validAssetGroup()
	require.NoError(t, RecordAssetResourceWithTx(db, resource))
	require.Equal(t, 1, queryCount, "a successful insert must be confirmed by reading its identity")
}

func TestAssetResourceRecordChecksConflictWhenNoOpReportsFoundRow(t *testing.T) {
	db := openAssetResourceTestDB(t)
	original := validAssetGroup()
	require.NoError(t, RecordAssetResourceWithTx(db, original))
	require.NoError(t, db.Callback().Create().After("gorm:create").Register(
		"test:client_found_rows",
		func(tx *gorm.DB) {
			if tx.Statement.Table == "asset_resources" && tx.RowsAffected == 0 {
				tx.RowsAffected = 1
			}
		},
	))

	challenger := validAssetGroup()
	challenger.UserID = 2
	challenger.CreatorTokenID = 21
	require.ErrorIs(t, RecordAssetResourceWithTx(db, challenger), ErrAssetResourceConflict)

	var stored AssetResource
	require.NoError(t, db.First(&stored, original.ID).Error)
	require.Equal(t, original.UserID, stored.UserID)
	require.Equal(t, original.CreatorTokenID, stored.CreatorTokenID)
}

func TestAssetResourceListBatchLoadsParentGroups(t *testing.T) {
	db := openAssetResourceTestDB(t)
	assetIDs := make([]string, 0, 2)
	for i, groupID := range []string{"group-1", "group-2"} {
		group := validAssetGroup()
		group.CreatorTokenID = 11 + i
		group.ResourceID = groupID
		require.NoError(t, RecordAssetResourceWithTx(db, group))
		asset := validAssetGroup()
		asset.CreatorTokenID = 11 + i
		asset.ResourceType = AssetResourceTypeAsset
		asset.ResourceID = "asset-" + groupID
		asset.GroupID = group.ResourceID
		require.NoError(t, RecordAssetResourceWithTx(db, asset))
		assetIDs = append(assetIDs, asset.ResourceID)
	}

	queryCount := 0
	require.NoError(t, db.Callback().Query().After("gorm:query").Register(
		"test:count_list_queries",
		func(tx *gorm.DB) {
			if tx.Statement.Table == "asset_resources" {
				queryCount++
			}
		},
	))
	owned, err := FilterOwnedAssetResourceIDsWithTx(
		db,
		listScopeForAssetResource(validAssetGroup()),
		nil,
		assetIDs,
	)
	require.NoError(t, err)
	require.Equal(t, assetIDs, owned.AssetIDs)
	require.Equal(t, 2, queryCount, "one asset query and one batched parent-group query are required")
}

func TestAssetResourceListRejectsOversizedInput(t *testing.T) {
	db := openAssetResourceTestDB(t)
	scope := listScopeForAssetResource(validAssetGroup())
	atLimit := make([]string, 1000)
	for i := range atLimit {
		atLimit[i] = "group-1"
	}
	owned, err := FilterOwnedAssetResourceIDsWithTx(db, scope, atLimit, nil)
	require.NoError(t, err)
	require.Empty(t, owned.GroupIDs)
	require.Empty(t, owned.AssetIDs)

	tests := []struct {
		name     string
		groupIDs []string
		assetIDs []string
	}{
		{name: "groups over limit", groupIDs: append(atLimit, "group-1")},
		{name: "assets over limit", assetIDs: append(atLimit, "asset-1")},
		{name: "combined over limit", groupIDs: atLimit[:501], assetIDs: atLimit[:500]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			owned, err := FilterOwnedAssetResourceIDsWithTx(db, scope, tt.groupIDs, tt.assetIDs)
			require.ErrorIs(t, err, ErrAssetResourceInvalid)
			require.NotNil(t, owned.GroupIDs)
			require.NotNil(t, owned.AssetIDs)
			require.Empty(t, owned.GroupIDs)
			require.Empty(t, owned.AssetIDs)
		})
	}
}

func TestAssetResourceListScopesAssetsToRequestedGroup(t *testing.T) {
	db := openAssetResourceTestDB(t)
	firstGroup := validAssetGroup()
	require.NoError(t, RecordAssetResourceWithTx(db, firstGroup))
	firstAsset := validAssetGroup()
	firstAsset.ResourceType = AssetResourceTypeAsset
	firstAsset.ResourceID = "asset-1"
	firstAsset.GroupID = firstGroup.ResourceID
	require.NoError(t, RecordAssetResourceWithTx(db, firstAsset))

	secondGroup := validAssetGroup()
	secondGroup.CreatorTokenID = 12
	secondGroup.ResourceID = "group-2"
	require.NoError(t, RecordAssetResourceWithTx(db, secondGroup))
	secondAsset := validAssetGroup()
	secondAsset.CreatorTokenID = 12
	secondAsset.ResourceType = AssetResourceTypeAsset
	secondAsset.ResourceID = "asset-2"
	secondAsset.GroupID = secondGroup.ResourceID
	require.NoError(t, RecordAssetResourceWithTx(db, secondAsset))

	scope := listScopeForAssetResource(firstGroup)
	scope.GroupID = firstGroup.ResourceID
	owned, err := FilterOwnedAssetResourceIDsWithTx(
		db,
		scope,
		nil,
		[]string{firstAsset.ResourceID, secondAsset.ResourceID},
	)
	require.NoError(t, err)
	require.Empty(t, owned.GroupIDs)
	require.Equal(t, []string{firstAsset.ResourceID}, owned.AssetIDs)
}

func TestAssetResourceListRequiresExactScope(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*AssetResource)
	}{
		{name: "channel", mutate: func(r *AssetResource) { r.ChannelID = 102 }},
		{name: "backend", mutate: func(r *AssetResource) { r.BackendID = "backend-b" }},
		{name: "project", mutate: func(r *AssetResource) { r.ProjectName = "project-b" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := openAssetResourceTestDB(t)
			group := validAssetGroup()
			require.NoError(t, RecordAssetResourceWithTx(db, group))
			asset := validAssetGroup()
			asset.ResourceType = AssetResourceTypeAsset
			asset.ResourceID = "asset-1"
			asset.GroupID = group.ResourceID
			require.NoError(t, RecordAssetResourceWithTx(db, asset))

			foreignGroup := validAssetGroup()
			foreignGroup.CreatorTokenID = 12
			foreignGroup.ResourceID = "foreign-group"
			tt.mutate(foreignGroup)
			require.NoError(t, RecordAssetResourceWithTx(db, foreignGroup))
			foreignAsset := validAssetGroup()
			foreignAsset.CreatorTokenID = 12
			foreignAsset.ResourceType = AssetResourceTypeAsset
			foreignAsset.ResourceID = "foreign-asset"
			foreignAsset.GroupID = foreignGroup.ResourceID
			tt.mutate(foreignAsset)
			require.NoError(t, RecordAssetResourceWithTx(db, foreignAsset))

			owned, err := FilterOwnedAssetResourceIDsWithTx(
				db,
				listScopeForAssetResource(group),
				[]string{group.ResourceID, foreignGroup.ResourceID},
				[]string{asset.ResourceID, foreignAsset.ResourceID},
			)
			require.NoError(t, err)
			require.Equal(t, []string{group.ResourceID}, owned.GroupIDs)
			require.Equal(t, []string{asset.ResourceID}, owned.AssetIDs)
		})
	}
}
