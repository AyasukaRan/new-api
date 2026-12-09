package model

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"gorm.io/gorm"
)

// The financial hour's existing revision fences repairs and mixed-version
// writers. These facts are advisory projections, never an accounting input.
type dashboardLedgerKey struct {
	Minute  int64
	User    string
	Model   string
	Group   string
	Channel int
	Node    string // Empty means an unreceipted log from this database's local node.
}
type dashboardLedgerCell struct {
	Key     dashboardLedgerKey
	Seconds map[int]int64
}
type dashboardLedgerHour struct {
	Version    int
	Source     string
	Complete   bool
	ComputedAt int64
	LogCount   int64
	LastID     int
	Cells      []dashboardLedgerCell
}
type dashboardLedgerWarmRequest struct {
	db   *gorm.DB
	hour int64
}

var dashboardLedgerWarmRequests = make(chan dashboardLedgerWarmRequest, 4096)
var errDashboardLedgerLimit = errors.New("dashboard ledger projection limit exceeded")

// Never wait for statistics from request completion or satellite import.
// A full queue loses only a hint; the existing historical sweep reconciles it.
func requestDashboardLedgerHour(hour int64) {
	if hour < 0 {
		return
	}
	select {
	case dashboardLedgerWarmRequests <- dashboardLedgerWarmRequest{LOG_DB, hour}:
	default:
	}
}

func dashboardLedgerSource() string {
	raw := os.Getenv("DASHBOARD_BUSINESS_SOURCE")
	if raw == "" {
		return ""
	}
	var source DashboardBusinessSource
	if common.UnmarshalJsonStr(raw, &source) != nil || source.Validate() != nil {
		return raw
	}
	encoded, err := common.Marshal(source)
	if err != nil {
		return raw
	}
	return string(encoded)
}

func decodeDashboardLedgerHour(row DashboardFinanceHour) (dashboardLedgerHour, bool) {
	var value dashboardLedgerHour
	if len(row.LedgerPayload) == 0 || len(row.LedgerPayload) > 8<<20 || row.LedgerRevision != row.Revision || common.Unmarshal(row.LedgerPayload, &value) != nil || value.Version != 1 || value.Source != dashboardLedgerSource() || len(value.Cells) > 20000 {
		return value, false
	}
	return value, true
}
func dashboardLedgerHourReady(row DashboardFinanceHour) bool {
	value, ok := decodeDashboardLedgerHour(row)
	return ok && value.Complete
}
func dashboardLedgerCells(hour dashboardLedgerHour) map[dashboardLedgerKey]map[int]int64 {
	cells := make(map[dashboardLedgerKey]map[int]int64, len(hour.Cells))
	for _, cell := range hour.Cells {
		cells[cell.Key] = cell.Seconds
	}
	return cells
}
func addDashboardLedgerLog(cells map[dashboardLedgerKey]map[int]int64, log *Log, node string) error {
	key := dashboardLedgerKey{Minute: log.CreatedAt / 60 * 60, User: log.Username, Model: log.ModelName, Group: log.Group, Channel: log.ChannelId, Node: node}
	if cells[key] == nil {
		cells[key] = make(map[int]int64)
	}
	second := int(log.CreatedAt % 60)
	before := cells[key][second]
	if log.Quota < 0 || int64(log.Quota) > int64(common.MaxWalletQuota)-before || len(cells) > 20000 {
		return errDashboardLedgerLimit
	}
	cells[key][second] = before + int64(log.Quota)
	return nil
}
func encodeDashboardLedgerHour(cells map[dashboardLedgerKey]map[int]int64, complete bool, count int64, lastID int) ([]byte, error) {
	value := dashboardLedgerHour{Version: 1, Source: dashboardLedgerSource(), Complete: complete, ComputedAt: time.Now().UnixMilli(), LogCount: count, LastID: lastID, Cells: make([]dashboardLedgerCell, 0, len(cells))}
	for key, seconds := range cells {
		value.Cells = append(value.Cells, dashboardLedgerCell{key, seconds})
	}
	raw, err := common.Marshal(value)
	if len(raw) > 8<<20 {
		return nil, errDashboardLedgerLimit
	}
	return raw, err
}
func dashboardLedgerReceiptNodes(db *gorm.DB, ids []int) (map[int]string, error) {
	nodes := make(map[int]string)
	if len(ids) == 0 {
		return nodes, nil
	}
	// Standalone deployments without satellite synchronization have no receipt
	// table. It is required whenever the configured source owns remote nodes.
	var source DashboardBusinessSource
	configured := os.Getenv("DASHBOARD_BUSINESS_SOURCE")
	if configured == "" {
		return nodes, nil
	}
	if common.UnmarshalJsonStr(configured, &source) != nil || source.Validate() != nil {
		return nil, ErrDashboardInvalid
	}
	if len(source.Nodes) < 2 && source.LogLocalNode == "" {
		return nodes, nil
	}
	ready, err := DashboardBusinessIndexReady(db.Statement.Context)
	if err != nil {
		return nil, err
	}
	if !ready {
		return nil, ErrDashboardBusinessIndexPreparing
	}
	var receipts []struct {
		TargetID   int
		SourceNode string
	}
	if err := db.Table("satellite_log_receipts").Select("target_id, source_node").Where("kind = 'log' AND target_id > 0 AND target_id IN ?", ids).Scan(&receipts).Error; err != nil {
		return nil, err
	}
	for _, receipt := range receipts {
		if old := nodes[receipt.TargetID]; old != "" && old != receipt.SourceNode {
			return nil, ErrDashboardInvalid
		}
		nodes[receipt.TargetID] = receipt.SourceNode
	}
	return nodes, nil
}
func publishEmptyDashboardLedgerHour(ctx context.Context, hour int64) error {
	var row DashboardFinanceHour
	if err := LOG_DB.WithContext(ctx).Where("hour = ?", hour).First(&row).Error; err != nil {
		return err
	}
	raw, err := encodeDashboardLedgerHour(nil, true, 0, 0)
	if err != nil {
		return err
	}
	// The caller has observed this hour as empty. A subsequent append is picked
	// up by the committed-log hint or the continuous reconciliation sweep.
	db := LOG_DB.WithContext(ctx)
	source := db.Table("logs").Select("1").Where("type = ? AND created_at BETWEEN ? AND ?", LogTypeConsume, hour, hour+3599)
	updated := db.Model(&DashboardFinanceHour{}).Where("hour = ? AND revision = ? AND NOT EXISTS (?)", hour, row.Revision, source).Updates(map[string]any{"ledger_payload": raw, "ledger_revision": row.Revision})
	if updated.Error != nil {
		return updated.Error
	}
	if updated.RowsAffected != 1 {
		return errFinanceHourChanged
	}
	return nil
}

// The management query reads only compact published facts in one snapshot.
// Seconds retained inside minute cells give exact range edges without any raw
// log scan, token/body decoding, or writes on the request path.
func queryDashboardLedger(ctx context.Context, query DashboardQuery, target DashboardTarget) ([]DashboardSeries, DashboardCoverage) {
	coverage := DashboardCoverage{RefID: target.RefID, Metric: target.Metric, Source: "logs", Status: "unavailable", Reason: "ledger_snapshot_pending", Unit: "currency:financial:¥", EffectiveIntervalMS: 1000, SnapshotFrom: query.From, SnapshotTo: query.To}
	empty := []DashboardSeries{{RefID: target.RefID, Metric: target.Metric, Labels: map[string]string{}, Points: []DashboardPoint{{Ts: query.To - 1}}}}
	if target.Hide || !target.Instant || target.TopN != 0 || !DashboardFinanceRollupEnabled() {
		return empty, coverage
	}
	var source DashboardBusinessSource
	if raw := os.Getenv("DASHBOARD_BUSINESS_SOURCE"); raw != "" {
		if common.UnmarshalJsonStr(raw, &source) != nil || source.Validate() != nil || (len(source.Nodes) > 1 && source.LogLocalNode == "") {
			coverage.Reason = "ledger_scope_unavailable"
			return empty, coverage
		}
	} else {
		source = DashboardBusinessSource{ID: "local", Nodes: []string{common.NodeName}, LogLocalNode: common.NodeName}
	}
	if source.LogLocalNode == "" && len(source.Nodes) == 1 {
		source.LogLocalNode = source.Nodes[0]
	}
	for _, node := range target.Filters.Nodes {
		if !slices.Contains(source.Nodes, node) {
			coverage.Reason = "ledger_scope_unavailable"
			return empty, coverage
		}
	}
	if !slices.Contains([]string{"", "user", "model", "group", "channel", "node"}, target.GroupBy) {
		coverage.Reason = "ledger_scope_unavailable"
		return empty, coverage
	}
	start, end := (query.From+999)/1000, (query.To+999)/1000
	if start >= end {
		zero := float64(0)
		empty[0].Points[0].Value = &zero
		coverage.Status, coverage.Reason = "ok", "ledger_snapshot"
		return empty, coverage
	}
	first, last := start/3600*3600, (end-1)/3600*3600
	totals := map[string]int64{}
	now := time.Now().UnixMilli()
	computed := now
	stale := false
	missing := false
	opts := &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	if common.UsingLogDatabase(common.DatabaseTypeSQLite) {
		opts.Isolation = sql.LevelSerializable
	}
	err := LOG_DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for page := first; page <= last; page += 6 * 3600 {
			pageEnd := min(last, page+5*3600)
			var rows []DashboardFinanceHour
			if err := tx.Select("hour, revision, ledger_revision, ledger_payload").Where("hour >= ? AND hour <= ?", page, pageEnd).Find(&rows).Error; err != nil {
				return err
			}
			hours := make(map[int64]DashboardFinanceHour, len(rows))
			for _, row := range rows {
				hours[row.Hour] = row
			}
			for hour := page; hour <= pageEnd; hour += 3600 {
				row, found := hours[hour]
				value, valid := decodeDashboardLedgerHour(row)
				if !found || !valid || !value.Complete {
					requestDashboardLedgerHour(hour)
					missing = true
					continue
				}
				computed = min(computed, value.ComputedAt)
				if hour >= now/3_600_000*3600 {
					if now-value.ComputedAt > 60000 {
						requestDashboardLedgerHour(hour)
					}
					stale = stale || now-value.ComputedAt > 120000
				}
				for _, cell := range value.Cells {
					key := cell.Key
					node := key.Node
					if node == "" {
						node = source.LogLocalNode
					}
					// This is the local authoritative ledger, not a federated source.
					// Unfiltered totals retain retired/new nodes already recorded here.
					if key.Minute < hour || key.Minute >= hour+3600 || key.Minute%60 != 0 {
						return ErrDashboardInvalid
					}
					if key.Minute+60 <= start || key.Minute >= end {
						continue
					}
					if (len(target.Filters.Users) > 0 && !slices.Contains(target.Filters.Users, key.User)) || (len(target.Filters.Models) > 0 && !slices.Contains(target.Filters.Models, key.Model)) || (len(target.Filters.Groups) > 0 && !slices.Contains(target.Filters.Groups, key.Group)) || (len(target.Filters.Channels) > 0 && !slices.Contains(target.Filters.Channels, key.Channel)) || (len(target.Filters.Nodes) > 0 && !slices.Contains(target.Filters.Nodes, node)) {
						continue
					}
					dimension := ""
					switch target.GroupBy {
					case "user":
						dimension = key.User
					case "model":
						dimension = key.Model
					case "group":
						dimension = key.Group
					case "channel":
						dimension = strconv.Itoa(key.Channel)
					case "node":
						dimension = node
					}
					for second, quota := range cell.Seconds {
						if second < 0 || second >= 60 || quota < 0 {
							return ErrDashboardInvalid
						}
						at := key.Minute + int64(second)
						if at < start || at >= end {
							continue
						}
						if quota > int64(common.MaxWalletQuota)-totals[dimension] {
							return errDashboardLedgerLimit
						}
						totals[dimension] += quota
					}
				}
			}
		}
		return nil
	}, opts)
	if err != nil {
		coverage.Reason = "ledger_snapshot_unavailable"
		return empty, coverage
	}
	if missing {
		return empty, coverage
	}
	if len(totals) > 2048 {
		return empty, coverage
	}
	if len(totals) == 0 {
		totals[""] = 0
	}
	coverage.Status, coverage.Reason = "ok", "ledger_snapshot"
	coverage.SnapshotComputedAt = computed
	if stale {
		coverage.Status, coverage.Reason = "partial", "ledger_snapshot_stale"
	}
	dimensions := make([]string, 0, len(totals))
	for dimension := range totals {
		dimensions = append(dimensions, dimension)
	}
	slices.Sort(dimensions)
	series := make([]DashboardSeries, 0, len(totals))
	for _, dimension := range dimensions {
		amount := float64(totals[dimension]) / common.QuotaPerUnit * operation_setting.USDExchangeRate
		if math.IsNaN(amount) || math.IsInf(amount, 0) {
			coverage.Status, coverage.Reason = "unavailable", "ledger_snapshot_unavailable"
			return empty, coverage
		}
		labels := map[string]string{}
		if target.GroupBy != "" {
			labels[target.GroupBy] = dimension
		}
		series = append(series, DashboardSeries{RefID: target.RefID, Metric: target.Metric, Labels: labels, Points: []DashboardPoint{{Ts: query.To - 1, Value: &amount}}})
	}
	return series, coverage
}

// Poll primary keys rather than log bodies: writers and the jobs process may
// be separate. The overlap catches out-of-order commits without depending on
// an in-process notification. The ordinary hourly sweep remains the durable
// reconciliation path for arbitrarily old commits and direct SQL repairs.
func dashboardLedgerChangedHours(ctx context.Context, after int, overlap bool) ([]int64, int, error) {
	db := LOG_DB.WithContext(ctx)
	if after == 0 {
		var latest int
		if err := db.Table("logs").Select("COALESCE(MAX(id),0)").Scan(&latest).Error; err != nil {
			return nil, after, err
		}
		after = max(0, latest-4096)
	}
	lower, limit := after, 1024
	if overlap {
		lower = max(0, after-4096)
		limit = 4096
	}
	var rows []struct {
		ID        int
		CreatedAt int64
		Type      int
	}
	query := db.Table("logs").Select("id, created_at, type").Where("id > ?", lower).Order("id").Limit(limit)
	if overlap {
		query = query.Where("id <= ?", after)
	}
	if err := query.Scan(&rows).Error; err != nil {
		return nil, after, err
	}
	hours := make(map[int64]bool)
	for _, row := range rows {
		if !overlap {
			after = max(after, row.ID)
		}
		if row.Type == LogTypeConsume && row.CreatedAt >= 0 {
			hours[row.CreatedAt/3600*3600] = true
		}
	}
	result := make([]int64, 0, len(hours))
	for hour := range hours {
		result = append(result, hour)
	}
	slices.Sort(result)
	return result, after, nil
}

// Upgrade an already complete cost hour without decoding large metadata or
// rewriting cost entries. Its own bounded cursor survives the worker budget.
func refreshDashboardLedgerOnly(ctx context.Context, state financeHourSource) error {
	db := LOG_DB.WithContext(ctx)
	ledger, valid := decodeDashboardLedgerHour(state.DashboardFinanceHour)
	if !valid {
		ledger = dashboardLedgerHour{}
	}
	cells := dashboardLedgerCells(ledger)
	for {
		type input struct {
			Log        `gorm:"embedded"`
			LegacyTest bool
		}
		var batch []input
		err := db.Table("logs").Select("id, created_at, username, model_name, channel_id, "+db.Statement.Quote("group")+", quota, CASE WHEN COALESCE(token_id, 0) = 0 AND token_name = ? AND content = ? THEN 1 ELSE 0 END AS legacy_test", "模型测试", "模型测试").
			Where("type = ? AND created_at BETWEEN ? AND ? AND id > ? AND id <= ?", LogTypeConsume, state.Hour, state.Hour+3599, ledger.LastID, state.SourceMax).Order("id").Limit(256).Scan(&batch).Error
		if err != nil {
			return err
		}
		ids := make([]int, 0, len(batch))
		for _, log := range batch {
			ids = append(ids, log.Id)
		}
		nodes, err := dashboardLedgerReceiptNodes(db, ids)
		if err != nil {
			return err
		}
		for _, log := range batch {
			ledger.LastID, ledger.LogCount = log.Id, ledger.LogCount+1
			if !log.LegacyTest {
				if err := addDashboardLedgerLog(cells, &log.Log, nodes[log.Id]); err != nil {
					return err
				}
			}
		}
		done := len(batch) == 0 || ledger.LastID >= state.SourceMax
		reset := done && (ledger.LogCount != state.SourceCount || ledger.LastID != state.SourceMax)
		raw, err := encodeDashboardLedgerHour(cells, done && !reset, ledger.LogCount, ledger.LastID)
		if err != nil {
			return err
		}
		if reset {
			raw = nil
		}
		updated := db.Model(&DashboardFinanceHour{}).Where("hour = ? AND revision = ?", state.Hour, state.Revision).
			Updates(map[string]any{"revision": state.Revision + 1, "ledger_payload": raw, "ledger_revision": state.Revision + 1})
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 || reset {
			return errFinanceHourChanged
		}
		state.Revision++
		if done {
			return nil
		}
	}
}
