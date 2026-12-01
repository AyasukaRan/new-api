package model

import (
	"context"
	"errors"
	"math"
	"os"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrDailyQuotaExceeded = errors.New("Daily billing limit exceeded")
var ErrDailyQuotaUserDeleted = errors.New("Daily billing user no longer exists")
var ErrDailyQuotaUnavailable = errors.New("Daily billing limit is unavailable")
var ErrDailyQuotaInitializing = errors.New("Daily usage is initializing; try again shortly")

// These records belong to the primary, rather than replicated wallet balances.
// The request's date never changes when a stream or asynchronous job settles.
type UserDailyQuota struct {
	UserID   int   `gorm:"primaryKey;autoIncrement:false"`
	Day      int64 `gorm:"primaryKey;autoIncrement:false"`
	Used     int64
	Reserved int64
}

type DailyQuotaRequest struct {
	NodeID    string `gorm:"primaryKey;type:varchar(64)"`
	RequestID string `gorm:"primaryKey;type:varchar(128)"`
	UserID    int    `gorm:"index:idx_daily_quota_user_day,priority:1"`
	Day       int64  `gorm:"index:idx_daily_quota_user_day,priority:2"`
	Revision  int64
	Action    string `gorm:"type:varchar(16)"`
	Amount    int64
	Reserved  int64
	Retain    bool
}

type DailyQuotaOperation struct {
	RequestID string `json:"request_id"`
	UserID    int    `json:"user_id"`
	StartedAt int64  `json:"started_at"`
	Revision  int64  `json:"revision"`
	Action    string `json:"action"`
	Amount    int64  `json:"amount"`
	Retain    bool   `json:"retain,omitempty"`
}

type DailyQuotaResult struct {
	RequestID string `json:"request_id"`
	Revision  int64  `json:"revision"`
	Code      string `json:"code,omitempty"`
}

// One durable latest operation per request bounds retries and makes a delayed
// settlement/release supersede any previous operation from the same node.
type DailyQuotaOutbox struct {
	RequestID string `gorm:"primaryKey;type:varchar(128)"`
	UserID    int
	StartedAt int64
	Revision  int64
	Action    string `gorm:"type:varchar(16)"`
	Amount    int64
	Pending   bool `gorm:"index:idx_daily_quota_pending"`
	Retain    bool
}

type DailyQuotaHistoryState struct {
	NodeID        string `gorm:"primaryKey;type:varchar(64)"`
	ReadyDay      int64
	ConfigVersion int64
}

func DailyQuotaDay(timestamp int64) int64 { return (timestamp+8*3600)/86400*86400 - 8*3600 }

func DailyQuotaNodeID() string {
	if common.IsSatellite() {
		return common.SatelliteNodeID()
	}
	// Blue/green primary processes share one ledger; their display node names
	// must not create a second settlement identity after a process handover.
	return "primary"
}

func GetDailyQuotaLimit(ctx context.Context, userID int) (int64, error) {
	var user User
	err := DB.WithContext(ctx).Select("id", "daily_quota_limit").First(&user, userID).Error
	return int64(user.DailyQuotaLimit), err
}

func dailyQuotaReady(tx *gorm.DB, day, version int64) error {
	nodes := []string{DailyQuotaNodeID()}
	var peers map[string]string
	if value := os.Getenv("SATELLITE_SYNC_NODES"); value != "" {
		if common.UnmarshalJsonStr(value, &peers) != nil {
			return ErrDailyQuotaUnavailable
		}
		for node := range peers {
			nodes = append(nodes, node)
		}
	}
	var count int64
	if err := tx.Model(&DailyQuotaHistoryState{}).Where("node_id IN ? AND ready_day >= ? AND config_version >= ?", nodes, day, version).Count(&count).Error; err != nil {
		return err
	}
	if count != int64(len(nodes)) {
		return ErrDailyQuotaInitializing
	}
	return nil
}

func ValidateDailyQuotaOperation(op DailyQuotaOperation) error {
	if op.RequestID == "" || len(op.RequestID) > 128 || op.UserID <= 0 || op.StartedAt <= 0 || op.StartedAt > time.Now().Unix()+90 || op.Revision <= 0 || op.Revision == math.MaxInt64 {
		return ErrDailyQuotaUnavailable
	}
	if op.Amount > common.MaxWalletQuota || op.Amount < -common.MaxWalletQuota {
		return ErrDailyQuotaUnavailable
	}
	switch op.Action {
	case "reserve", "observe", "settle", "release":
		if op.Amount < 0 || (op.Action == "release" && op.Amount != 0) {
			return ErrDailyQuotaUnavailable
		}
	case "history":
	default:
		return ErrDailyQuotaUnavailable
	}
	return nil
}

// The existing user row serializes creation of a new day's budget on every
// dialect, including simultaneous first requests from different nodes.
func ApplyDailyQuotaOperation(ctx context.Context, nodeID string, op DailyQuotaOperation) error {
	if nodeID == "" || len(nodeID) > 64 || ValidateDailyQuotaOperation(op) != nil {
		return ErrDailyQuotaUnavailable
	}
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var user User
		if err := lockForUpdate(tx.Unscoped()).Select("id", "daily_quota_limit", "daily_quota_revision").First(&user, op.UserID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) && op.Action != "reserve" {
				return ErrDailyQuotaUserDeleted
			}
			return err
		}
		var previous DailyQuotaRequest
		found := tx.Where("node_id = ? AND request_id = ?", nodeID, op.RequestID).Limit(1).Find(&previous)
		if found.Error != nil {
			return found.Error
		}
		day := DailyQuotaDay(op.StartedAt)
		if found.RowsAffected == 0 && day < DailyQuotaDay(time.Now().Unix())-30*86400 && !op.Retain {
			return nil
		}
		if found.RowsAffected > 0 {
			if previous.UserID != op.UserID || previous.Day != day {
				return ErrDailyQuotaUnavailable
			}
			if previous.Revision > op.Revision {
				return nil
			}
			if previous.Revision == op.Revision {
				if previous.Action != op.Action || previous.Amount != op.Amount {
					return ErrDailyQuotaUnavailable
				}
				return nil
			}
			if (op.Action == "reserve" || op.Action == "observe") && previous.Action != "reserve" && previous.Action != "observe" {
				return ErrDailyQuotaUnavailable
			}
		}
		budget := UserDailyQuota{UserID: op.UserID, Day: day}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&budget).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ? AND day = ?", op.UserID, day).First(&budget).Error; err != nil {
			return err
		}
		oldUsed := previous.Amount
		if previous.Action == "reserve" || previous.Action == "observe" {
			oldUsed = 0
		}
		used, reserved := op.Amount, int64(0)
		if op.Action == "reserve" || op.Action == "observe" {
			used, reserved = 0, op.Amount
		}
		usedDelta, reservedDelta := used-oldUsed, reserved-previous.Reserved
		if op.Action == "reserve" && user.DailyQuotaLimit > 0 {
			readyErr := dailyQuotaReady(tx, DailyQuotaDay(time.Now().Unix()), user.DailyQuotaRevision)
			if readyErr != nil && !errors.Is(readyErr, ErrDailyQuotaInitializing) {
				return readyErr
			}
			// Historical accounting must not interrupt live requests. Preserve
			// their reservations and actual charges while the limit initializes;
			// enforce it for new admissions after all nodes are ready.
			if readyErr == nil {
				limit := int64(user.DailyQuotaLimit)
				if budget.Used >= limit || budget.Reserved > limit-budget.Used || reservedDelta > limit-budget.Used-budget.Reserved {
					return ErrDailyQuotaExceeded
				}
			}
		}
		if usedDelta > 0 && budget.Used > common.MaxWalletQuota-usedDelta || usedDelta < 0 && budget.Used < -common.MaxWalletQuota-usedDelta || reservedDelta > 0 && budget.Reserved > common.MaxWalletQuota-reservedDelta || budget.Reserved+reservedDelta < 0 {
			return ErrDailyQuotaUnavailable
		}
		budget.Used += usedDelta
		budget.Reserved += reservedDelta
		if err := tx.Model(&UserDailyQuota{}).Where("user_id = ? AND day = ?", op.UserID, day).Updates(map[string]any{"used": budget.Used, "reserved": budget.Reserved}).Error; err != nil {
			return err
		}
		record := DailyQuotaRequest{NodeID: nodeID, RequestID: op.RequestID, UserID: op.UserID, Day: day, Revision: op.Revision, Action: op.Action, Amount: op.Amount, Reserved: reserved, Retain: op.Retain || previous.Retain}
		return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "node_id"}, {Name: "request_id"}}, DoUpdates: clause.AssignmentColumns([]string{"revision", "action", "amount", "reserved", "retain"})}).Create(&record).Error
	})
}

func StageDailyQuotaOperation(ctx context.Context, requestID string, userID int, startedAt int64, action string, amount int64, retain ...bool) (DailyQuotaOperation, error) {
	op := DailyQuotaOperation{RequestID: requestID, UserID: userID, StartedAt: startedAt, Revision: 1, Action: action, Amount: amount}
	if len(retain) > 0 {
		op.Retain = retain[0]
	}
	if err := ValidateDailyQuotaOperation(op); err != nil {
		return op, err
	}
	err := DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var user User
		if err := lockForUpdate(tx.Unscoped()).Select("id").First(&user, userID).Error; err != nil {
			return err
		}
		var previous DailyQuotaOutbox
		result := tx.Where("request_id = ?", requestID).Limit(1).Find(&previous)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected > 0 {
			if previous.UserID != userID || DailyQuotaDay(previous.StartedAt) != DailyQuotaDay(startedAt) {
				return ErrDailyQuotaUnavailable
			}
			op.Retain = op.Retain || previous.Retain
			if previous.Action == action && previous.Amount == amount && previous.Retain == op.Retain {
				op.Revision = previous.Revision
				return nil
			}
			if previous.Revision >= math.MaxInt64-1 {
				return ErrDailyQuotaUnavailable
			}
			op.Revision = previous.Revision + 1
		}
		row := DailyQuotaOutbox{RequestID: requestID, UserID: userID, StartedAt: startedAt, Revision: op.Revision, Action: action, Amount: amount, Pending: action != "reserve", Retain: op.Retain}
		return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "request_id"}}, DoUpdates: clause.AssignmentColumns([]string{"revision", "action", "amount", "pending", "retain"})}).Create(&row).Error
	})
	return op, err
}

func PendingDailyQuotaOperations(ctx context.Context, limit int) ([]DailyQuotaOperation, error) {
	var rows []DailyQuotaOutbox
	err := DB.WithContext(ctx).Where("pending = ?", true).Order("started_at, request_id").Limit(min(max(limit, 1), 64)).Find(&rows).Error
	ops := make([]DailyQuotaOperation, 0, len(rows))
	for _, row := range rows {
		ops = append(ops, DailyQuotaOperation{RequestID: row.RequestID, UserID: row.UserID, StartedAt: row.StartedAt, Revision: row.Revision, Action: row.Action, Amount: row.Amount, Retain: row.Retain})
	}
	return ops, err
}

func AcknowledgeDailyQuotaOperation(ctx context.Context, requestID string, revision int64) error {
	return DB.WithContext(ctx).Model(&DailyQuotaOutbox{}).Where("request_id = ? AND revision = ?", requestID, revision).Update("pending", false).Error
}

func MarkDailyQuotaHistoryReady(ctx context.Context, nodeID string, day int64, version ...int64) error {
	if nodeID == "" || len(nodeID) > 64 || day != DailyQuotaDay(time.Now().Unix()) {
		return ErrDailyQuotaUnavailable
	}
	value := int64(0)
	if len(version) > 0 {
		value = version[0]
	}
	if value < 0 {
		return ErrDailyQuotaUnavailable
	}
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row := DailyQuotaHistoryState{NodeID: nodeID}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
			return err
		}
		if err := lockForUpdate(tx).Where("node_id = ?", nodeID).First(&row).Error; err != nil {
			return err
		}
		return tx.Model(&DailyQuotaHistoryState{}).Where("node_id = ?", nodeID).Updates(map[string]any{"ready_day": max(row.ReadyDay, day), "config_version": max(row.ConfigVersion, value)}).Error
	})
}

// Existing logs use completion time; this one-time compatibility projection
// retains every consume/refund event. Receipts identify imported originals,
// unlike request IDs, which are absent on old task adjustment records.
func PrepareDailyQuotaHistory(ctx context.Context) (bool, error) {
	if LOG_DB == nil || common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return false, ErrDailyQuotaUnavailable
	}
	node := DailyQuotaNodeID()
	var rows []Log
	query := LOG_DB.WithContext(ctx).Select("id", "user_id", "created_at", "type", "quota", "daily_quota_recorded", "daily_quota_operation_id", "daily_quota_started_at", "daily_quota_action").Where("user_id > 0 AND type IN ? AND (daily_quota_recorded = ? OR daily_quota_recorded IS NULL)", []int{LogTypeConsume, LogTypeRefund}, false)
	if err := query.Session(&gorm.Session{}).Where("daily_quota_started_at > 0").Order("id").Limit(256).Find(&rows).Error; err != nil {
		return false, err
	}
	if len(rows) < 256 {
		var legacy []Log
		if err := query.Session(&gorm.Session{}).Where("created_at >= ? AND quota <> 0 AND (daily_quota_started_at IS NULL OR daily_quota_started_at = ?)", DailyQuotaDay(time.Now().Unix()), 0).Order("id").Limit(256 - len(rows)).Find(&legacy).Error; err != nil {
			return false, err
		}
		rows = append(rows, legacy...)
	}
	receipts := make(map[int]SatelliteLogReceipt)
	if !common.IsSatellite() && !common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		ids := make([]int, 0, len(rows))
		for _, row := range rows {
			if !row.DailyQuotaRecorded {
				ids = append(ids, row.Id)
			}
		}
		if len(ids) > 0 {
			var imported []SatelliteLogReceipt
			if err := LOG_DB.WithContext(ctx).Select("source_node", "source_id", "target_id").Where("kind = ? AND target_id IN ?", "log", ids).Find(&imported).Error; err != nil {
				return false, err
			}
			for _, receipt := range imported {
				receipts[receipt.TargetID] = receipt
			}
		}
	}
	for _, row := range rows {
		sourceNode, sourceID := node, strconv.Itoa(row.Id)
		if receipt, ok := receipts[row.Id]; ok {
			sourceNode, sourceID = receipt.SourceNode, receipt.SourceID
		}
		amount := int64(row.Quota)
		if row.Type == LogTypeRefund {
			amount = -amount
		}
		op := DailyQuotaOperation{RequestID: "history:" + sourceID, UserID: row.UserId, StartedAt: row.CreatedAt, Revision: 1, Action: "history", Amount: amount}
		if row.DailyQuotaOperationID != "" && row.DailyQuotaStartedAt > 0 && (row.DailyQuotaAction == "settle" || row.DailyQuotaAction == "history") {
			op.RequestID, op.StartedAt, op.Action = row.DailyQuotaOperationID, row.DailyQuotaStartedAt, row.DailyQuotaAction
			// A final financial log is stronger than a delayed admission or
			// partial observation. Later task adjustments are separate deltas.
			if op.Action == "settle" {
				op.Revision = math.MaxInt64 - 1
			}
			op.Retain = true
		}
		if common.IsSatellite() {
			if _, err := StageDailyQuotaOperation(ctx, op.RequestID, op.UserID, op.StartedAt, op.Action, op.Amount, op.Retain); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return false, err
			}
		} else {
			var localRevision int64
			if sourceNode == node && row.DailyQuotaOperationID != "" {
				staged, err := StageDailyQuotaOperation(ctx, op.RequestID, op.UserID, op.StartedAt, op.Action, op.Amount, op.Retain)
				if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
					return false, err
				}
				if err == nil {
					localRevision = staged.Revision
				}
			}
			if err := ApplyDailyQuotaOperation(ctx, sourceNode, op); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) && !errors.Is(err, ErrDailyQuotaUserDeleted) {
				return false, err
			}
			if localRevision > 0 {
				if err := AcknowledgeDailyQuotaOperation(ctx, op.RequestID, localRevision); err != nil {
					return false, err
				}
			}
		}

		// A separate log DB cannot share the ledger transaction. Mark only after
		// the idempotent ledger/outbox commit; retrying this write is safe.
		if err := LOG_DB.WithContext(ctx).Model(&Log{}).Where("id = ?", row.Id).Update("daily_quota_recorded", true).Error; err != nil {
			return false, err
		}
	}
	return len(rows) < 256, nil
}

// Keep pending work and asynchronous-task identities. Ordinary completed request
// identities expire after 30 days; old replays without an existing reservation
// cannot recreate a charge. Daily aggregates are tiny and remain available.
func CleanupDailyQuotaRecords(ctx context.Context) error {
	cutoff := DailyQuotaDay(time.Now().Unix()) - 30*86400
	terminal := []string{"settle", "release", "history"}
	var outbox []DailyQuotaOutbox
	if err := DB.WithContext(ctx).Select("request_id").Where("pending = ? AND retain = ? AND started_at < ? AND action IN ?", false, false, cutoff, terminal).Limit(250).Find(&outbox).Error; err != nil {
		return err
	}
	ids := make([]string, 0, len(outbox))
	for _, row := range outbox {
		ids = append(ids, row.RequestID)
	}
	if len(ids) > 0 {
		if err := DB.WithContext(ctx).Where("request_id IN ? AND pending = ? AND retain = ? AND started_at < ? AND action IN ?", ids, false, false, cutoff, terminal).Delete(&DailyQuotaOutbox{}).Error; err != nil {
			return err
		}
	}
	var records []DailyQuotaRequest
	if err := DB.WithContext(ctx).Select("node_id", "request_id").Where("retain = ? AND day < ? AND action IN ?", false, cutoff, terminal).Limit(250).Find(&records).Error; err != nil {
		return err
	}
	nodes := make(map[string][]string)
	for _, row := range records {
		nodes[row.NodeID] = append(nodes[row.NodeID], row.RequestID)
	}
	for node, ids := range nodes {
		if err := DB.WithContext(ctx).Where("node_id = ? AND request_id IN ? AND retain = ? AND day < ? AND action IN ?", node, ids, false, cutoff, terminal).Delete(&DailyQuotaRequest{}).Error; err != nil {
			return err
		}
	}
	return nil
}

func DailyQuotaConfigurationVersion(ctx context.Context) (int64, error) {
	var version int64
	err := DB.WithContext(ctx).Unscoped().Model(&User{}).Select("COALESCE(MAX(daily_quota_revision),0)").Scan(&version).Error
	return version, err
}

func nextDailyQuotaConfigurationVersion(tx *gorm.DB) (int64, error) {
	row := DailyQuotaHistoryState{NodeID: "_config"}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
		return 0, err
	}
	if err := lockForUpdate(tx).Where("node_id = ?", row.NodeID).First(&row).Error; err != nil {
		return 0, err
	}
	if row.ConfigVersion >= math.MaxInt64-1 {
		return 0, ErrDailyQuotaUnavailable
	}
	row.ConfigVersion++
	return row.ConfigVersion, tx.Model(&DailyQuotaHistoryState{}).Where("node_id = ?", row.NodeID).Update("config_version", row.ConfigVersion).Error
}

// Optional request logging can be disabled, but a failed terminal budget write
// still needs a minimal financial recovery record without prompts or headers.
func recordDailyQuotaRecoveryLog(userID, quota, logType int, operation *DailyQuotaOperation) {
	if operation == nil || operation.RequestID == "" {
		return
	}
	row := &Log{UserId: userID, CreatedAt: time.Now().Unix(), Type: logType, Quota: quota, DailyQuotaOperationID: operation.RequestID, DailyQuotaStartedAt: operation.StartedAt, DailyQuotaAction: operation.Action}
	if err := createLog(row); err != nil {
		common.SysError("daily billing recovery log could not be persisted")
	}
}
