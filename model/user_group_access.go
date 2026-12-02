package model

import (
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Restricted with an empty list denies all groups; inherit removes the account
// override and leaves its existing group permissions in control.
type UserGroupAccess struct {
	Mode   string   `json:"mode"`
	Groups []string `json:"groups"`
}

// UpdateUserGroupAccessWithTx merges one validated account policy into the
// stored option, atomically with the caller's user/auth-version update.
func UpdateUserGroupAccessWithTx(tx *gorm.DB, userID int, access UserGroupAccess) (bool, error) {
	option := Option{Key: ratio_setting.UserAllowedGroupsOption, Value: "{}"}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&option).Error; err != nil {
		return false, err
	}
	if err := lockForUpdate(tx).Where(&Option{Key: option.Key}).First(&option).Error; err != nil {
		return false, err
	}
	if err := ratio_setting.CheckUserAllowedGroups([]byte(option.Value)); err != nil {
		return false, err
	}
	var policies map[int][]string
	if err := common.UnmarshalJsonStr(option.Value, &policies); err != nil {
		return false, err
	}
	previous, restricted := policies[userID]
	slices.Sort(previous)
	if access.Mode == "inherit" {
		if !restricted {
			return false, nil
		}
		delete(policies, userID)
	} else {
		if restricted && slices.Equal(previous, access.Groups) {
			return false, nil
		}
		policies[userID] = access.Groups
	}
	encoded, err := common.Marshal(policies)
	if err != nil {
		return false, err
	}
	if err := tx.Model(&option).Update("value", string(encoded)).Error; err != nil {
		return false, err
	}
	return true, bumpSyncTopic(tx, SyncTopicOptions)
}

// PublishUserGroupAccess reads committed state under the same publication lock
// as bulk option edits and periodic reloads; never publish a stale precommit map.
func PublishUserGroupAccess() error {
	requestRulesMutationMu.Lock()
	defer requestRulesMutationMu.Unlock()
	var option Option
	if err := DB.Where(&Option{Key: ratio_setting.UserAllowedGroupsOption}).First(&option).Error; err != nil {
		return err
	}
	return updateOptionMap(option.Key, option.Value)
}
