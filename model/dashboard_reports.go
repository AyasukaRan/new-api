package model

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/samber/hot"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

var dashboardConsumedMetrics = []string{
	"consumed_requests", "consumed_tokens", "consumed_billed_cny", "consumed_revenue_cny",
	"consumed_upstream_cost_cny", "consumed_gross_profit_cny", "consumed_covered_revenue_cny",
	"consumed_cost_actual_requests", "consumed_cost_estimated_requests", "consumed_cost_unrecorded_requests",
	"consumed_cost_coverage_percent", "consumed_gross_margin_percent", "consumed_mean_billed_cny",
	"consumed_mean_tokens", "consumed_cache_read_tokens", "consumed_cache_write_tokens",
}

func IsDashboardConsumedMetric(metric string) bool {
	return slices.Contains(dashboardConsumedMetrics, metric)
}

type dashboardConsumedValues struct {
	Count, Tokens, Quota, CacheRead, CacheWrite                 float64
	Free, Revenue, Cost, Covered, Actual, Estimated, Unrecorded float64
}

func (values *dashboardConsumedValues) add(other dashboardConsumedValues) {
	values.Count += other.Count
	values.Tokens += other.Tokens
	values.Quota += other.Quota
	values.CacheRead += other.CacheRead
	values.CacheWrite += other.CacheWrite
	values.Free += other.Free
	values.Revenue += other.Revenue
	values.Cost += other.Cost
	values.Covered += other.Covered
	values.Actual += other.Actual
	values.Estimated += other.Estimated
	values.Unrecorded += other.Unrecorded
}

func (values dashboardConsumedValues) valid() bool {
	for _, value := range [...]float64{values.Count, values.Tokens, values.Quota, values.CacheRead, values.CacheWrite, values.Free, values.Revenue, values.Cost, values.Covered, values.Actual, values.Estimated, values.Unrecorded} {
		if value < 0 || value > 1<<53-1 || math.IsNaN(value) || math.IsInf(value, 0) {
			return false
		}
	}
	return true
}

func (values dashboardConsumedValues) value(metric string, instant bool) *float64 {
	var value float64
	recorded := values.Actual + values.Estimated
	missing := values.Unrecorded
	covered := recorded > 0 || values.Cost > 0
	switch metric {
	case "consumed_requests":
		value = values.Count
	case "consumed_tokens":
		value = values.Tokens
	case "consumed_billed_cny":
		value = values.Quota
	case "consumed_revenue_cny":
		value = values.Revenue
	case "consumed_upstream_cost_cny", "consumed_gross_profit_cny":
		if (values.Count > 0 && !covered) || (!instant && missing > 0) {
			return nil
		}
		value = values.Cost
		if metric == "consumed_gross_profit_cny" {
			value = values.Covered - values.Cost
		}
	case "consumed_covered_revenue_cny":
		value = values.Covered
	case "consumed_cost_actual_requests":
		value = values.Actual
	case "consumed_cost_estimated_requests":
		value = values.Estimated
	case "consumed_cost_unrecorded_requests":
		value = missing
	case "consumed_cost_coverage_percent":
		denominator := max(values.Count, recorded+missing)
		if denominator == 0 {
			return nil
		}
		value = 100 * recorded / denominator
	case "consumed_gross_margin_percent":
		if values.Covered <= 0 || !covered || (!instant && missing > 0) {
			return nil
		}
		value = 100 * (values.Covered - values.Cost) / values.Covered
	case "consumed_mean_billed_cny", "consumed_mean_tokens":
		if values.Count == 0 {
			return nil
		}
		value = values.Quota / values.Count
		if metric == "consumed_mean_tokens" {
			value = values.Tokens / values.Count
		}
	case "consumed_cache_read_tokens":
		value = values.CacheRead
	case "consumed_cache_write_tokens":
		value = values.CacheWrite
	}
	if strings.HasSuffix(metric, "_cny") {
		if common.QuotaPerUnit <= 0 || operation_setting.USDExchangeRate <= 0 {
			return nil
		}
		value = value / common.QuotaPerUnit * operation_setting.USDExchangeRate
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil
	}
	return &value
}

type dashboardConsumedKey struct {
	Hour      int64
	Dimension string
}

type dashboardConsumedReport struct {
	Values       map[dashboardConsumedKey]dashboardConsumedValues
	FinanceReady bool
}

var dashboardConsumedCache = hot.NewHotCache[string, *dashboardConsumedReport](hot.LRU, 8).WithTTL(time.Minute).Build()
var dashboardConsumedLoads singleflight.Group
var dashboardConsumedSlots = make(chan struct{}, 2)
var errDashboardConsumedPending = errors.New("consumption report is preparing")

// Read published hours without starting historical repairs from a dashboard
// request. A small new tail is allowed, but a missing/invalidated large hour is
// left to the existing projector. The snapshot prevents edits being counted in
// both the stored prefix and the tail.
func loadDashboardConsumedFinance(ctx context.Context, start, end int64, username string) (map[dashboardFinanceKey]DashboardFinance, error) {
	result := map[dashboardFinanceKey]DashboardFinance{}
	opts := &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	if common.UsingLogDatabase(common.DatabaseTypeSQLite) {
		opts.Isolation = sql.LevelSerializable
	}
	err := LOG_DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var payloadBytes int64
		if err := tx.Model(&DashboardFinanceHour{}).Select("COALESCE(SUM(LENGTH(payload)),0)").Where("hour BETWEEN ? AND ?", start, end).Scan(&payloadBytes).Error; err != nil {
			return err
		}
		if payloadBytes > 32<<20 {
			return ErrDashboardQueryLimit
		}
		rows, err := financeHoursInRange(tx, start, end)
		if err != nil {
			return err
		}
		var matching map[string]bool
		if username != "" {
			label := "username COLLATE BINARY"
			switch common.LogDatabaseType() {
			case common.DatabaseTypeMySQL:
				label = "BINARY username"
			case common.DatabaseTypePostgreSQL:
				label = `username COLLATE "C"`
			}
			var names []string
			if err := tx.Table("logs").Select("DISTINCT "+label+" AS name").Where("username = ? AND type = ? AND created_at BETWEEN ? AND ?", username, LogTypeConsume, start, end+3599).Limit(20_001).Scan(&names).Error; err != nil {
				return err
			}
			if len(names) > 20_000 {
				return ErrDashboardQueryLimit
			}
			matching = map[string]bool{}
			for _, name := range names {
				matching[name] = true
			}
		}
		tailRemaining := 256
		for _, row := range rows {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !row.complete() {
				logs := tx.Model(&Log{}).Where("type = ? AND created_at BETWEEN ? AND ?", LogTypeConsume, row.Hour, row.Hour+3599)
				var prefix int64
				if len(row.Payload) > 0 {
					if err := logs.Session(&gorm.Session{}).Where("id <= ?", row.LastID).Count(&prefix).Error; err != nil {
						return err
					}
				}
				if len(row.Payload) == 0 || prefix != row.LogCount {
					row.LastID, row.Payload = 0, nil
				}
				if row.SourceCount-prefix > int64(tailRemaining) || (row.LastID == 0 && row.SourceCount > int64(tailRemaining)) {
					return errDashboardConsumedPending
				}
				tail := applyLogSourceFilter(logs.Where("id > ?", row.LastID)).Select([]string{"id", "created_at", "user_id", "username", "model_name", "channel_id", "token_id", "group", "quota", "other"}).Order("id").Limit(tailRemaining + 1)
				if username != "" {
					tail = tail.Where("username = ?", username)
				}
				var pending []Log
				if err := tail.Find(&pending).Error; err != nil {
					return err
				}
				if len(pending) > tailRemaining {
					return errDashboardConsumedPending
				}
				tailRemaining -= len(pending)
				for i := range pending {
					projectDashboardLogFinance(&pending[i], result)
				}
			}
			if len(row.Payload) == 0 {
				continue
			}
			var cells []dashboardFinanceCell
			if err := common.Unmarshal(row.Payload, &cells); err != nil {
				return err
			}
			if len(cells) > 20_000 {
				return ErrDashboardQueryLimit
			}
			for _, cell := range cells {
				if matching != nil && !matching[cell.Key.Username] {
					continue
				}
				sum := result[cell.Key]
				sum.add(cell.Finance)
				result[cell.Key] = sum
				if len(result) > 20_000 {
					return ErrDashboardQueryLimit
				}
			}
		}
		return nil
	}, opts)
	if err != nil {
		return nil, err
	}
	if err := applySub2APIDashboardBills(ctx, result, start, end+3599, username); err != nil {
		return nil, err
	}
	return result, nil
}

// Reports keep the legacy consumption basis, separately from request attempts
// and sampled performance. Every database operation runs outside the relay.
func loadDashboardConsumedReport(ctx context.Context, start, end int64, username, family string) (*dashboardConsumedReport, error) {
	column := map[string]string{"model": "model_name", "user": "username", "source": "client_tool"}[family]
	var rows []struct {
		CreatedAt                                   int64
		Dimension                                   string
		Count, Tokens, Quota, CacheRead, CacheWrite float64
	}
	dimension := "COALESCE(" + column + ", '')"
	query := DB.WithContext(ctx).Model(&QuotaData{}).
		Select("created_at, "+dimension+" AS dimension, SUM(count) AS count, SUM(token_used) AS tokens, SUM(quota) AS quota, SUM(cache_read_tokens) AS cache_read, SUM(cache_creation_tokens) AS cache_write").
		Where("created_at >= ? AND created_at <= ?", start, end).
		Group("created_at, " + dimension).Order("created_at").Limit(20_001)
	if username != "" {
		query = query.Where("username = ?", username)
	}
	if err := query.Scan(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) > 20_000 {
		return nil, ErrDashboardQueryLimit
	}
	report := &dashboardConsumedReport{Values: map[dashboardConsumedKey]dashboardConsumedValues{}}
	for _, row := range rows {
		values := dashboardConsumedValues{Count: row.Count, Tokens: row.Tokens, Quota: row.Quota, CacheRead: row.CacheRead, CacheWrite: row.CacheWrite}
		if !values.valid() {
			return nil, ErrDashboardInvalid
		}
		report.Values[dashboardConsumedKey{row.CreatedAt, row.Dimension}] = values
	}
	// The first live view must not start an unbounded fallback scan of old JSON.
	// Ready projections and their bounded pending tail retain existing invoices.
	if !DashboardFinanceRollupEnabled() || ctx.Err() != nil {
		return report, nil
	}
	finance, err := loadDashboardConsumedFinance(ctx, start, end, username)
	if err != nil {
		return report, nil
	}
	for key, costs := range finance {
		dimension := key.ModelName
		if family == "user" {
			dimension = key.Username
		} else if family == "source" {
			dimension = key.ClientTool
		}
		index := dashboardConsumedKey{key.CreatedAt, dimension}
		values := report.Values[index]
		values.add(dashboardConsumedValues{Free: float64(costs.FreeQuota), Cost: costs.CostQuota, Covered: costs.CoveredRevenueQuota, Actual: float64(costs.ActualCount), Estimated: float64(costs.EstimatedCount), Unrecorded: float64(costs.UnrecordedCount)})
		if !values.valid() {
			return nil, ErrDashboardInvalid
		}
		report.Values[index] = values
		if len(report.Values) > 20_000 {
			return nil, ErrDashboardQueryLimit
		}
	}
	for key, values := range report.Values {
		// Clamp at the same hourly dimension cell as the legacy reports before
		// combining users/models or ranking the tail into Other.
		values.Revenue = max(0, values.Quota-values.Free)
		values.Unrecorded = max(values.Unrecorded, values.Count-values.Actual-values.Estimated)
		report.Values[key] = values
	}
	report.FinanceReady = true
	return report, nil
}

func getDashboardConsumedReport(ctx context.Context, start, end int64, username, family string) (*dashboardConsumedReport, error) {
	key := fmt.Sprintf("%p/%p/%d/%d/%s/%q", DB, LOG_DB, start, end, family, username)
	if cached, found, _ := dashboardConsumedCache.Get(key); found {
		return cached, nil
	}
	if ctx.Err() != nil {
		return nil, errDashboardConsumedPending
	}
	loaded := dashboardConsumedLoads.DoChan(key, func() (any, error) {
		if cached, found, _ := dashboardConsumedCache.Get(key); found {
			return cached, nil
		}
		select {
		case dashboardConsumedSlots <- struct{}{}:
			defer func() { <-dashboardConsumedSlots }()
		default:
			return nil, errDashboardConsumedPending
		}
		work, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		report, err := loadDashboardConsumedReport(work, start, end, username, family)
		if err == nil {
			dashboardConsumedCache.Set(key, report)
		}
		return report, err
	})
	select {
	case <-ctx.Done():
		return nil, errDashboardConsumedPending
	case result := <-loaded:
		if result.Err != nil {
			return nil, result.Err
		}
		return result.Val.(*dashboardConsumedReport), nil
	}
}

func QueryDashboardConsumedReports(ctx context.Context, query DashboardQuery) (*DashboardQueryResult, error) {
	if err := ValidateDashboardQuery(&query); err != nil {
		return nil, err
	}
	requestCtx := ctx
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	result := &DashboardQueryResult{From: query.From, To: query.To, Series: []DashboardSeries{}, Coverage: []DashboardCoverage{}}
	start, end := ((query.From+3_599_999)/3_600_000)*3600, ((query.To-1)/3_600_000)*3600
	step := max(int64(3600), ((query.IntervalMS+3_599_999)/3_600_000)*3600)
	pointCount := 0
	for _, target := range query.Queries {
		if target.Hide || !IsDashboardConsumedMetric(target.Metric) {
			continue
		}
		coverage := DashboardCoverage{RefID: target.RefID, Metric: target.Metric, Source: "quota_data", Status: "ok", Reason: "consumed_report_hourly", EffectiveIntervalMS: step * 1000, Unit: "short"}
		if strings.HasSuffix(target.Metric, "_cny") {
			coverage.Unit = "currency:financial:¥"
		} else if strings.HasSuffix(target.Metric, "_percent") {
			coverage.Unit = "percent"
		} else if strings.HasSuffix(target.Metric, "_tokens") {
			coverage.Unit = "sishort"
		}
		needsFinance := !slices.Contains([]string{"consumed_requests", "consumed_tokens", "consumed_billed_cny", "consumed_mean_billed_cny", "consumed_mean_tokens", "consumed_cache_read_tokens", "consumed_cache_write_tokens"}, target.Metric)
		family := target.GroupBy
		if family == "" {
			family = "model"
		}
		var report *dashboardConsumedReport
		var err error
		if !slices.Contains([]string{"model", "user", "source"}, family) || len(target.Filters.Users) > 1 || len(target.Filters.Groups) > 0 || len(target.Filters.Channels) > 0 || len(target.Filters.Nodes) > 0 || (len(target.Filters.Models) > 0 && family != "model") {
			coverage.Status, coverage.Reason = "unavailable", "consumed_report_scope_unavailable"
		} else if start > end {
			report = &dashboardConsumedReport{Values: map[dashboardConsumedKey]dashboardConsumedValues{}, FinanceReady: true}
		} else {
			username := ""
			if len(target.Filters.Users) == 1 {
				username = target.Filters.Users[0]
			}
			report, err = getDashboardConsumedReport(ctx, start, end, username, family)
			if err != nil {
				coverage.Status, coverage.Reason = "unavailable", "consumed_report_unavailable"
				if errors.Is(err, errDashboardConsumedPending) {
					coverage.Reason = "consumed_report_pending"
				} else if errors.Is(err, ErrDashboardQueryLimit) {
					coverage.Reason = "consumed_report_limit"
				}
			} else if needsFinance && !report.FinanceReady {
				coverage.Status, coverage.Reason = "unavailable", "consumed_report_finance_unavailable"
			}
		}
		if coverage.Status == "unavailable" {
			result.Coverage = append(result.Coverage, coverage)
			result.Series = append(result.Series, DashboardSeries{RefID: target.RefID, Metric: target.Metric, Labels: map[string]string{}, Points: []DashboardPoint{{Ts: query.From}}})
			pointCount++
			continue
		}
		groups := map[string]map[int64]dashboardConsumedValues{}
		totals := map[string]dashboardConsumedValues{}
		for key, values := range report.Values {
			if len(target.Filters.Models) > 0 && !slices.Contains(target.Filters.Models, key.Dimension) {
				continue
			}
			dimension := key.Dimension
			if target.GroupBy == "" {
				dimension = ""
			}
			if groups[dimension] == nil {
				groups[dimension] = map[int64]dashboardConsumedValues{}
			}
			bucket := key.Hour - key.Hour%step
			sum := groups[dimension][bucket]
			sum.add(values)
			groups[dimension][bucket] = sum
			total := totals[dimension]
			total.add(values)
			totals[dimension] = total
		}
		if len(groups) == 0 {
			groups[""] = map[int64]dashboardConsumedValues{}
			totals[""] = dashboardConsumedValues{}
			coverage.Reason = "no_records"
		}
		var dimensions []string
		var total dashboardConsumedValues
		for dimension, values := range totals {
			dimensions = append(dimensions, dimension)
			total.add(values)
		}
		if !total.valid() {
			return nil, ErrDashboardInvalid
		}
		if needsFinance && target.Metric != "consumed_revenue_cny" && total.Unrecorded > 0 {
			coverage.Status, coverage.Reason = "partial", "consumed_report_cost_partial"
			if total.Actual+total.Estimated == 0 && total.Cost == 0 {
				coverage.Reason = "consumed_report_cost_unrecorded"
			}
		}
		slices.SortFunc(dimensions, func(left, right string) int {
			a, b := totals[left].value(target.Metric, true), totals[right].value(target.Metric, true)
			if a != nil && b == nil {
				return -1
			}
			if a == nil && b != nil {
				return 1
			}
			if a != nil && b != nil && *a != *b {
				if *a > *b {
					return -1
				}
				return 1
			}
			return strings.Compare(left, right)
		})
		other := map[int64]dashboardConsumedValues{}
		var otherTotal dashboardConsumedValues
		if target.TopN > 0 && len(dimensions) > target.TopN {
			for _, dimension := range dimensions[target.TopN:] {
				otherTotal.add(totals[dimension])
				for bucket, values := range groups[dimension] {
					sum := other[bucket]
					sum.add(values)
					other[bucket] = sum
				}
			}
			dimensions = dimensions[:target.TopN]
		}
		var targetSeries []DashboardSeries
		for index := range len(dimensions) + 1 {
			isOther := index == len(dimensions)
			if isOther && len(other) == 0 {
				continue
			}
			dimension, buckets, values := "Other", other, otherTotal
			if !isOther {
				dimension = dimensions[index]
				buckets, values = groups[dimension], totals[dimension]
			}
			series := DashboardSeries{RefID: target.RefID, Metric: target.Metric, Labels: map[string]string{}, Points: []DashboardPoint{}}
			if target.GroupBy != "" {
				series.Labels[target.GroupBy] = dimension
			}
			if isOther {
				series.Labels["is_other"] = "true"
			}
			if target.Instant {
				series.Points = append(series.Points, DashboardPoint{Ts: query.From, Value: values.value(target.Metric, true)})
			} else {
				for bucket := start - start%step; bucket <= end; bucket += step {
					values := buckets[bucket]
					series.Points = append(series.Points, DashboardPoint{Ts: max(query.From, bucket*1000), Value: values.value(target.Metric, false)})
				}
			}
			pointCount += len(series.Points)
			if pointCount > 50000 || len(result.Series)+len(targetSeries) >= 2048 {
				return nil, ErrDashboardQueryLimit
			}
			targetSeries = append(targetSeries, series)
		}
		result.Series = append(result.Series, targetSeries...)
		result.Coverage = append(result.Coverage, coverage)
	}
	if errors.Is(requestCtx.Err(), context.Canceled) {
		return nil, requestCtx.Err()
	}
	return result, nil
}
