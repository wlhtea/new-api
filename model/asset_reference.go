package model

import (
	"strings"

	"gorm.io/gorm"
)

const (
	maxAssetReferenceIDs         = 64
	assetReferenceQueryBatchSize = 32
)

// AssetReferenceScope authorizes generated-content references independently
// of the material channel and creator token. Backend and project still bind
// the assets to the selected generation channel's upstream scope.
type AssetReferenceScope struct {
	UserID      int
	BackendID   string
	ProjectName string
}

// AuthorizeAssetReferencesWithTx requires every referenced asset and its
// durable parent group to belong to the same user and exact upstream scope.
func AuthorizeAssetReferencesWithTx(tx *gorm.DB, scope AssetReferenceScope, resourceIDs []string) error {
	if len(resourceIDs) == 0 {
		return nil
	}
	if tx == nil || scope.UserID <= 0 || strings.TrimSpace(scope.BackendID) == "" || strings.TrimSpace(scope.ProjectName) == "" {
		return ErrAssetResourceNotFound
	}
	uniqueIDs := make([]string, 0, len(resourceIDs))
	seen := make(map[string]struct{}, len(resourceIDs))
	for _, resourceID := range resourceIDs {
		if _, exists := seen[resourceID]; exists {
			continue
		}
		if strings.TrimSpace(resourceID) == "" || len(resourceID) > 191 || len(seen) >= maxAssetReferenceIDs {
			return ErrAssetResourceNotFound
		}
		seen[resourceID] = struct{}{}
		uniqueIDs = append(uniqueIDs, resourceID)
	}

	candidates := make(map[string][]AssetResource, len(uniqueIDs))
	parentIDSet := make(map[uint]struct{})
	for start := 0; start < len(uniqueIDs); start += assetReferenceQueryBatchSize {
		end := min(start+assetReferenceQueryBatchSize, len(uniqueIDs))
		var resources []AssetResource
		if err := tx.Where(
			"user_id = ? AND resource_type = ? AND resource_id IN ? AND backend_id = ? AND project_name = ?",
			scope.UserID, AssetResourceTypeAsset, uniqueIDs[start:end], scope.BackendID, scope.ProjectName,
		).Find(&resources).Error; err != nil {
			return err
		}
		for _, resource := range resources {
			if _, requested := seen[resource.ResourceID]; !requested || resource.UserID != scope.UserID ||
				resource.BackendID != scope.BackendID || resource.ProjectName != scope.ProjectName ||
				resource.ResourceType != AssetResourceTypeAsset || validateAssetResource(&resource) != nil {
				continue
			}
			candidates[resource.ResourceID] = append(candidates[resource.ResourceID], resource)
			if resource.ParentID != nil && *resource.ParentID != 0 {
				parentIDSet[*resource.ParentID] = struct{}{}
			}
		}
	}

	parentIDs := make([]uint, 0, len(parentIDSet))
	for parentID := range parentIDSet {
		parentIDs = append(parentIDs, parentID)
	}
	parentGroups := make(map[uint]AssetResource, len(parentIDs))
	for start := 0; start < len(parentIDs); start += assetReferenceQueryBatchSize {
		end := min(start+assetReferenceQueryBatchSize, len(parentIDs))
		var groups []AssetResource
		if err := tx.Where(
			"id IN ? AND user_id = ? AND backend_id = ? AND project_name = ? AND resource_type = ?",
			parentIDs[start:end], scope.UserID, scope.BackendID, scope.ProjectName, AssetResourceTypeGroup,
		).Find(&groups).Error; err != nil {
			return err
		}
		for _, group := range groups {
			if group.UserID != scope.UserID || group.BackendID != scope.BackendID ||
				group.ProjectName != scope.ProjectName || group.ResourceType != AssetResourceTypeGroup ||
				validateAssetResource(&group) != nil {
				continue
			}
			parentGroups[group.ID] = group
		}
	}

	for _, resourceID := range uniqueIDs {
		authorized := false
		for i := range candidates[resourceID] {
			asset := &candidates[resourceID][i]
			if asset.ParentID == nil || *asset.ParentID == 0 {
				continue
			}
			group, exists := parentGroups[*asset.ParentID]
			if !exists {
				continue
			}
			access := AssetResourceAccess{
				UserID: asset.UserID, ChannelID: asset.ChannelID,
				BackendID: asset.BackendID, ProjectName: asset.ProjectName,
				ResourceType: AssetResourceTypeGroup, ResourceID: asset.GroupID,
			}
			if assetResourceMatchesAccess(&group, access) {
				authorized = true
				break
			}
		}
		if !authorized {
			return ErrAssetResourceNotFound
		}
	}
	return nil
}
