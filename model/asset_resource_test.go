package model

import (
	"context"
	"errors"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openAssetResourceTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/asset-resources.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(50)&_txlock=immediate"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&AssetResource{}))
	return db
}

func validAssetGroup() *AssetResource {
	return &AssetResource{
		UserID:         1,
		CreatorTokenID: 11,
		ChannelID:      101,
		BackendID:      "backend-a",
		ProjectName:    "project-a",
		ResourceType:   AssetResourceTypeGroup,
		ResourceID:     "group-1",
	}
}

func accessForAssetResource(resource *AssetResource) AssetResourceAccess {
	return AssetResourceAccess{
		UserID:       resource.UserID,
		ChannelID:    resource.ChannelID,
		BackendID:    resource.BackendID,
		ProjectName:  resource.ProjectName,
		ResourceType: resource.ResourceType,
		ResourceID:   resource.ResourceID,
	}
}

func listScopeForAssetResource(resource *AssetResource) AssetResourceListScope {
	return AssetResourceListScope{
		UserID:      resource.UserID,
		ChannelID:   resource.ChannelID,
		BackendID:   resource.BackendID,
		ProjectName: resource.ProjectName,
	}
}

func TestAssetResourceMigrationIsIdempotentAndUnique(t *testing.T) {
	db := openAssetResourceTestDB(t)
	require.NoError(t, db.AutoMigrate(&AssetResource{}))

	first := validAssetGroup()
	require.NoError(t, db.Create(first).Error)
	second := validAssetGroup()
	second.UserID = 2
	second.CreatorTokenID = 21
	require.Error(t, db.Create(second).Error, "channel+type+id must have one owner")
}

func TestAssetResourceRecordAndAuthorizeGroup(t *testing.T) {
	db := openAssetResourceTestDB(t)
	group := validAssetGroup()

	require.NoError(t, RecordAssetResourceWithTx(db, group))
	require.Positive(t, group.ID)
	require.Positive(t, group.CreatedAt)
	require.Positive(t, group.UpdatedAt)

	got, err := AuthorizeAssetResourceWithTx(db, accessForAssetResource(group))
	require.NoError(t, err)
	require.Equal(t, group.ID, got.ID)
	require.Equal(t, group.UserID, got.UserID)
}

func TestAssetResourceRejectsInvalidRecords(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*AssetResource)
	}{
		{name: "user", mutate: func(r *AssetResource) { r.UserID = 0 }},
		{name: "creator token", mutate: func(r *AssetResource) { r.CreatorTokenID = 0 }},
		{name: "channel", mutate: func(r *AssetResource) { r.ChannelID = 0 }},
		{name: "backend", mutate: func(r *AssetResource) { r.BackendID = "" }},
		{name: "blank backend", mutate: func(r *AssetResource) { r.BackendID = "  " }},
		{name: "project", mutate: func(r *AssetResource) { r.ProjectName = "" }},
		{name: "blank project", mutate: func(r *AssetResource) { r.ProjectName = " 	 " }},
		{name: "resource id", mutate: func(r *AssetResource) { r.ResourceID = "" }},
		{name: "blank resource id", mutate: func(r *AssetResource) { r.ResourceID = "  " }},
		{name: "resource type", mutate: func(r *AssetResource) { r.ResourceType = "folder" }},
		{name: "asset without group", mutate: func(r *AssetResource) { r.ResourceType = AssetResourceTypeAsset }},
		{name: "group with parent", mutate: func(r *AssetResource) { r.GroupID = "group-parent" }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := openAssetResourceTestDB(t)
			resource := validAssetGroup()
			tt.mutate(resource)

			require.ErrorIs(t, db.Create(resource).Error, ErrAssetResourceInvalid)
			var count int64
			require.NoError(t, db.Model(&AssetResource{}).Count(&count).Error)
			require.Zero(t, count)
		})
	}
}

func TestAssetResourceConflictDoesNotChangeOwner(t *testing.T) {
	db := openAssetResourceTestDB(t)
	original := validAssetGroup()
	require.NoError(t, RecordAssetResourceWithTx(db, original))

	challenger := validAssetGroup()
	challenger.UserID = 2
	challenger.CreatorTokenID = 21
	require.ErrorIs(t, RecordAssetResourceWithTx(db, challenger), ErrAssetResourceConflict)

	var stored AssetResource
	require.NoError(t, db.First(&stored, original.ID).Error)
	require.Equal(t, original.UserID, stored.UserID)
	require.Equal(t, original.CreatorTokenID, stored.CreatorTokenID)
	require.Equal(t, original.CreatedAt, stored.CreatedAt)
	require.Equal(t, original.UpdatedAt, stored.UpdatedAt)
}

func TestAssetResourceSameUserTokenRetryKeepsOwnership(t *testing.T) {
	db := openAssetResourceTestDB(t)
	original := validAssetGroup()
	require.NoError(t, RecordAssetResourceWithTx(db, original))

	retry := validAssetGroup()
	retry.CreatorTokenID = 12
	require.NoError(t, RecordAssetResourceWithTx(db, retry))
	require.Equal(t, original.ID, retry.ID)
	require.Equal(t, original.CreatorTokenID, retry.CreatorTokenID)
	require.Equal(t, original.CreatedAt, retry.CreatedAt)
	require.Equal(t, original.UpdatedAt, retry.UpdatedAt)

	forged := validAssetGroup()
	forged.CreatorTokenID = 12
	forged.ProjectName = "forged-project"
	require.ErrorIs(t, RecordAssetResourceWithTx(db, forged), ErrAssetResourceConflict)

	var stored AssetResource
	require.NoError(t, db.First(&stored, original.ID).Error)
	require.Equal(t, original.ProjectName, stored.ProjectName)
	require.Equal(t, original.CreatorTokenID, stored.CreatorTokenID)
}

func TestAssetResourceAuthorizationScopesTwoUsersAndChannels(t *testing.T) {
	db := openAssetResourceTestDB(t)
	firstChannel := validAssetGroup()
	require.NoError(t, RecordAssetResourceWithTx(db, firstChannel))
	secondChannel := validAssetGroup()
	secondChannel.CreatorTokenID = 12
	secondChannel.ChannelID = 102
	secondChannel.BackendID = "backend-b"
	secondChannel.ProjectName = "project-b"
	require.NoError(t, RecordAssetResourceWithTx(db, secondChannel))
	otherUser := validAssetGroup()
	otherUser.UserID = 2
	otherUser.CreatorTokenID = 21
	otherUser.ResourceID = "group-2"
	require.NoError(t, RecordAssetResourceWithTx(db, otherUser))

	got, err := AuthorizeAssetResourceWithTx(db, accessForAssetResource(secondChannel))
	require.NoError(t, err)
	require.Equal(t, secondChannel.ID, got.ID)

	tests := []struct {
		name   string
		mutate func(*AssetResourceAccess)
	}{
		{name: "different user", mutate: func(a *AssetResourceAccess) { a.UserID = 2 }},
		{name: "different backend", mutate: func(a *AssetResourceAccess) { a.BackendID = "backend-b" }},
		{name: "forged project", mutate: func(a *AssetResourceAccess) { a.ProjectName = "forged-project" }},
		{name: "forged resource name", mutate: func(a *AssetResourceAccess) { a.ResourceID = "forged-name" }},
		{name: "wrong resource type", mutate: func(a *AssetResourceAccess) { a.ResourceType = AssetResourceTypeAsset }},
		{name: "unknown channel", mutate: func(a *AssetResourceAccess) { a.ChannelID = 999 }},
		{name: "cross channel scope", mutate: func(a *AssetResourceAccess) { a.ChannelID = 102 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			access := accessForAssetResource(firstChannel)
			tt.mutate(&access)
			got, err := AuthorizeAssetResourceWithTx(db, access)
			require.ErrorIs(t, err, ErrAssetResourceNotFound)
			require.Nil(t, got)
		})
	}
}

func TestAssetResourceCreateAssetResolvesFixedGroupChannel(t *testing.T) {
	db := openAssetResourceTestDB(t)
	group := validAssetGroup()
	require.NoError(t, RecordAssetResourceWithTx(db, group))
	scope := AssetCreateScope{
		UserID:      group.UserID,
		BackendID:   group.BackendID,
		ProjectName: group.ProjectName,
		GroupID:     group.ResourceID,
	}

	channelID, err := ResolveAssetCreateChannelWithTx(db, scope)
	require.NoError(t, err)
	require.Equal(t, group.ChannelID, channelID)

	wrongChannel := scope
	wrongChannel.ChannelID = 102
	_, err = ResolveAssetCreateChannelWithTx(db, wrongChannel)
	require.ErrorIs(t, err, ErrAssetResourceNotFound)

	otherUser := scope
	otherUser.UserID = 2
	_, err = ResolveAssetCreateChannelWithTx(db, otherUser)
	require.ErrorIs(t, err, ErrAssetResourceNotFound)

	forgedProject := scope
	forgedProject.ProjectName = "forged-project"
	_, err = ResolveAssetCreateChannelWithTx(db, forgedProject)
	require.ErrorIs(t, err, ErrAssetResourceNotFound)

	secondChannel := validAssetGroup()
	secondChannel.CreatorTokenID = 12
	secondChannel.ChannelID = 102
	require.NoError(t, RecordAssetResourceWithTx(db, secondChannel))
	_, err = ResolveAssetCreateChannelWithTx(db, scope)
	require.ErrorIs(t, err, ErrAssetResourceNotFound, "ambiguous cross-channel groups fail closed")

	scope.ChannelID = 102
	channelID, err = ResolveAssetCreateChannelWithTx(db, scope)
	require.NoError(t, err)
	require.Equal(t, 102, channelID)
}

func TestAssetResourceAssetRequiresOwnedGroup(t *testing.T) {
	t.Run("valid relationship", func(t *testing.T) {
		db := openAssetResourceTestDB(t)
		group := validAssetGroup()
		require.NoError(t, RecordAssetResourceWithTx(db, group))
		asset := validAssetGroup()
		asset.ResourceType = AssetResourceTypeAsset
		asset.ResourceID = "asset-1"
		asset.GroupID = group.ResourceID
		require.NoError(t, RecordAssetResourceWithTx(db, asset))

		got, err := AuthorizeAssetResourceWithTx(db, accessForAssetResource(asset))
		require.NoError(t, err)
		require.Equal(t, asset.ID, got.ID)
	})

	tests := []struct {
		name   string
		mutate func(*AssetResource)
	}{
		{name: "missing group", mutate: func(a *AssetResource) { a.GroupID = "missing-group" }},
		{name: "different user", mutate: func(a *AssetResource) { a.UserID = 2; a.CreatorTokenID = 21 }},
		{name: "different backend", mutate: func(a *AssetResource) { a.BackendID = "backend-b" }},
		{name: "forged project", mutate: func(a *AssetResource) { a.ProjectName = "forged-project" }},
		{name: "different channel", mutate: func(a *AssetResource) { a.ChannelID = 102 }},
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
			tt.mutate(asset)

			require.ErrorIs(t, RecordAssetResourceWithTx(db, asset), ErrAssetResourceNotFound)
			var count int64
			require.NoError(t, db.Model(&AssetResource{}).Where("resource_type = ?", AssetResourceTypeAsset).Count(&count).Error)
			require.Zero(t, count)
		})
	}

	t.Run("parent delete is restricted without rewriting ownership", func(t *testing.T) {
		db := openAssetResourceTestDB(t)
		group := validAssetGroup()
		require.NoError(t, RecordAssetResourceWithTx(db, group))
		asset := validAssetGroup()
		asset.ResourceType = AssetResourceTypeAsset
		asset.ResourceID = "asset-1"
		asset.GroupID = group.ResourceID
		require.NoError(t, RecordAssetResourceWithTx(db, asset))
		require.Error(t, db.Delete(&AssetResource{}, group.ID).Error)

		got, err := AuthorizeAssetResourceWithTx(db, accessForAssetResource(asset))
		require.NoError(t, err)
		require.NotNil(t, got)
		var stored AssetResource
		require.NoError(t, db.First(&stored, asset.ID).Error)
		require.Equal(t, asset.UserID, stored.UserID, "deleting a group must not rewrite asset ownership")
	})
}

func TestAssetResourceListFiltersOwnershipAndEmptyInputs(t *testing.T) {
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
	secondGroup.ChannelID = 102
	secondGroup.BackendID = "backend-b"
	secondGroup.ProjectName = "project-b"
	secondGroup.ResourceID = "group-2"
	require.NoError(t, RecordAssetResourceWithTx(db, secondGroup))
	secondAsset := validAssetGroup()
	secondAsset.CreatorTokenID = 12
	secondAsset.ChannelID = 102
	secondAsset.BackendID = "backend-b"
	secondAsset.ProjectName = "project-b"
	secondAsset.ResourceType = AssetResourceTypeAsset
	secondAsset.ResourceID = "asset-2"
	secondAsset.GroupID = secondGroup.ResourceID
	require.NoError(t, RecordAssetResourceWithTx(db, secondAsset))

	foreignGroup := validAssetGroup()
	foreignGroup.UserID = 2
	foreignGroup.CreatorTokenID = 21
	foreignGroup.ResourceID = "group-3"
	require.NoError(t, RecordAssetResourceWithTx(db, foreignGroup))
	foreignAsset := validAssetGroup()
	foreignAsset.UserID = 2
	foreignAsset.CreatorTokenID = 21
	foreignAsset.ResourceType = AssetResourceTypeAsset
	foreignAsset.ResourceID = "asset-3"
	foreignAsset.GroupID = foreignGroup.ResourceID
	require.NoError(t, RecordAssetResourceWithTx(db, foreignAsset))

	groupInputs := []string{"group-1", "group-2", "group-3", "missing", "group-1", ""}
	assetInputs := []string{"asset-1", "asset-2", "asset-3", "missing", "asset-1", ""}
	owned, err := FilterOwnedAssetResourceIDsWithTx(db, listScopeForAssetResource(firstGroup), groupInputs, assetInputs)
	require.NoError(t, err)
	require.Equal(t, []string{"group-1"}, owned.GroupIDs)
	require.Equal(t, []string{"asset-1"}, owned.AssetIDs)

	foreign, err := FilterOwnedAssetResourceIDsWithTx(db, listScopeForAssetResource(foreignGroup), groupInputs, assetInputs)
	require.NoError(t, err)
	require.Equal(t, []string{"group-3"}, foreign.GroupIDs)
	require.Equal(t, []string{"asset-3"}, foreign.AssetIDs)

	empty, err := FilterOwnedAssetResourceIDsWithTx(db, listScopeForAssetResource(firstGroup), nil, []string{})
	require.NoError(t, err)
	require.NotNil(t, empty.GroupIDs)
	require.NotNil(t, empty.AssetIDs)
	require.Empty(t, empty.GroupIDs)
	require.Empty(t, empty.AssetIDs)

	require.Error(t, db.Delete(&AssetResource{}, secondGroup.ID).Error)
	afterDelete, err := FilterOwnedAssetResourceIDsWithTx(db, listScopeForAssetResource(firstGroup), groupInputs, assetInputs)
	require.NoError(t, err)
	require.Equal(t, []string{"group-1"}, afterDelete.GroupIDs)
	require.Equal(t, []string{"asset-1"}, afterDelete.AssetIDs, "restricted parent deletion leaves the first scope unchanged")
}

func TestAssetResourceFailuresFailClosed(t *testing.T) {
	t.Run("nil resource", func(t *testing.T) {
		db := openAssetResourceTestDB(t)
		var err error
		require.NotPanics(t, func() { err = RecordAssetResourceWithTx(db, nil) })
		require.ErrorIs(t, err, ErrAssetResourceInvalid)
	})

	t.Run("nil database", func(t *testing.T) {
		group := validAssetGroup()
		var err error
		require.NotPanics(t, func() { err = RecordAssetResourceWithTx(nil, group) })
		require.ErrorIs(t, err, ErrAssetResourceInvalid)

		var got *AssetResource
		require.NotPanics(t, func() { got, err = AuthorizeAssetResourceWithTx(nil, accessForAssetResource(group)) })
		require.ErrorIs(t, err, ErrAssetResourceInvalid)
		require.Nil(t, got)

		var channelID int
		require.NotPanics(t, func() {
			channelID, err = ResolveAssetCreateChannelWithTx(nil, AssetCreateScope{
				UserID: group.UserID, BackendID: group.BackendID, ProjectName: group.ProjectName, GroupID: group.ResourceID,
			})
		})
		require.ErrorIs(t, err, ErrAssetResourceInvalid)
		require.Zero(t, channelID)
	})

	t.Run("write failure", func(t *testing.T) {
		db := openAssetResourceTestDB(t)
		tx := db.Begin()
		require.NoError(t, tx.Error)
		forced := errors.New("forced ownership write failure")
		require.ErrorIs(t, tx.AddError(forced), forced)
		group := validAssetGroup()
		require.ErrorIs(t, RecordAssetResourceWithTx(tx, group), forced)
		var count int64
		require.NoError(t, db.Model(&AssetResource{}).Count(&count).Error)
		require.Zero(t, count)
	})

	t.Run("read failure", func(t *testing.T) {
		db := openAssetResourceTestDB(t)
		group := validAssetGroup()
		require.NoError(t, RecordAssetResourceWithTx(db, group))
		sqlDB, err := db.DB()
		require.NoError(t, err)
		require.NoError(t, sqlDB.Close())

		got, err := AuthorizeAssetResourceWithTx(db, accessForAssetResource(group))
		require.Error(t, err)
		require.Nil(t, got)
		channelID, err := ResolveAssetCreateChannelWithTx(db, AssetCreateScope{
			UserID: group.UserID, BackendID: group.BackendID, ProjectName: group.ProjectName, GroupID: group.ResourceID,
		})
		require.Error(t, err)
		require.Zero(t, channelID)
		owned, err := FilterOwnedAssetResourceIDsWithTx(db, listScopeForAssetResource(group), []string{group.ResourceID}, []string{"asset-1"})
		require.Error(t, err)
		require.Empty(t, owned.GroupIDs)
		require.Empty(t, owned.AssetIDs)
		require.NotNil(t, owned.GroupIDs)
		require.NotNil(t, owned.AssetIDs)
	})
}

func TestAssetResourceRecordPersistsParentID(t *testing.T) {
	db := openAssetResourceTestDB(t)
	group := validAssetGroup()
	require.NoError(t, RecordAssetResourceWithTx(db, group))
	asset := validAssetGroup()
	asset.ResourceType = AssetResourceTypeAsset
	asset.ResourceID = "asset-with-parent-id"
	asset.GroupID = group.ResourceID
	require.NoError(t, RecordAssetResourceWithTx(db, asset))

	var parentID uint
	require.NoError(t, db.Raw("SELECT parent_id FROM asset_resources WHERE id = ?", asset.ID).Scan(&parentID).Error)
	require.Equal(t, group.ID, parentID)
}

func TestAssetResourceParentDeleteIsRestrictedBySQLite(t *testing.T) {
	db := openAssetResourceTestDB(t)
	group := validAssetGroup()
	require.NoError(t, RecordAssetResourceWithTx(db, group))
	asset := validAssetGroup()
	asset.ResourceType = AssetResourceTypeAsset
	asset.ResourceID = "asset-blocks-parent-delete"
	asset.GroupID = group.ResourceID
	require.NoError(t, RecordAssetResourceWithTx(db, asset))

	err := db.Exec("DELETE FROM asset_resources WHERE id = ?", group.ID).Error
	require.Error(t, err, "raw SQL must not bypass the database FK")
	require.Contains(t, err.Error(), "FOREIGN KEY")
	var count int64
	require.NoError(t, db.Model(&AssetResource{}).Count(&count).Error)
	require.Equal(t, int64(2), count)
}

func TestAssetResourceHistoricalAssetWithoutParentIDFailsClosed(t *testing.T) {
	db := openAssetResourceTestDB(t)
	group := validAssetGroup()
	require.NoError(t, RecordAssetResourceWithTx(db, group))
	asset := validAssetGroup()
	asset.ResourceType = AssetResourceTypeAsset
	asset.ResourceID = "historical-asset-without-parent-id"
	asset.GroupID = group.ResourceID
	require.NoError(t, db.Session(&gorm.Session{SkipHooks: true}).Create(asset).Error)

	got, err := AuthorizeAssetResourceWithTx(db, accessForAssetResource(asset))
	require.ErrorIs(t, err, ErrAssetResourceNotFound)
	require.Nil(t, got)
	owned, err := FilterOwnedAssetResourceIDsWithTx(db, listScopeForAssetResource(group), nil, []string{asset.ResourceID})
	require.NoError(t, err)
	require.Empty(t, owned.AssetIDs)
}

func TestChooseDBSQLiteEnablesForeignKeysPerConnection(t *testing.T) {
	previousPath := common.SQLitePath
	common.SQLitePath = t.TempDir() + "/plain-sqlite-path.db"
	t.Cleanup(func() { common.SQLitePath = previousPath })
	t.Setenv("SQL_DSN", "")
	db, databaseType, err := chooseDB("SQL_DSN", false)
	require.NoError(t, err)
	require.Equal(t, common.DatabaseTypeSQLite, databaseType)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })

	first, err := sqlDB.Conn(context.Background())
	require.NoError(t, err)
	defer first.Close()
	second, err := sqlDB.Conn(context.Background())
	require.NoError(t, err)
	defer second.Close()
	var firstEnabled, secondEnabled int
	require.NoError(t, first.QueryRowContext(context.Background(), "PRAGMA foreign_keys").Scan(&firstEnabled))
	require.NoError(t, second.QueryRowContext(context.Background(), "PRAGMA foreign_keys").Scan(&secondEnabled))
	require.Equal(t, 1, firstEnabled)
	require.Equal(t, 1, secondEnabled)
}

func TestAssetResourceParentDeleteInterleavingCannotOrphan(t *testing.T) {
	db := openAssetResourceTestDB(t)
	group := validAssetGroup()
	require.NoError(t, RecordAssetResourceWithTx(db, group))
	tx := db.Begin()
	require.NoError(t, tx.Error)
	asset := validAssetGroup()
	asset.ResourceType = AssetResourceTypeAsset
	asset.ResourceID = "interleaved-asset"
	asset.GroupID = group.ResourceID
	require.NoError(t, RecordAssetResourceWithTx(tx, asset))

	// The immediate write transaction occupies another pooled connection. A
	// concurrent raw delete must time out rather than commit before the child.
	require.Error(t, db.Exec("DELETE FROM asset_resources WHERE id = ?", group.ID).Error)
	require.NoError(t, tx.Commit().Error)

	// Once the child is visible, the database itself rejects the same raw delete.
	err := db.Exec("DELETE FROM asset_resources WHERE id = ?", group.ID).Error
	require.Error(t, err)
	require.Contains(t, err.Error(), "FOREIGN KEY")
	got, err := AuthorizeAssetResourceWithTx(db, accessForAssetResource(asset))
	require.NoError(t, err)
	require.NotNil(t, got)
}

func TestAssetResourceMigrationAddsParentFKToLegacyRows(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/legacy-asset-resources.db?_pragma=foreign_keys(1)&_txlock=immediate"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	require.NoError(t, db.Exec(`CREATE TABLE asset_resources (
		id integer PRIMARY KEY AUTOINCREMENT,
		user_id integer NOT NULL,
		creator_token_id integer NOT NULL,
		channel_id integer NOT NULL,
		backend_id varchar(191) NOT NULL,
		project_name varchar(191) NOT NULL,
		resource_type varchar(16) NOT NULL,
		resource_id varchar(191) NOT NULL,
		group_id varchar(191) NOT NULL DEFAULT "",
		created_at integer NOT NULL,
		updated_at integer NOT NULL
	)`).Error)
	require.NoError(t, db.Exec("CREATE UNIQUE INDEX uk_asset_resources_identity ON asset_resources(channel_id, resource_type, resource_id)").Error)
	require.NoError(t, db.Exec(`INSERT INTO asset_resources
		(id, user_id, creator_token_id, channel_id, backend_id, project_name, resource_type, resource_id, group_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?), (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		1, 1, 11, 101, "backend-a", "project-a", "group", "group-1", "", 1, 1,
		2, 1, 11, 101, "backend-a", "project-a", "asset", "legacy-asset", "group-1", 1, 1,
	).Error)

	require.NoError(t, db.AutoMigrate(&AssetResource{}))
	require.NoError(t, db.AutoMigrate(&AssetResource{}), "migration must be idempotent")
	var constraints []struct {
		Table    string `gorm:"column:table"`
		From     string `gorm:"column:from"`
		To       string `gorm:"column:to"`
		OnDelete string `gorm:"column:on_delete"`
	}
	require.NoError(t, db.Raw("PRAGMA foreign_key_list(asset_resources)").Scan(&constraints).Error)
	require.Len(t, constraints, 1)
	require.Equal(t, "asset_resources", constraints[0].Table)
	require.Equal(t, "parent_id", constraints[0].From)
	require.Equal(t, "id", constraints[0].To)
	require.Equal(t, "RESTRICT", constraints[0].OnDelete)

	legacy := &AssetResource{ID: 2}
	got, err := AuthorizeAssetResourceWithTx(db, accessForAssetResource(legacy))
	require.ErrorIs(t, err, ErrAssetResourceNotFound)
	require.Nil(t, got)
	newAsset := validAssetGroup()
	newAsset.ResourceType = AssetResourceTypeAsset
	newAsset.ResourceID = "post-migration-asset"
	newAsset.GroupID = "group-1"
	require.NoError(t, RecordAssetResourceWithTx(db, newAsset))
	require.NotNil(t, newAsset.ParentID)
	require.Equal(t, uint(1), *newAsset.ParentID)
}
