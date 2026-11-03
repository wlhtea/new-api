package model

import (
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	AssetResourceTypeGroup = "group"
	AssetResourceTypeAsset = "asset"
)

var (
	ErrAssetResourceNotFound = errors.New("asset resource not found")
	ErrAssetResourceConflict = errors.New("asset resource ownership conflict")
	ErrAssetResourceInvalid  = errors.New("asset resource is invalid")
)

// AssetResource is the durable, immutable ownership record for an upstream
// group or asset. ChannelID+ResourceType+ResourceID identifies one upstream
// object; CreatorTokenID records provenance but does not restrict later access
// by another token belonging to the same user.
type AssetResource struct {
	ID             int64  `json:"id" gorm:"primaryKey"`
	UserID         int    `json:"user_id" gorm:"not null;index:idx_asset_resources_user_type_id,priority:1"`
	CreatorTokenID int    `json:"creator_token_id" gorm:"not null"`
	ChannelID      int    `json:"channel_id" gorm:"not null;uniqueIndex:uk_asset_resources_identity,priority:1"`
	BackendID      string `json:"backend_id" gorm:"type:varchar(191);not null"`
	ProjectName    string `json:"project_name" gorm:"type:varchar(191);not null"`
	ResourceType   string `json:"resource_type" gorm:"type:varchar(16);not null;uniqueIndex:uk_asset_resources_identity,priority:2;index:idx_asset_resources_user_type_id,priority:2"`
	ResourceID     string `json:"resource_id" gorm:"type:varchar(191);not null;uniqueIndex:uk_asset_resources_identity,priority:3;index:idx_asset_resources_user_type_id,priority:3"`
	GroupID        string `json:"group_id" gorm:"type:varchar(191);not null;default:''"`
	CreatedAt      int64  `json:"created_at" gorm:"not null"`
	UpdatedAt      int64  `json:"updated_at" gorm:"not null"`
}

func validateAssetResource(resource *AssetResource) error {
	if resource == nil || resource.UserID <= 0 || resource.CreatorTokenID <= 0 || resource.ChannelID <= 0 ||
		strings.TrimSpace(resource.BackendID) == "" || strings.TrimSpace(resource.ProjectName) == "" ||
		strings.TrimSpace(resource.ResourceID) == "" {
		return ErrAssetResourceInvalid
	}
	switch resource.ResourceType {
	case AssetResourceTypeGroup:
		if resource.GroupID != "" {
			return ErrAssetResourceInvalid
		}
	case AssetResourceTypeAsset:
		if strings.TrimSpace(resource.GroupID) == "" {
			return ErrAssetResourceInvalid
		}
	default:
		return ErrAssetResourceInvalid
	}
	return nil
}

// BeforeSave applies the ownership contract even when callers use GORM
// directly instead of RecordAssetResourceWithTx.
func (resource *AssetResource) BeforeSave(_ *gorm.DB) error {
	return validateAssetResource(resource)
}

// AssetResourceAccess contains every scope required to resolve an upstream
// object without exposing whether a different scope owns it.
type AssetResourceAccess struct {
	UserID       int
	ChannelID    int
	BackendID    string
	ProjectName  string
	ResourceType string
	ResourceID   string
}

// AssetCreateScope identifies the group whose durable channel must route a
// CreateAsset call. ChannelID is optional; when it is zero, exactly one group
// must match or the request fails closed as ambiguous.
type AssetCreateScope struct {
	UserID      int
	ChannelID   int
	BackendID   string
	ProjectName string
	GroupID     string
}

// ResolveAssetCreateChannelWithTx authorizes the group and returns its fixed
// routing channel. Missing, foreign, forged, and ambiguous groups are all not found.
func ResolveAssetCreateChannelWithTx(tx *gorm.DB, scope AssetCreateScope) (int, error) {
	if tx == nil {
		return 0, ErrAssetResourceInvalid
	}
	if scope.UserID <= 0 || scope.ChannelID < 0 || strings.TrimSpace(scope.BackendID) == "" ||
		strings.TrimSpace(scope.ProjectName) == "" || strings.TrimSpace(scope.GroupID) == "" {
		return 0, ErrAssetResourceNotFound
	}
	query := tx.Where(
		"user_id = ? AND resource_type = ? AND resource_id = ? AND backend_id = ? AND project_name = ?",
		scope.UserID, AssetResourceTypeGroup, scope.GroupID, scope.BackendID, scope.ProjectName,
	)
	if scope.ChannelID > 0 {
		query = query.Where("channel_id = ?", scope.ChannelID)
	}
	var groups []AssetResource
	if err := query.Order("id").Limit(2).Find(&groups).Error; err != nil {
		return 0, err
	}
	if len(groups) != 1 || validateAssetResource(&groups[0]) != nil {
		return 0, ErrAssetResourceNotFound
	}
	return groups[0].ChannelID, nil
}

// RecordAssetResourceWithTx persists ownership only after the caller's
// upstream operation has succeeded.
func RecordAssetResourceWithTx(tx *gorm.DB, resource *AssetResource) error {
	if tx == nil || validateAssetResource(resource) != nil {
		return ErrAssetResourceInvalid
	}
	if resource.ResourceType == AssetResourceTypeAsset {
		if err := authorizeAssetParentGroupWithTx(tx, resource); err != nil {
			return err
		}
	}
	now := time.Now().Unix()
	resource.CreatedAt = now
	resource.UpdatedAt = now
	result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(resource)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		var stored AssetResource
		err := tx.Where(
			"channel_id = ? AND resource_type = ? AND resource_id = ?",
			resource.ChannelID, resource.ResourceType, resource.ResourceID,
		).First(&stored).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrAssetResourceConflict
		}
		if err != nil {
			return err
		}
		if stored.UserID != resource.UserID || stored.ChannelID != resource.ChannelID ||
			stored.BackendID != resource.BackendID || stored.ProjectName != resource.ProjectName ||
			stored.ResourceType != resource.ResourceType || stored.ResourceID != resource.ResourceID ||
			stored.GroupID != resource.GroupID {
			return ErrAssetResourceConflict
		}
		*resource = stored
		return nil
	}
	return nil
}

// AuthorizeAssetResourceWithTx resolves one owned upstream object.
func AuthorizeAssetResourceWithTx(tx *gorm.DB, access AssetResourceAccess) (*AssetResource, error) {
	if tx == nil {
		return nil, ErrAssetResourceInvalid
	}
	if access.UserID <= 0 || access.ChannelID <= 0 || strings.TrimSpace(access.BackendID) == "" ||
		strings.TrimSpace(access.ProjectName) == "" || strings.TrimSpace(access.ResourceID) == "" ||
		(access.ResourceType != AssetResourceTypeGroup && access.ResourceType != AssetResourceTypeAsset) {
		return nil, ErrAssetResourceNotFound
	}
	var resource AssetResource
	err := tx.Where(
		"channel_id = ? AND resource_type = ? AND resource_id = ? AND user_id = ? AND backend_id = ? AND project_name = ?",
		access.ChannelID, access.ResourceType, access.ResourceID, access.UserID, access.BackendID, access.ProjectName,
	).First(&resource).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrAssetResourceNotFound
	}
	if err != nil {
		return nil, err
	}
	if validateAssetResource(&resource) != nil {
		return nil, ErrAssetResourceNotFound
	}
	if resource.ResourceType == AssetResourceTypeAsset {
		if err := authorizeAssetParentGroupWithTx(tx, &resource); err != nil {
			return nil, err
		}
	}
	return &resource, nil
}

func authorizeAssetParentGroupWithTx(tx *gorm.DB, asset *AssetResource) error {
	_, err := AuthorizeAssetResourceWithTx(tx, AssetResourceAccess{
		UserID:       asset.UserID,
		ChannelID:    asset.ChannelID,
		BackendID:    asset.BackendID,
		ProjectName:  asset.ProjectName,
		ResourceType: AssetResourceTypeGroup,
		ResourceID:   asset.GroupID,
	})
	return err
}

// AssetResourceIDSet is the allow-list applied to upstream List responses.
// Empty slices are valid and deliberately mean that nothing may be shown.
type AssetResourceIDSet struct {
	GroupIDs []string
	AssetIDs []string
}

// FilterOwnedAssetResourceIDsWithTx filters caller-supplied upstream IDs down
// to valid records owned by userID. Input order is preserved and duplicates
// are removed; orphan and malformed records are excluded.
func FilterOwnedAssetResourceIDsWithTx(tx *gorm.DB, userID int, groupIDs, assetIDs []string) (AssetResourceIDSet, error) {
	result := AssetResourceIDSet{GroupIDs: make([]string, 0), AssetIDs: make([]string, 0)}
	if tx == nil || userID <= 0 {
		return result, ErrAssetResourceInvalid
	}
	var err error
	result.GroupIDs, err = filterOwnedAssetResourceIDsWithTx(tx, userID, AssetResourceTypeGroup, groupIDs)
	if err != nil {
		return AssetResourceIDSet{GroupIDs: make([]string, 0), AssetIDs: make([]string, 0)}, err
	}
	result.AssetIDs, err = filterOwnedAssetResourceIDsWithTx(tx, userID, AssetResourceTypeAsset, assetIDs)
	if err != nil {
		return AssetResourceIDSet{GroupIDs: make([]string, 0), AssetIDs: make([]string, 0)}, err
	}
	return result, nil
}

func filterOwnedAssetResourceIDsWithTx(tx *gorm.DB, userID int, resourceType string, input []string) ([]string, error) {
	ids := normalizeAssetResourceIDs(input)
	if len(ids) == 0 {
		return make([]string, 0), nil
	}
	var resources []AssetResource
	if err := tx.Where(
		"user_id = ? AND resource_type = ? AND resource_id IN ?",
		userID, resourceType, ids,
	).Find(&resources).Error; err != nil {
		return nil, err
	}
	owned := make(map[string]bool, len(resources))
	for i := range resources {
		resource := &resources[i]
		if validateAssetResource(resource) != nil {
			continue
		}
		if resource.ResourceType == AssetResourceTypeAsset {
			err := authorizeAssetParentGroupWithTx(tx, resource)
			if errors.Is(err, ErrAssetResourceNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
		}
		owned[resource.ResourceID] = true
	}
	filtered := make([]string, 0, len(ids))
	for _, id := range ids {
		if owned[id] {
			filtered = append(filtered, id)
		}
	}
	return filtered, nil
}

func normalizeAssetResourceIDs(input []string) []string {
	ids := make([]string, 0, len(input))
	seen := make(map[string]struct{}, len(input))
	for _, id := range input {
		if strings.TrimSpace(id) == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids
}
