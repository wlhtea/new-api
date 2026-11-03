package model

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestAssetReferenceAuthorizationDeduplicatesIDsAndParentQueries(t *testing.T) {
	db := openAssetResourceTestDB(t)
	group := validAssetGroup()
	require.NoError(t, RecordAssetResourceWithTx(db, group))
	asset := validAssetGroup()
	asset.ResourceType = AssetResourceTypeAsset
	asset.ResourceID = "asset-1"
	asset.GroupID = group.ResourceID
	require.NoError(t, RecordAssetResourceWithTx(db, asset))

	queryCount := 0
	require.NoError(t, db.Callback().Query().After("gorm:query").Register(
		"test:count_asset_reference_queries",
		func(tx *gorm.DB) {
			if tx.Statement.Table == "asset_resources" {
				queryCount++
			}
		},
	))

	err := AuthorizeAssetReferencesWithTx(db, AssetReferenceScope{
		UserID: asset.UserID, BackendID: asset.BackendID, ProjectName: asset.ProjectName,
	}, []string{asset.ResourceID, asset.ResourceID, asset.ResourceID, asset.ResourceID, asset.ResourceID})
	require.NoError(t, err)
	require.Equal(t, 2, queryCount, "one asset query and one parent-group query are required")
}

func TestAssetReferenceAuthorizationBatchesAssetsAndParentGroups(t *testing.T) {
	db := openAssetResourceTestDB(t)
	assetIDs := make([]string, 0, 33)
	for index := 0; index < 33; index++ {
		group := validAssetGroup()
		group.ResourceID = fmt.Sprintf("group-%02d", index)
		require.NoError(t, RecordAssetResourceWithTx(db, group))
		asset := validAssetGroup()
		asset.ResourceType = AssetResourceTypeAsset
		asset.ResourceID = fmt.Sprintf("asset-%02d", index)
		asset.GroupID = group.ResourceID
		require.NoError(t, RecordAssetResourceWithTx(db, asset))
		assetIDs = append(assetIDs, asset.ResourceID)
	}

	queryCount := 0
	require.NoError(t, db.Callback().Query().After("gorm:query").Register(
		"test:count_batched_asset_reference_queries",
		func(tx *gorm.DB) {
			if tx.Statement.Table == "asset_resources" {
				queryCount++
			}
		},
	))

	err := AuthorizeAssetReferencesWithTx(db, AssetReferenceScope{
		UserID: 1, BackendID: "backend-a", ProjectName: "project-a",
	}, assetIDs)
	require.NoError(t, err)
	require.Equal(t, 4, queryCount, "32-row batches require two asset and two parent-group queries")
}

func TestAssetReferenceAuthorizationOwnershipScopeMatrix(t *testing.T) {
	for _, tc := range []struct {
		name                                string
		assetUser, assetToken, assetChannel int
		assetBackend, assetProject          string
		scopeUser                           int
		scopeBackend, scopeProject          string
		groupOnly, wantAllowed              bool
	}{
		{name: "same user another token and material channel", assetUser: 1, assetToken: 12, assetChannel: 102, assetBackend: "backend-a", assetProject: "project-a", scopeUser: 1, scopeBackend: "backend-a", scopeProject: "project-a", wantAllowed: true},
		{name: "second backend generation scope", assetUser: 2, assetToken: 22, assetChannel: 202, assetBackend: "backend-b", assetProject: "project-b", scopeUser: 2, scopeBackend: "backend-b", scopeProject: "project-b", wantAllowed: true},
		{name: "cross user", assetUser: 2, assetToken: 22, assetChannel: 102, assetBackend: "backend-a", assetProject: "project-a", scopeUser: 1, scopeBackend: "backend-a", scopeProject: "project-a"},
		{name: "cross backend", assetUser: 1, assetToken: 12, assetChannel: 102, assetBackend: "backend-b", assetProject: "project-a", scopeUser: 1, scopeBackend: "backend-a", scopeProject: "project-a"},
		{name: "forged project", assetUser: 1, assetToken: 12, assetChannel: 102, assetBackend: "backend-a", assetProject: "project-b", scopeUser: 1, scopeBackend: "backend-a", scopeProject: "project-a"},
		{name: "group ownership is not asset ownership", assetUser: 1, assetToken: 12, assetChannel: 102, assetBackend: "backend-a", assetProject: "project-a", scopeUser: 1, scopeBackend: "backend-a", scopeProject: "project-a", groupOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openAssetResourceTestDB(t)
			group := validAssetGroup()
			group.UserID, group.CreatorTokenID, group.ChannelID = tc.assetUser, tc.assetToken, tc.assetChannel
			group.BackendID, group.ProjectName = tc.assetBackend, tc.assetProject
			require.NoError(t, RecordAssetResourceWithTx(db, group))
			referenceID := group.ResourceID
			if !tc.groupOnly {
				asset := validAssetGroup()
				asset.UserID, asset.CreatorTokenID, asset.ChannelID = tc.assetUser, tc.assetToken, tc.assetChannel
				asset.BackendID, asset.ProjectName = tc.assetBackend, tc.assetProject
				asset.ResourceType = AssetResourceTypeAsset
				asset.ResourceID = "asset-1"
				asset.GroupID = group.ResourceID
				require.NoError(t, RecordAssetResourceWithTx(db, asset))
				referenceID = asset.ResourceID
			}

			err := AuthorizeAssetReferencesWithTx(db, AssetReferenceScope{
				UserID: tc.scopeUser, BackendID: tc.scopeBackend, ProjectName: tc.scopeProject,
			}, []string{referenceID})
			if tc.wantAllowed {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrAssetResourceNotFound)
		})
	}
}

func TestAssetReferenceAuthorizationRejectsLegacyNilParent(t *testing.T) {
	db := openAssetResourceTestDB(t)
	group := validAssetGroup()
	require.NoError(t, db.Create(group).Error)
	asset := validAssetGroup()
	asset.ResourceType = AssetResourceTypeAsset
	asset.ResourceID = "legacy-asset"
	asset.GroupID = group.ResourceID
	asset.ParentID = nil
	require.NoError(t, db.Create(asset).Error)

	err := AuthorizeAssetReferencesWithTx(db, AssetReferenceScope{
		UserID: 1, BackendID: "backend-a", ProjectName: "project-a",
	}, []string{asset.ResourceID})
	require.ErrorIs(t, err, ErrAssetResourceNotFound)
}

func TestAssetReferenceAuthorizationRejectsMismatchedParentGroup(t *testing.T) {
	db := openAssetResourceTestDB(t)
	group := validAssetGroup()
	require.NoError(t, RecordAssetResourceWithTx(db, group))
	otherGroup := validAssetGroup()
	otherGroup.ResourceID = "group-other"
	otherGroup.ChannelID = 102
	require.NoError(t, RecordAssetResourceWithTx(db, otherGroup))
	asset := validAssetGroup()
	asset.ResourceType = AssetResourceTypeAsset
	asset.ResourceID = "asset-1"
	asset.GroupID = group.ResourceID
	require.NoError(t, RecordAssetResourceWithTx(db, asset))
	require.NoError(t, db.Model(asset).Update("parent_id", otherGroup.ID).Error)

	err := AuthorizeAssetReferencesWithTx(db, AssetReferenceScope{
		UserID: 1, BackendID: "backend-a", ProjectName: "project-a",
	}, []string{asset.ResourceID})
	require.ErrorIs(t, err, ErrAssetResourceNotFound)
}

func TestAssetReferenceAuthorizationRejectsCollationMatches(t *testing.T) {
	for _, tc := range []struct {
		name, backend, project, resourceID string
	}{
		{name: "backend case", backend: "BACKEND-A", project: "project-a", resourceID: "asset-1"},
		{name: "project trailing space", backend: "backend-a", project: "project-a ", resourceID: "asset-1"},
		{name: "resource case", backend: "backend-a", project: "project-a", resourceID: "ASSET-1"},
		{name: "resource trailing space", backend: "backend-a", project: "project-a", resourceID: "asset-1 "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := openAssetResourceMockDB(t)
			stored := validAssetGroup()
			stored.ID = 2
			stored.ResourceType = AssetResourceTypeAsset
			stored.ResourceID = "asset-1"
			stored.GroupID = "group-1"
			expectAssetResourceRow(mock, stored)

			err := AuthorizeAssetReferencesWithTx(db, AssetReferenceScope{
				UserID: 1, BackendID: tc.backend, ProjectName: tc.project,
			}, []string{tc.resourceID})
			require.ErrorIs(t, err, ErrAssetResourceNotFound)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestAssetReferenceAuthorizationRejectsOversizedUniqueInput(t *testing.T) {
	db, mock := openAssetResourceMockDB(t)
	ids := make([]string, 65)
	for index := range ids {
		ids[index] = fmt.Sprintf("asset-%02d", index)
	}
	err := AuthorizeAssetReferencesWithTx(db, AssetReferenceScope{
		UserID: 1, BackendID: "backend-a", ProjectName: "project-a",
	}, ids)
	require.ErrorIs(t, err, ErrAssetResourceNotFound)
	require.NoError(t, mock.ExpectationsWereMet(), "oversized input must be rejected before querying")
}
