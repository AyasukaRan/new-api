package model

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/keyusage"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const keyUsageArchivePayloadLimit = 256 << 10

// The primary owns history. Satellites retain only bounded delivery rows until
// a durable primary ACK, then remove the matching Redis snapshot with a CAS.
type KeyUsageArchive struct {
	ID               int64  `gorm:"primaryKey;index:idx_key_usage_archive_retention,priority:2"`
	Identity         string `gorm:"type:varchar(64);uniqueIndex"`
	SourceNode       string `gorm:"type:varchar(64);index:idx_key_usage_archive_query,priority:2"`
	ChannelID        int    `gorm:"index:idx_key_usage_archive_query,priority:1"`
	ReservationID    string `gorm:"type:varchar(160);index:idx_key_usage_archive_query,priority:4"`
	KeyIdentity      string `gorm:"type:varchar(64)"`
	StartedAt        int64  `gorm:"index:idx_key_usage_archive_query,priority:3;index:idx_key_usage_archive_retention,priority:1"`
	Status           string `gorm:"type:varchar(16)"`
	InputTokens      int64
	OutputTokens     int64
	CostUSD          *float64
	CostActual       bool
	TokensEstimated  bool
	Revision         int64
	SnapshotHash     string `gorm:"type:varchar(64)"`
	CostReconciled   bool
	FinishReconciled bool
}

type KeyUsageArchivePayload struct {
	Operation   string                     `json:"operation"`
	ChannelID   int                        `json:"channel_id"`
	Snapshots   []keyusage.ArchiveSnapshot `json:"snapshots,omitempty"`
	Reservation *keyusage.Reservation      `json:"reservation,omitempty"`
	Observation *keyusage.Observation      `json:"observation,omitempty"`
	ID          string                     `json:"id,omitempty"`
	CostUSD     *float64                   `json:"cost_usd,omitempty"`
}

type KeyUsageHistoryStore struct{}

func MigrateKeyUsageArchive(db *gorm.DB) error {
	if common.IsSatellite() {
		return nil
	}
	return db.AutoMigrate(&KeyUsageArchive{})
}

func keyUsageArchiveIdentity(channelID int, id string) string {
	encoded, _ := common.Marshal([]any{channelID, id})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func (row KeyUsageArchive) event() keyusage.Event {
	return keyusage.Event{ID: row.ReservationID, KeyIdentity: row.KeyIdentity, StartedAt: row.StartedAt,
		Status: row.Status, InputTokens: row.InputTokens, OutputTokens: row.OutputTokens,
		CostUSD: row.CostUSD, CostActual: row.CostActual, TokensEstimated: row.TokensEstimated, Revision: row.Revision}
}

func validateKeyUsageArchivePayload(payload KeyUsageArchivePayload) error {
	if payload.ChannelID <= 0 {
		return errors.New("invalid key usage archive channel")
	}
	switch payload.Operation {
	case "archive":
		if len(payload.Snapshots) == 0 || len(payload.Snapshots) > 256 || payload.Reservation != nil || payload.Observation != nil || payload.ID != "" || payload.CostUSD != nil {
			return errors.New("invalid key usage archive batch")
		}
		seen := make(map[string]bool, len(payload.Snapshots))
		for _, snapshot := range payload.Snapshots {
			if err := keyusage.ValidateArchiveSnapshot(snapshot); err != nil {
				return err
			}
			if snapshot.Event.Status == "pending" || snapshot.Event.StartedAt > time.Now().Add(-24*time.Hour+90*time.Second).UnixMilli() || seen[snapshot.Event.ID] {
				return errors.New("invalid key usage archive age or identity")
			}
			seen[snapshot.Event.ID] = true
		}
	case "finish":
		res := payload.Reservation
		if res == nil || res.ChannelID != payload.ChannelID || res.StartedAt <= 0 || res.StartedAt > time.Now().Add(90*time.Second).Unix() || len(payload.Snapshots) != 0 || payload.ID != "" || payload.CostUSD != nil {
			return errors.New("invalid archived key usage settlement")
		}
		if res.StartedAt < time.Now().Add(-30*24*time.Hour).Unix() {
			return keyusage.ErrNotFound
		}
		event := keyusage.Event{ID: res.ID, KeyIdentity: res.KeyIdentity, StartedAt: res.StartedAt * 1000, Status: "released"}
		if observation := payload.Observation; observation != nil {
			event.Status, event.InputTokens, event.OutputTokens = "finished", observation.InputTokens, observation.OutputTokens
			event.CostUSD, event.CostActual, event.TokensEstimated = observation.CostUSD, observation.CostActual, observation.TokensEstimated
		}
		return keyusage.ValidateEvent(event)
	case "correct":
		if payload.ID == "" || len(payload.ID) > 160 || payload.CostUSD == nil || math.IsNaN(*payload.CostUSD) || math.IsInf(*payload.CostUSD, 0) || *payload.CostUSD < 0 || *payload.CostUSD > keyusage.MaxCostUSD || len(payload.Snapshots) != 0 || payload.Reservation != nil || payload.Observation != nil {
			return errors.New("invalid archived key usage cost")
		}
		for _, char := range payload.ID {
			if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '-' || char == '_' || char == ':') {
				return errors.New("invalid archived key usage identity")
			}
		}
	default:
		return errors.New("unsupported key usage archive operation")
	}
	return nil
}

// ImportKeyUsageArchive accepts only the authenticated sender's source identity.
// The unique attempt identity also serves as the idempotent import receipt.
func ImportKeyUsageArchive(ctx context.Context, sourceNode string, payload KeyUsageArchivePayload) error {
	if common.IsSatellite() || DB == nil || !validSatelliteNodeID(sourceNode) || sourceNode != "primary" && strings.EqualFold(sourceNode, "primary") {
		return keyusage.ErrUnavailable
	}
	if err := validateKeyUsageArchivePayload(payload); err != nil {
		return err
	}
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if payload.Operation != "archive" {
			return settleArchivedKeyUsage(tx, sourceNode, payload)
		}
		for _, snapshot := range payload.Snapshots {
			event := snapshot.Event
			encoded, err := common.Marshal(event)
			if err != nil {
				return err
			}
			digest := sha256.Sum256(encoded)
			row := KeyUsageArchive{Identity: keyUsageArchiveIdentity(payload.ChannelID, event.ID), SourceNode: sourceNode,
				ChannelID: payload.ChannelID, ReservationID: event.ID, KeyIdentity: event.KeyIdentity, StartedAt: event.StartedAt,
				Status: event.Status, InputTokens: event.InputTokens, OutputTokens: event.OutputTokens,
				CostUSD: event.CostUSD, CostActual: event.CostActual, TokensEstimated: event.TokensEstimated,
				Revision: event.Revision, SnapshotHash: hex.EncodeToString(digest[:])}
			created := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
			if created.Error != nil {
				return created.Error
			}
			var current KeyUsageArchive
			if err := lockForUpdate(tx).Where("identity = ?", row.Identity).Take(&current).Error; err != nil {
				return err
			}
			if current.SourceNode != sourceNode || current.ChannelID != payload.ChannelID || current.ReservationID != event.ID || current.KeyIdentity != event.KeyIdentity || current.StartedAt != event.StartedAt {
				return keyusage.ErrConflict
			}
			if current.Revision > event.Revision {
				continue
			}
			if current.Revision == event.Revision {
				if current.SnapshotHash != row.SnapshotHash {
					return keyusage.ErrConflict
				}
				continue
			}
			updates := map[string]any{"revision": event.Revision, "snapshot_hash": row.SnapshotHash}
			if !current.FinishReconciled {
				if current.Status == "finished" && event.Status != "finished" {
					return keyusage.ErrConflict
				}
				updates["status"], updates["input_tokens"], updates["output_tokens"] = event.Status, event.InputTokens, event.OutputTokens
				updates["tokens_estimated"] = event.TokensEstimated
			}
			if !current.CostReconciled && (!current.FinishReconciled || event.CostActual) {
				if current.CostActual && !event.CostActual {
					return keyusage.ErrConflict
				}
				updates["cost_usd"], updates["cost_actual"] = event.CostUSD, event.CostActual
			}
			if err := tx.Model(&current).Updates(updates).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func settleArchivedKeyUsage(tx *gorm.DB, sourceNode string, payload KeyUsageArchivePayload) error {
	id := payload.ID
	if payload.Reservation != nil {
		id = payload.Reservation.ID
	}
	var row KeyUsageArchive
	if err := lockForUpdate(tx).Where("identity = ?", keyUsageArchiveIdentity(payload.ChannelID, id)).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// A supplier bill can arrive before the satellite archive. Keep its
			// durable retry marker instead of treating absent history as settled.
			return keyusage.ErrUnavailable
		}
		return err
	}
	if row.ChannelID != payload.ChannelID || row.ReservationID != id || sourceNode != "" && row.SourceNode != sourceNode {
		return keyusage.ErrConflict
	}
	if payload.Operation == "correct" {
		return tx.Model(&row).Updates(map[string]any{"cost_usd": *payload.CostUSD, "cost_actual": true, "cost_reconciled": true}).Error
	}
	res := payload.Reservation
	if row.KeyIdentity != res.KeyIdentity || row.StartedAt/1000 != res.StartedAt {
		return keyusage.ErrConflict
	}
	if row.Status == "finished" || payload.Observation == nil {
		return nil
	}
	observation := payload.Observation
	updates := map[string]any{"status": "finished", "input_tokens": observation.InputTokens, "output_tokens": observation.OutputTokens, "tokens_estimated": observation.TokensEstimated, "finish_reconciled": true}
	if !row.CostActual {
		updates["cost_usd"], updates["cost_actual"] = observation.CostUSD, observation.CostActual
	}
	return tx.Model(&row).Updates(updates).Error
}

func (KeyUsageHistoryStore) Query(ctx context.Context, channelID int, fromMS, toMS int64, after keyusage.Cursor, limit int) (keyusage.HistoryPage, error) {
	page := keyusage.HistoryPage{Events: []keyusage.Event{}, Next: after, Done: true}
	if common.IsSatellite() || DB == nil {
		return page, keyusage.ErrUnavailable
	}
	if channelID <= 0 || fromMS < 0 || toMS <= fromMS || limit <= 0 || limit > 512 {
		return page, errors.New("invalid key usage history query")
	}
	query := DB.WithContext(ctx).Model(&KeyUsageArchive{}).Where("channel_id = ? AND source_node = ?", channelID, "primary")
	var first struct{ StartedAt *int64 }
	if err := query.Session(&gorm.Session{}).Select("MIN(started_at) AS started_at").Scan(&first).Error; err != nil {
		return page, err
	}
	if first.StartedAt != nil {
		page.ObservedSince = *first.StartedAt
	}
	idColumn := "reservation_id COLLATE BINARY"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		idColumn = `reservation_id COLLATE "C"`
	} else if common.UsingMainDatabase(common.DatabaseTypeMySQL) {
		idColumn = "BINARY reservation_id"
	}
	query = query.Where("started_at > ? AND started_at <= ?", fromMS, toMS)
	if after.ID != "" {
		query = query.Where("started_at > ? OR (started_at = ? AND "+idColumn+" > ?)", after.StartedAt, after.StartedAt, after.ID)
	}
	var rows []KeyUsageArchive
	if err := query.Order("started_at").Order(idColumn).Limit(limit + 1).Find(&rows).Error; err != nil {
		return page, err
	}
	page.Done = len(rows) <= limit
	for _, row := range rows[:min(len(rows), limit)] {
		page.Events = append(page.Events, row.event())
		page.Next = keyusage.Cursor{StartedAt: row.StartedAt, ID: row.ReservationID}
	}
	return page, nil
}

func (KeyUsageHistoryStore) Finish(ctx context.Context, res *keyusage.Reservation, observation *keyusage.Observation) error {
	if res == nil {
		return keyusage.ErrConflict
	}
	payload := KeyUsageArchivePayload{Operation: "finish", ChannelID: res.ChannelID, Reservation: res, Observation: observation}
	if common.IsSatellite() {
		if res.StartedAt > time.Now().Add(-24*time.Hour).Unix() {
			return keyusage.ErrNotFound
		}
		return queueKeyUsageArchivePayload(ctx, payload)
	}
	return ImportKeyUsageArchive(ctx, "primary", payload)
}

func (KeyUsageHistoryStore) CorrectCost(ctx context.Context, channelID int, id string, costUSD float64) error {
	payload := KeyUsageArchivePayload{Operation: "correct", ChannelID: channelID, ID: id, CostUSD: &costUSD}
	if err := validateKeyUsageArchivePayload(payload); err != nil {
		return err
	}
	if common.IsSatellite() {
		// Supplier invoice repair runs on the primary. Without an archived
		// baseline this node cannot safely queue an indefinitely retrying update.
		return keyusage.ErrUnavailable
	}
	if DB == nil {
		return keyusage.ErrUnavailable
	}
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return settleArchivedKeyUsage(tx, "", payload)
	})
}

func QueueKeyUsageArchive(ctx context.Context, channelID int, snapshots []keyusage.ArchiveSnapshot) error {
	return queueKeyUsageArchivePayload(ctx, KeyUsageArchivePayload{Operation: "archive", ChannelID: channelID, Snapshots: snapshots})
}

func queueKeyUsageArchivePayload(ctx context.Context, payload KeyUsageArchivePayload) error {
	if !common.IsSatellite() || LOG_DB == nil || common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return keyusage.ErrUnavailable
	}
	if err := validateKeyUsageArchivePayload(payload); err != nil {
		return err
	}
	encoded, err := common.Marshal(payload)
	if err != nil || len(encoded) > keyUsageArchivePayloadLimit {
		return keyusage.ErrLimit
	}
	digest := sha256.Sum256(encoded)
	sourceID := hex.EncodeToString(digest[:])
	node := common.SatelliteNodeID()
	if !validSatelliteNodeID(node) || strings.EqualFold(node, "primary") {
		return keyusage.ErrConflict
	}
	return satelliteLogStore(LOG_DB).WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		guard := SatelliteLogReceipt{SourceNode: node, Kind: "key_usage_lock", SourceID: "queue"}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&guard).Error; err != nil {
			return err
		}
		// A row write serializes this small queue across overlapping processes
		// on every supported log DB, without holding a lock across Redis or HTTP.
		if err := tx.Model(&SatelliteLogReceipt{}).Where("source_node = ? AND kind = ? AND source_id = ?", node, guard.Kind, guard.SourceID).Update("created_at", time.Now().Unix()).Error; err != nil {
			return err
		}
		var existing []int64
		if err := tx.Model(&SatelliteLogOutbox{}).Where("kind = ? AND source_id = ?", "key_usage", sourceID).Limit(1).Pluck("id", &existing).Error; err != nil || len(existing) > 0 {
			return err
		}
		var full []int64
		if err := tx.Model(&SatelliteLogOutbox{}).Where("kind = ?", "key_usage").Order("id").Offset(63).Limit(1).Pluck("id", &full).Error; err != nil {
			return err
		}
		if len(full) > 0 {
			return keyusage.ErrLimit
		}
		priority, capacity := 1, 48
		if payload.Operation == "finish" {
			priority, capacity = 0, 16
		}
		var occupied []int64
		if err := tx.Model(&SatelliteLogOutbox{}).Where("kind = ? AND priority = ?", "key_usage", priority).Order("id").Offset(capacity-1).Limit(1).Pluck("id", &occupied).Error; err != nil {
			return err
		}
		if len(occupied) > 0 {
			return keyusage.ErrLimit
		}
		return tx.Create(&SatelliteLogOutbox{Kind: "key_usage", SourceID: sourceID, Payload: string(encoded), Priority: priority, CreatedAt: time.Now().Unix()}).Error
	})
}

func DecodeKeyUsageArchiveEvent(event SatelliteLogEvent) (KeyUsageArchivePayload, error) {
	var payload KeyUsageArchivePayload
	if event.Kind != "key_usage" || event.ID <= 0 || len(event.Payload) == 0 || len(event.Payload) > keyUsageArchivePayloadLimit || event.TracePayloadTemplate != "" {
		return payload, errors.New("invalid key usage delivery")
	}
	digest := sha256.Sum256(event.Payload)
	if event.SourceID != hex.EncodeToString(digest[:]) {
		return payload, keyusage.ErrConflict
	}
	if err := common.Unmarshal(event.Payload, &payload); err != nil {
		return payload, errors.New("invalid key usage delivery payload")
	}
	return payload, validateKeyUsageArchivePayload(payload)
}

// The caller has verified the primary ACK and completed the Redis CAS. Matching
// the immutable row prevents a stale acknowledgement from deleting another batch.
func AcknowledgeKeyUsageArchiveEvent(ctx context.Context, event SatelliteLogEvent) error {
	payload, err := DecodeKeyUsageArchiveEvent(event)
	if err != nil && !(errors.Is(err, keyusage.ErrNotFound) && payload.Operation == "finish") {
		return err
	}
	return satelliteLogStore(LOG_DB).WithContext(ctx).Where("id = ? AND kind = ? AND source_id = ? AND payload = ?", event.ID, "key_usage", event.SourceID, string(event.Payload)).Delete(&SatelliteLogOutbox{}).Error
}

// Keep the existing 30-day reporting horizon. A live invoice repair conservatively
// protects its channel until reconciliation; expired retry markers do not pin it.
func PruneKeyUsageArchive(ctx context.Context, limit int) (int, error) {
	if common.IsSatellite() || DB == nil {
		return 0, keyusage.ErrUnavailable
	}
	if limit <= 0 || limit > 256 {
		return 0, errors.New("invalid key usage archive cleanup limit")
	}
	cutoff := time.Now().Add(-30 * 24 * time.Hour).Unix()
	query := DB.WithContext(ctx).Model(&KeyUsageArchive{}).Where("started_at < ?", cutoff*1000)
	if Sub2APIStorageReady() {
		table := DB.NamingStrategy.TableName("key_usage_archives")
		pending := DB.Model(&Sub2APIBill{}).Select("1").Where("channel_id = ? AND next_sync_at > 0 AND created_at >= ?", clause.Column{Table: table, Name: "channel_id"}, cutoff)
		query = query.Where("NOT EXISTS (?)", pending)
	}
	var ids []int64
	if err := query.Session(&gorm.Session{}).Order("started_at").Order("id").Limit(limit).Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
		return 0, err
	}
	result := query.Where("id IN ?", ids).Delete(&KeyUsageArchive{})
	return int(result.RowsAffected), result.Error
}
