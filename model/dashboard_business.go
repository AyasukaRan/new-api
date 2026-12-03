package model

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

var ErrDashboardBusinessIndexPreparing = errors.New("dashboard business index is not ready")

func DashboardBusinessIndexReady(ctx context.Context) (bool, error) {
	db := LOG_DB.WithContext(ctx)
	table := db.NamingStrategy.TableName("satellite_log_receipts")
	index := db.NamingStrategy.IndexName(table, "kind_target_node")
	if common.UsingLogDatabase(common.DatabaseTypePostgreSQL) {
		index = db.NamingStrategy.IndexName(table, "log_target_node")
		var valid bool
		err := db.Raw("SELECT COALESCE((SELECT indisvalid FROM pg_index WHERE indexrelid = to_regclass(?)), false)", index).Scan(&valid).Error
		return valid, err
	}
	return db.Migrator().HasIndex(table, index), nil
}

// PrepareDashboardBusinessIndex runs outside startup migrations and the relay
// path. PostgreSQL's concurrent build allows the serving instance to keep writing.
func PrepareDashboardBusinessIndex(ctx context.Context) error {
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return ErrDashboardBusinessIndexPreparing
	}
	db := LOG_DB.WithContext(ctx)
	ready, err := DashboardBusinessIndexReady(ctx)
	if err != nil || ready {
		return err
	}
	table := db.NamingStrategy.TableName("satellite_log_receipts")
	index := db.NamingStrategy.IndexName(table, "kind_target_node")
	columns := " (kind, target_id, source_node)"
	if common.UsingLogDatabase(common.DatabaseTypePostgreSQL) {
		index = db.NamingStrategy.IndexName(table, "log_target_node")
		columns = " (target_id, source_node)"
	}
	var quotedTable, quotedIndex strings.Builder
	db.Dialector.QuoteTo(&quotedTable, table)
	db.Dialector.QuoteTo(&quotedIndex, index)
	if common.UsingLogDatabase(common.DatabaseTypePostgreSQL) {
		return db.Connection(func(conn *gorm.DB) error {
			var locked bool
			if err := conn.Raw("SELECT pg_try_advisory_lock(hashtext(?))", index).Scan(&locked).Error; err != nil {
				return err
			}
			if !locked {
				return ErrDashboardBusinessIndexPreparing
			}
			defer conn.WithContext(context.Background()).Exec("SELECT pg_advisory_unlock(hashtext(?))", index)
			var valid sql.NullBool
			if err := conn.Raw("SELECT (SELECT indisvalid FROM pg_index WHERE indexrelid = to_regclass(?))", index).Row().Scan(&valid); err != nil {
				return err
			}
			if valid.Bool {
				return nil
			}
			if valid.Valid {
				if err := conn.Exec("DROP INDEX CONCURRENTLY " + quotedIndex.String()).Error; err != nil {
					return err
				}
			}
			// Only model-log receipts participate. Trace/chunk receipts dominate
			// this table and must not consume an index entry for dashboard queries.
			// PostgreSQL removes the implied kind predicate, so target_id must
			// lead the partial index to avoid an index-wide scan for every log.
			return conn.Exec("CREATE INDEX CONCURRENTLY IF NOT EXISTS " + quotedIndex.String() + " ON " + quotedTable.String() + columns + " WHERE kind = 'log' AND target_id > 0").Error
		})
	}
	if common.UsingLogDatabase(common.DatabaseTypeMySQL) {
		// Refuse an unsupported online build instead of falling back to a table lock.
		return db.Connection(func(conn *gorm.DB) error {
			var lockWait int
			if err := conn.Raw("SELECT @@session.lock_wait_timeout").Scan(&lockWait).Error; err != nil {
				return err
			}
			if err := conn.Exec("SET SESSION lock_wait_timeout = 1").Error; err != nil {
				return err
			}
			defer conn.WithContext(context.Background()).Exec("SET SESSION lock_wait_timeout = ?", lockWait)
			return conn.Exec("ALTER TABLE " + quotedTable.String() + " ADD INDEX " + quotedIndex.String() + columns + ", ALGORITHM=INPLACE, LOCK=NONE").Error
		})
	}
	return db.Exec("CREATE INDEX IF NOT EXISTS " + quotedIndex.String() + " ON " + quotedTable.String() + columns).Error
}

// A source identifies an authoritative dataset, not a server. Shared stores and
// already-forwarded logs declare one identity so their rows are counted once.
type DashboardBusinessSource struct {
	ID    string   `json:"id"`
	Nodes []string `json:"nodes"`
	// Enables the existing satellite receipt partition; rows without a receipt
	// belong to this local node, while imported rows retain their source node.
	LogLocalNode string `json:"log_local_node,omitempty"`
}

func (source *DashboardBusinessSource) Validate() error {
	if source == nil || !dashboardNodeIdentifier.MatchString(source.ID) || len(source.Nodes) == 0 || len(source.Nodes) > 16 {
		return ErrDashboardInvalid
	}
	slices.Sort(source.Nodes)
	for i, node := range source.Nodes {
		if !dashboardNodeIdentifier.MatchString(node) || (i > 0 && node == source.Nodes[i-1]) {
			return ErrDashboardInvalid
		}
	}
	if source.LogLocalNode != "" && !slices.Contains(source.Nodes, source.LogLocalNode) {
		return ErrDashboardInvalid
	}
	return nil
}

func IsDashboardBusinessMetric(metric string) bool {
	return slices.Contains([]string{"requests", "errors", "tokens", "input_tokens", "output_tokens", "quota", "qps", "rpm", "tpm", "success_rate", "cache_read_tokens", "cache_creation_tokens", "avg_latency_ms", "p95_latency_ms"}, metric)
}

// The wire format contains numeric buckets and the requested dimension only.
// Request bodies, credentials, full logs and per-request identifiers are absent.
type DashboardBusinessPart struct {
	Refs          []string                `json:"refs"`
	Source        string                  `json:"source"`
	IntervalMS    int64                   `json:"interval_ms"`
	Unpartitioned bool                    `json:"unpartitioned,omitempty"`
	Unavailable   string                  `json:"unavailable,omitempty"`
	Rows          []dashboardAggregateRow `json:"rows"`
}

type DashboardBusinessBatch struct {
	Source       DashboardBusinessSource `json:"source"`
	From         int64                   `json:"from"`
	To           int64                   `json:"to"`
	IntervalMS   int64                   `json:"interval_ms"`
	QuotaPerUnit float64                 `json:"quota_per_unit"`
	CollectedAt  int64                   `json:"collected_at"`
	Parts        []DashboardBusinessPart `json:"parts"`
}

type DashboardBusinessRows struct {
	Source      string
	IntervalMS  int64
	Rows        []dashboardAggregateRow
	Missing     bool
	Unavailable bool
	Reason      string
}

func QueryDashboardBusiness(ctx context.Context, query DashboardQuery, source DashboardBusinessSource) (*DashboardBusinessBatch, error) {
	if source.Validate() != nil || ValidateDashboardQuery(&query) != nil {
		return nil, ErrDashboardInvalid
	}
	batch := &DashboardBusinessBatch{Source: source, From: query.From, To: query.To, IntervalMS: query.IntervalMS, QuotaPerUnit: common.QuotaPerUnit, CollectedAt: time.Now().UnixMilli(), Parts: []DashboardBusinessPart{}}
	step := max((query.IntervalMS+999)/1000, (query.To-query.From+1_999_999)/2_000_000)
	parts := map[string]int{}
	count := 0
	// Historical duration distributions may be much larger than ordinary sums;
	// exhausting their budget must not discard counts that can already be served.
	targets := slices.Clone(query.Queries)
	slices.SortStableFunc(targets, func(left, right DashboardTarget) int {
		leftDuration := left.Metric == "avg_latency_ms" || left.Metric == "p95_latency_ms"
		rightDuration := right.Metric == "avg_latency_ms" || right.Metric == "p95_latency_ms"
		if leftDuration == rightDuration {
			return 0
		}
		if leftDuration {
			return 1
		}
		return -1
	})
	for _, original := range targets {
		if original.Hide || !IsDashboardBusinessMetric(original.Metric) {
			continue
		}
		target := original
		selected := len(source.Nodes)
		if len(target.Filters.Nodes) > 0 {
			selected = 0
			for _, node := range source.Nodes {
				if slices.Contains(target.Filters.Nodes, node) {
					selected++
				}
			}
		}
		if selected == 0 {
			continue
		}
		dataSource, effectiveStep := "logs", step
		if target.Metric == "cache_read_tokens" || target.Metric == "cache_creation_tokens" {
			dataSource, effectiveStep = "quota_data", max(int64(3600), ((step+3599)/3600)*3600)
		}
		unpartitioned := dataSource == "logs" && source.LogLocalNode == "" && len(source.Nodes) > 1 && (target.GroupBy == "node" || selected < len(source.Nodes))
		if dataSource == "logs" {
			if source.LogLocalNode == "" {
				target.Filters.Nodes = nil
			} else {
				target.Filters.Nodes = slices.Clone(source.Nodes)
				if len(original.Filters.Nodes) > 0 {
					target.Filters.Nodes = slices.DeleteFunc(target.Filters.Nodes, func(node string) bool { return !slices.Contains(original.Filters.Nodes, node) })
				}
			}
			if target.GroupBy == "node" {
				target.GroupBy = ""
			}
		} else {
			// Quota data has a genuine node column, even in a shared main database.
			target.Filters.Nodes = slices.Clone(source.Nodes)
			if len(original.Filters.Nodes) > 0 {
				target.Filters.Nodes = slices.DeleteFunc(target.Filters.Nodes, func(node string) bool { return !slices.Contains(original.Filters.Nodes, node) })
			}
		}
		// Keep the caller's node scope in the key: SQL clears it for logs, but
		// an unpartitionable subset must never reuse the all-node aggregate.
		filters, err := common.Marshal(original.Filters)
		if err != nil {
			return nil, err
		}
		key := dataSource + "|" + original.GroupBy + "|" + string(filters)
		if original.Metric == "avg_latency_ms" || original.Metric == "p95_latency_ms" {
			key += "|duration"
		}
		if i, ok := parts[key]; ok {
			batch.Parts[i].Refs = append(batch.Parts[i].Refs, original.RefID)
			continue
		}
		part := DashboardBusinessPart{Refs: []string{original.RefID}, Source: dataSource, IntervalMS: effectiveStep * 1000, Unpartitioned: unpartitioned, Rows: []dashboardAggregateRow{}}
		var queryErr error
		if !unpartitioned {
			if dataSource == "logs" && source.LogLocalNode != "" && original.GroupBy == "node" {
				for _, node := range target.Filters.Nodes {
					nodeTarget := target
					nodeTarget.Filters.Nodes = []string{node}
					rows, err := queryDashboardAggregateRows(ctx, query, nodeTarget, dataSource, effectiveStep, &source)
					if err != nil {
						queryErr = err
						break
					}
					for i := range rows {
						rows[i].Dimension = node
					}
					part.Rows = append(part.Rows, rows...)
					if count+len(part.Rows) > 20_000 {
						queryErr = ErrDashboardQueryLimit
						break
					}
				}
			} else {
				part.Rows, queryErr = queryDashboardAggregateRows(ctx, query, target, dataSource, effectiveStep, &source)
				if original.GroupBy == "node" && dataSource == "logs" {
					for i := range part.Rows {
						part.Rows[i].Dimension = source.Nodes[0]
					}
				}
			}
		}
		if count+len(part.Rows) > 20_000 {
			queryErr = ErrDashboardQueryLimit
		}
		if queryErr != nil {
			part.Rows = []dashboardAggregateRow{}
			part.Unavailable = "business_nodes_unavailable"
			if errors.Is(queryErr, ErrDashboardQueryLimit) {
				part.Unavailable = "business_query_limit"
			} else if errors.Is(queryErr, ErrDashboardBusinessIndexPreparing) {
				part.Unavailable = "business_source_index_preparing"
			}
		}
		count += len(part.Rows)
		parts[key] = len(batch.Parts)
		batch.Parts = append(batch.Parts, part)
	}
	return batch, nil
}

// ValidateDashboardBusinessBatch rejects a stale or incompatible response before
// remote rows enter arithmetic. Quota remains in raw units until final output.
func ValidateDashboardBusinessBatch(batch *DashboardBusinessBatch, query DashboardQuery, source DashboardBusinessSource) error {
	if batch == nil || batch.Source.Validate() != nil || source.Validate() != nil || batch.Source.ID != source.ID || !slices.Equal(batch.Source.Nodes, source.Nodes) || batch.Source.LogLocalNode != source.LogLocalNode || batch.From != query.From || batch.To != query.To || batch.IntervalMS != query.IntervalMS || batch.CollectedAt < time.Now().Add(-10*time.Second).UnixMilli() || batch.CollectedAt > time.Now().Add(time.Minute).UnixMilli() || len(batch.Parts) > 3*DashboardMaxQueryCombinations || math.IsNaN(batch.QuotaPerUnit) || math.IsInf(batch.QuotaPerUnit, 0) || batch.QuotaPerUnit <= 0 {
		return ErrDashboardInvalid
	}
	expected := map[string]DashboardTarget{}
	for _, target := range query.Queries {
		if !target.Hide && IsDashboardBusinessMetric(target.Metric) && (len(target.Filters.Nodes) == 0 || slices.ContainsFunc(source.Nodes, func(node string) bool { return slices.Contains(target.Filters.Nodes, node) })) {
			expected[target.RefID] = target
		}
	}
	count := 0
	step := max((query.IntervalMS+999)/1000, (query.To-query.From+1_999_999)/2_000_000)
	for _, part := range batch.Parts {
		if (part.Source != "logs" && part.Source != "quota_data") || len(part.Refs) == 0 || len(part.Refs) > 768 || (part.Unpartitioned && len(part.Rows) != 0) || (part.Unavailable != "" && (len(part.Rows) != 0 || part.Unpartitioned || !slices.Contains([]string{"business_nodes_unavailable", "business_query_limit", "business_source_index_preparing"}, part.Unavailable))) {
			return ErrDashboardInvalid
		}
		for _, ref := range part.Refs {
			target, ok := expected[ref]
			if !ok {
				return ErrDashboardInvalid
			}
			dataSource, effectiveStep := "logs", step
			if target.Metric == "cache_read_tokens" || target.Metric == "cache_creation_tokens" {
				dataSource, effectiveStep = "quota_data", max(int64(3600), ((step+3599)/3600)*3600)
			}
			selected := len(source.Nodes)
			if len(target.Filters.Nodes) > 0 {
				selected = 0
				for _, node := range source.Nodes {
					if slices.Contains(target.Filters.Nodes, node) {
						selected++
					}
				}
			}
			unpartitioned := dataSource == "logs" && source.LogLocalNode == "" && len(source.Nodes) > 1 && (target.GroupBy == "node" || selected < len(source.Nodes))
			if part.Source != dataSource || part.IntervalMS != effectiveStep*1000 || part.Unpartitioned != unpartitioned {
				return ErrDashboardInvalid
			}
			delete(expected, ref)
		}
		count += len(part.Rows)
		if count > 20_000 {
			return ErrDashboardQueryLimit
		}
		for _, row := range part.Rows {
			if row.BucketTs < query.From/1000-part.IntervalMS/1000 || row.BucketTs >= (query.To+999)/1000 || len(row.Dimension) > 256 || row.Records < 0 || row.Records > 1_000_000_000 || row.Errors < 0 || row.Errors > row.Records || row.Duration < 0 || row.Duration > 7*24*3600 || row.TtftCount != 0 || row.TtftSum != 0 || row.GenerationMS != 0 {
				return ErrDashboardInvalid
			}
			for _, value := range []float64{row.InputTokens, row.OutputTokens, row.Tokens, row.Quota, row.CacheRead, row.CacheCreation} {
				if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > 9_007_199_254_740_991 || math.Trunc(value) != value {
					return ErrDashboardInvalid
				}
			}
		}
	}
	if len(expected) != 0 {
		return ErrDashboardInvalid
	}
	return nil
}

func MergeDashboardBusinessRows(query DashboardQuery, batches []*DashboardBusinessBatch, missing map[string]string) map[string]DashboardBusinessRows {
	rows := map[string]DashboardBusinessRows{}
	step := max((query.IntervalMS+999)/1000, (query.To-query.From+1_999_999)/2_000_000) * 1000
	for _, target := range query.Queries {
		if target.Hide || !IsDashboardBusinessMetric(target.Metric) {
			continue
		}
		item := DashboardBusinessRows{Source: "logs", IntervalMS: step, Rows: []dashboardAggregateRow{}}
		if target.Metric == "cache_read_tokens" || target.Metric == "cache_creation_tokens" {
			item.Source, item.IntervalMS = "quota_data", max(int64(3_600_000), ((step+3_599_999)/3_600_000)*3_600_000)
		}
		if reason := missing[target.RefID]; reason != "" {
			item.Missing, item.Reason = true, reason
			item.Unavailable = reason == "business_sources_invalid" || reason == "business_source_unpartitioned"
		}
		rows[target.RefID] = item
	}
	for _, batch := range batches {
		for _, part := range batch.Parts {
			for _, ref := range part.Refs {
				item := rows[ref]
				item.Rows = append(item.Rows, part.Rows...)
				if part.Unpartitioned {
					item.Missing, item.Unavailable, item.Reason = true, true, "business_source_unpartitioned"
				} else if part.Unavailable != "" {
					item.Missing, item.Unavailable, item.Reason = true, true, part.Unavailable
				}
				rows[ref] = item
			}
		}
	}
	return rows
}
