package model

import (
	"context"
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
	Count, LedgerCount, Tokens, Quota, CacheRead, CacheWrite    float64
	Free, Revenue, Cost, Covered, Actual, Estimated, Unrecorded float64
}

func (values *dashboardConsumedValues) add(other dashboardConsumedValues) {
	values.Count += other.Count
	values.LedgerCount += other.LedgerCount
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
	for _, value := range [...]float64{values.Count, values.LedgerCount, values.Tokens, values.Quota, values.CacheRead, values.CacheWrite, values.Free, values.Revenue, values.Cost, values.Covered, values.Actual, values.Estimated, values.Unrecorded} {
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
		if (values.LedgerCount > 0 && !covered) || (!instant && missing > 0) {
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
		denominator := max(values.LedgerCount, recorded+missing)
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
		if metric == "consumed_mean_tokens" {
			if values.Count == 0 {
				return nil
			}
			value = values.Tokens / values.Count
		} else {
			if values.LedgerCount == 0 {
				return nil
			}
			value = values.Quota / values.LedgerCount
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
	LedgerReady  bool
}

var dashboardConsumedCache = hot.NewHotCache[string, *dashboardConsumedReport](hot.LRU, 8).WithTTL(5 * time.Second).Build()
var dashboardConsumedLoads singleflight.Group
var dashboardConsumedSlots = make(chan struct{}, 2)
var errDashboardConsumedPending = errors.New("Billing reports are being prepared.")

// Reports keep the legacy consumption basis, separately from request attempts
// and sampled performance. Every database operation runs outside the relay.
func loadDashboardConsumedReport(ctx context.Context, start, end int64, username, family string) (*dashboardConsumedReport, error) {
	column := map[string]string{"model": "model_name", "user": "username", "source": "client_tool"}[family]
	var rows []struct {
		CreatedAt                            int64
		Dimension                            string
		Count, Tokens, CacheRead, CacheWrite float64
	}
	dimension := "COALESCE(" + column + ", '')"
	query := DB.WithContext(ctx).Model(&QuotaData{}).
		Select("created_at, "+dimension+" AS dimension, SUM(count) AS count, SUM(token_used) AS tokens, SUM(cache_read_tokens) AS cache_read, SUM(cache_creation_tokens) AS cache_write").
		Where("created_at >= ? AND created_at <= ?", ((start+3599)/3600)*3600, end/3600*3600).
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
		values := dashboardConsumedValues{Count: row.Count, Tokens: row.Tokens, CacheRead: row.CacheRead, CacheWrite: row.CacheWrite}
		if !values.valid() {
			return nil, ErrDashboardInvalid
		}
		report.Values[dashboardConsumedKey{row.CreatedAt, row.Dimension}] = values
	}
	facts, err := loadDashboardLedgerUsage(ctx, start, end+1, username, nil)
	if err != nil {
		return report, nil
	}
	// Monetary means use their own ledger denominator; cached token means stay hourly.
	finance := map[dashboardFinanceKey]DashboardFinance{}
	var userLabels map[int]string
	if family == "user" {
		userLabels, err = dashboardLedgerUserLabels(ctx, facts)
		if err != nil {
			return report, nil
		}
	}
	for key, usage := range facts {
		dimension := key.Model
		if family == "user" {
			dimension = dashboardLedgerUserLabel(userLabels, key.UserID, key.User)
		} else if family == "source" {
			dimension = key.ClientTool
		}
		index := dashboardConsumedKey{key.Minute, dimension}
		values := report.Values[index]
		values.LedgerCount += float64(usage.Count)
		values.Quota += float64(usage.Quota)
		report.Values[index] = values
		costKey := key.financeKey()
		cost := finance[costKey]
		cost.add(usage.Finance)
		finance[costKey] = cost
	}
	report.LedgerReady = true
	if end >= start && start <= time.Now().Unix() {
		if err := applySub2APIDashboardBills(ctx, finance, start, min(end, time.Now().Unix()), username); err != nil {
			return report, nil
		}
	}

	if family == "user" {
		missing := map[dashboardLedgerKey]dashboardLedgerUsage{}
		for key := range finance {
			if _, ok := userLabels[key.UserID]; !ok {
				missing[dashboardLedgerKey{UserID: key.UserID, User: key.Username}] = dashboardLedgerUsage{}
			}
		}
		if len(missing) > 0 {
			labels, err := dashboardLedgerUserLabels(ctx, missing)
			if err != nil {
				return report, nil
			}
			for id, name := range labels {
				userLabels[id] = name
			}
		}
	}

	for key, costs := range finance {
		dimension := key.ModelName
		if family == "user" {
			dimension = dashboardLedgerUserLabel(userLabels, key.UserID, key.Username)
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
		values.Unrecorded = max(values.Unrecorded, values.LedgerCount-values.Actual-values.Estimated)
		report.Values[key] = values
	}
	report.FinanceReady = true
	return report, nil
}

func getDashboardConsumedReport(ctx context.Context, start, end int64, username, family string) (*dashboardConsumedReport, error) {
	var names []string
	if username != "" {
		names = []string{username}
	}
	ownerIDs, _, err := ResolveDashboardUserFilters(ctx, names)
	if err != nil {
		return nil, err
	}
	ownerID := 0
	for id := range ownerIDs {
		ownerID = id
	}
	key := fmt.Sprintf("%p/%p/%d/%d/%s/%q/%d", DB, LOG_DB, start, end, family, username, ownerID)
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
	start, end := (query.From+999)/1000, min((query.To+999)/1000-1, time.Now().Unix())
	step := max(int64(3600), ((query.IntervalMS+3_599_999)/3_600_000)*3600)
	pointCount := 0
	for _, target := range query.Queries {
		if target.Hide || !IsDashboardConsumedMetric(target.Metric) {
			continue
		}
		coverage := DashboardCoverage{RefID: target.RefID, Metric: target.Metric, Source: "quota_data", Status: "ok", Reason: "consumed_report_hourly", EffectiveIntervalMS: step * 1000, Unit: "short"}
		if strings.HasSuffix(target.Metric, "_cny") {
			coverage.Unit = "currency:financial:¥"
			coverage.Source = "logs"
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
			report = &dashboardConsumedReport{Values: map[dashboardConsumedKey]dashboardConsumedValues{}, FinanceReady: true, LedgerReady: true}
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
			} else if (strings.HasSuffix(target.Metric, "_cny") || needsFinance) && !report.LedgerReady {
				coverage.Status, coverage.Reason = "unavailable", "consumed_report_pending"
			} else if needsFinance && !report.FinanceReady {
				coverage.Status, coverage.Reason = "unavailable", "consumed_report_finance_unavailable"
			}
		}
		if common.UsingLogDatabase(common.DatabaseTypeClickHouse) && (strings.HasSuffix(target.Metric, "_cny") || needsFinance) {
			coverage.Status, coverage.Reason = "unavailable", "ledger_scope_unavailable"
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
				for bucket := start - start%step; start <= end && bucket <= end; bucket += step {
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
