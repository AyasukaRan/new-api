package perfmetrics

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

// Monitoring reuses the existing private collector's history. Fixed expressions
// are independent of accounting, and clients cannot supply PromQL or endpoints.
func QueryDashboardCompleteData(ctx context.Context, query model.DashboardQuery) (*model.DashboardQueryResult, error) {
	if err := model.ValidateDashboardQuery(&query); err != nil {
		return nil, err
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil, ctx.Err()
	}
	_, monitoringConfigured := dashboardMonitoringSource()
	ordinary, monitoring := query, query
	ordinary.Queries, monitoring.Queries = nil, nil
	for _, target := range query.Queries {
		_, _, tokenMetric := model.DashboardRequestTokenMetric(target.Metric)
		useTokenHistogram := tokenMetric && monitoringConfigured && len(target.Filters.Users) == 0 && len(target.Filters.Groups) == 0 && target.GroupBy != "user" && target.GroupBy != "group"
		if strings.HasPrefix(target.Metric, "monitor_") || useTokenHistogram {
			monitoring.Queries = append(monitoring.Queries, target)
		} else {
			ordinary.Queries = append(ordinary.Queries, target)
		}
	}
	result := &model.DashboardQueryResult{From: query.From, To: query.To, Series: []model.DashboardSeries{}, Coverage: []model.DashboardCoverage{}}
	var observed *model.DashboardQueryResult
	var workers sync.WaitGroup
	if len(monitoring.Queries) > 0 {
		workers.Go(func() { observed = queryDashboardMonitoring(ctx, monitoring) })
	}
	var err error
	if len(ordinary.Queries) > 0 {
		if err = ctx.Err(); err == nil {
			result, err = QueryDashboardFederatedData(ctx, ordinary)
		}
	}
	workers.Wait()
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil, ctx.Err()
	}
	if err != nil {
		if errors.Is(err, model.ErrDashboardQueryLimit) {
			return nil, err
		}
		// A failed source must not discard measurements already returned by
		// another source, including when the shared work deadline has expired.
		result = &model.DashboardQueryResult{From: query.From, To: query.To, Series: []model.DashboardSeries{}, Coverage: []model.DashboardCoverage{}}
		for _, target := range ordinary.Queries {
			if target.Hide {
				continue
			}
			result.Series = append(result.Series, model.DashboardSeries{RefID: target.RefID, Metric: target.Metric, Labels: map[string]string{}, Points: []model.DashboardPoint{{Ts: query.To - 1}}})
			result.Coverage = append(result.Coverage, model.DashboardCoverage{RefID: target.RefID, Metric: target.Metric, Source: "unavailable", Status: "unavailable", Reason: "dashboard_source_unavailable", EffectiveIntervalMS: query.IntervalMS})
		}
	}
	if observed != nil {
		result.Series = append(result.Series, observed.Series...)
		result.Coverage = append(result.Coverage, observed.Coverage...)
	}
	points := 0
	for _, series := range result.Series {
		points += len(series.Points)
	}
	if points > 50000 || len(result.Series) > 2048 {
		return nil, model.ErrDashboardQueryLimit
	}
	return result, nil
}

func dashboardMonitoringSource() (string, bool) {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("PROMETHEUS_QUERY_URL")), "/")
	endpoint, err := url.Parse(base)
	configured := err == nil && endpoint.Host != "" && (endpoint.Scheme == "http" || endpoint.Scheme == "https") && endpoint.User == nil && endpoint.RawQuery == "" && endpoint.Fragment == ""
	return base, configured
}

func dashboardMonitoringSelector(filters model.DashboardFilters, host bool) string {
	selector := monitoredTargets
	if host {
		selector = `job="new_api_node_network",node!=""`
	}
	for label, values := range map[string][]string{"node": filters.Nodes, "model": filters.Models} {
		if len(values) == 0 || (host && label != "node") {
			continue
		}
		escaped := make([]string, 0, len(values))
		for _, value := range values {
			escaped = append(escaped, regexp.QuoteMeta(value))
		}
		selector += "," + label + "=~" + strconv.Quote(strings.Join(escaped, "|"))
	}
	if !host && len(filters.Channels) > 0 {
		values := make([]string, 0, len(filters.Channels))
		for _, value := range filters.Channels {
			values = append(values, strconv.Itoa(value))
		}
		selector += ",channel=~" + strconv.Quote(strings.Join(values, "|"))
	}
	return selector
}

// A whole-window statistic is computed at the source, never by averaging chart
// percentiles, success ratios, or per-request token generation rates.
func dashboardMonitoringExpression(target model.DashboardTarget, window, rateWindow int64) (string, string) {
	metric := strings.TrimPrefix(target.Metric, "monitor_")
	group := target.GroupBy
	hostOnly := metric == "active_requests" || metric == "collector_up" || strings.HasPrefix(metric, "process_") || strings.HasPrefix(metric, "network_")
	if len(target.Filters.Users) > 0 || len(target.Filters.Groups) > 0 || group == "user" || group == "group" || (hostOnly && (len(target.Filters.Models) > 0 || len(target.Filters.Channels) > 0 || (group != "" && group != "node"))) {
		return "", ""
	}
	selector := dashboardMonitoringSelector(target.Filters, strings.HasPrefix(metric, "network_"))
	if metric == "upstream_attempts_rate" || metric == "tasks_rate" {
		group = strings.Trim(group+",outcome", ",")
	}
	if metric == "cache_write_tps" {
		group = strings.Trim(group+",ttl", ",")
	}
	if metric == "collector_up" && group == "node" {
		group += ",slot"
	}
	sum := "sum"
	if group != "" {
		sum += " by (" + group + ")"
	}
	if metric == "active_requests" {
		return sum + "(new_api_requests_active{" + selector + "})", "short"
	}
	if metric == "collector_up" {
		return strings.Replace(sum, "sum", "max", 1) + "(up{" + selector + "})", "short"
	}
	if metric == "process_resident_memory_bytes" || metric == "process_heap_bytes" {
		name := "process_resident_memory_bytes"
		if metric == "process_heap_bytes" {
			name = "go_memstats_heap_alloc_bytes"
		}
		return sum + "(" + name + "{" + selector + "})", "bytes"
	}
	// Query-rate cards show the latest sampled rate; interval throughput and
	// success/latency cards use the entire selected time window.
	if metric == "requests_rate" || metric == "upstream_attempts_rate" || metric == "tasks_rate" || metric == "process_cpu_cores" || strings.HasSuffix(metric, "_per_second") {
		window = rateWindow
	}
	duration := strconv.FormatInt(max(int64(1), window), 10) + "s"
	rate := func(name, extra string) string {
		return sum + "(rate(" + name + "{" + selector + extra + "}[" + duration + "]))"
	}
	increase := func(name, extra string) string {
		return sum + "(increase(" + name + "{" + selector + extra + "}[" + duration + "]))"
	}
	if kind, statistic, tokenMetric := model.DashboardRequestTokenMetric(target.Metric); tokenMetric {
		extra := ",kind=" + strconv.Quote([]string{"input", "output", "cache_read", "cache_write"}[kind])
		count := increase("new_api_request_tokens_count", extra)
		if statistic == "mean" {
			return "(" + increase("new_api_request_tokens_sum", extra) + ")/(" + count + " > 0)", "count:tokens/request"
		}
		quantile := "0.95"
		if statistic == "p99" {
			quantile = "0.99"
		}
		histogramGroup := strings.Trim(group+",le", ",")
		return "histogram_quantile(" + quantile + ",sum by (" + histogramGroup + ")(increase(new_api_request_tokens_bucket{" + selector + extra + "}[" + duration + "]))) and (" + count + " > 0)", "count:tokens/request"
	}
	switch metric {
	case "requests_rate":
		return rate("new_api_requests_total", ""), "count:req/s"
	case "success_rate":
		success, total := increase("new_api_requests_total", `,outcome="success"`), increase("new_api_requests_total", `,outcome=~"success|failure"`)
		return "100*(" + success + " or (" + total + ")*0)/(" + total + " > 0)", "percent"
	case "latency_mean_ms", "ttft_mean_ms", "latency_p95_ms", "ttft_p95_ms":
		name := "new_api_request_duration_seconds"
		if strings.HasPrefix(metric, "ttft_") {
			name = "new_api_ttft_seconds"
		}
		count := increase(name+"_count", "")
		if strings.Contains(metric, "mean") {
			return "1000*(" + increase(name+"_sum", "") + ")/(" + count + " > 0)", "ms"
		}
		histogramGroup := strings.Trim(group+",le", ",")
		return "1000*histogram_quantile(0.95,sum by (" + histogramGroup + ")(increase(" + name + "_bucket{" + selector + "}[" + duration + "]))) and (" + count + " > 0)", "ms"
	case "input_tokens", "output_tokens":
		direction := strings.TrimSuffix(metric, "_tokens")
		return increase("new_api_tokens_total", ",direction="+strconv.Quote(direction)), "short"
	case "input_tps", "output_tps":
		direction := strings.TrimSuffix(metric, "_tps")
		return rate("new_api_tokens_total", ",direction="+strconv.Quote(direction)), "count:tok/s"
	case "upstream_attempts_rate":
		return rate("new_api_upstream_attempts_total", ""), "count:req/s"
	case "tasks_rate":
		return rate("new_api_tasks_total", ""), "count:req/s"
	case "process_cpu_cores":
		return rate("process_cpu_seconds_total", ""), "cores"
	case "cache_read_tps", "cache_write_tps":
		kind := "read"
		if metric == "cache_write_tps" {
			kind = "write"
		}
		return rate("new_api_cache_tokens_total", ",kind="+strconv.Quote(kind)), "count:tok/s"
	case "cache_hit_percent":
		return "100*(" + rate("new_api_cache_tokens_total", `,kind="read"`) + ")/(" + rate("new_api_tokens_total", `,direction="input"`) + " > 0)", "percent"
	case "network_receive_bytes_per_second", "network_transmit_bytes_per_second", "network_receive_bytes", "network_transmit_bytes":
		direction := "receive"
		if strings.Contains(metric, "transmit") {
			direction = "transmit"
		}
		name := "node_network_" + direction + "_bytes_total"
		if !strings.HasSuffix(metric, "_per_second") {
			return increase(name, ""), "bytes"
		}
		up := "max(up{" + selector + "})"
		collector := "max(node_scrape_collector_success{" + selector + `,collector="netdev"})`
		if group != "" {
			up = "max by (" + group + ")(up{" + selector + "})"
			collector = "max by (" + group + ")(node_scrape_collector_success{" + selector + `,collector="netdev"})`
		}
		return rate(name, "") + " and (" + up + " == 1) and (" + collector + " == 1)", "Bps"
	case "billed_cny", "billing_cny_per_minute":
		operation := "increase"
		factor, unit := "", "currency:financial:¥"
		if metric == "billing_cny_per_minute" {
			operation, factor, unit = "rate", "*60", "currency:financial:¥/min"
		}
		// Convert each instance with its own quota unit before adding it. The
		// authoritative home's display rate is used consistently across nodes.
		billed := operation + "(new_api_billed_quota_total{" + selector + "}[" + duration + "])"
		adjustments := operation + "(new_api_refunded_quota_total{" + selector + "}[" + duration + "])"
		instanceGroup := "job,instance,node,slot"
		if group != "" && group != "node" {
			instanceGroup += "," + group
		}
		quotaUnits := "last_over_time(new_api_quota_per_usd{" + monitoredTargets + "}[" + duration + "])"
		rateCNY := `scalar(max(new_api_usd_to_cny{job="new_api_home",slot="main"} @ end() > 0) or max(new_api_usd_to_cny{job="new_api_home",slot="bridge"} @ end() > 0))`
		net := "sum by (" + instanceGroup + ")(" + billed + " - (" + adjustments + " or " + billed + "*0))"
		return sum + "((" + net + ") / on(job,instance,node,slot) group_left() (" + quotaUnits + " > 0)) * " + rateCNY + factor, unit
	}
	return "", ""
}

func queryDashboardMonitoring(ctx context.Context, query model.DashboardQuery) *model.DashboardQueryResult {
	result := &model.DashboardQueryResult{From: query.From, To: query.To, Series: []model.DashboardSeries{}, Coverage: []model.DashboardCoverage{}}
	base, configured := dashboardMonitoringSource()
	// A full dashboard shares two bounded backend reads, not one HTTP request per
	// panel. Reserve point budget for multiple node/model series and native data.
	seconds := (query.To - query.From + 999) / 1000
	pointsPerSeries := max(int64(60), int64(12000/max(1, len(query.Queries))))
	step := max(int64(5), (query.IntervalMS+999)/1000, (seconds+pointsPerSeries-1)/pointsPerSeries)
	type pendingTarget struct {
		target   model.DashboardTarget
		coverage model.DashboardCoverage
	}
	pending := map[string]pendingTarget{}
	var expressions [2][]string
	for i, target := range query.Queries {
		if target.Hide {
			continue
		}
		window, lane := max(int64(20), step), 0
		if target.Instant {
			window, lane = seconds, 1
		}
		expression, unit := dashboardMonitoringExpression(target, window, max(int64(20), step))
		coverage := model.DashboardCoverage{RefID: target.RefID, Metric: target.Metric, Source: "prometheus", Status: "ok", Reason: "prometheus_sampled", EffectiveIntervalMS: step * 1000, Unit: unit}
		if expression != "" && !target.Instant && target.Metric == "monitor_active_requests" {
			// Sum simultaneous node/slot samples before taking the window peak.
			// Forward windows retain the final partial bucket; the time guard
			// excludes observations outside the requested range at either edge.
			// The one-second offset adjustment includes the left boundary and
			// excludes the right boundary on the five-second sampling grid.
			expression = fmt.Sprintf("max_over_time(((%s) and on() (vector(time()) >= %d.%03d) and on() (vector(time()) < %d.%03d))[%ds:5s] offset -%ds)", expression, query.From/1000, query.From%1000, query.To/1000, query.To%1000, step, step-1)
			coverage.Reason = "monitoring_peak_envelope"
		}
		reason := ""
		if expression == "" {
			reason = "monitoring_dimensions_unavailable"
		} else if !configured {
			reason = "monitoring_source_unavailable"
		}
		if reason != "" {
			coverage.Status, coverage.Reason = "unavailable", reason
			result.Coverage = append(result.Coverage, coverage)
			result.Series = append(result.Series, model.DashboardSeries{RefID: target.RefID, Metric: target.Metric, Labels: map[string]string{}, Points: []model.DashboardPoint{{Ts: query.To - 1}}})
			continue
		}
		key := fmt.Sprintf("q%d", i)
		pending[key] = pendingTarget{target, coverage}
		expressions[lane] = append(expressions[lane], fmt.Sprintf(`label_replace((%s),"dashboard_ref","%s","__name__",".*")`, expression, key))
	}
	type readResult struct {
		series []prometheusQuerySeries
		err    error
	}
	var reads [2]readResult
	var workers sync.WaitGroup
	for lane := range 2 {
		if len(expressions[lane]) == 0 {
			continue
		}
		workers.Go(func() {
			if err := ctx.Err(); err != nil {
				reads[lane].err = err
				return
			}
			start, interval := (query.From/(step*1000))*step, step
			if lane == 1 {
				start, interval = 0, 0
			}
			reads[lane].series, reads[lane].err = queryPrometheus(ctx, base, strings.Join(expressions[lane], " or "), start, (query.To-1)/1000, interval)
		})
	}
	workers.Wait()
	// Dense selections retain each display bucket's extrema and missing-data
	// breaks. This does not change any rate, mean, or percentile calculation.
	rangeSeries := 0
	for _, row := range reads[0].series {
		if item, ok := pending[row.Metric["dashboard_ref"]]; ok && !item.target.Instant {
			rangeSeries++
		}
	}
	if rangeSeries > 2048 {
		reads[0] = readResult{err: model.ErrDashboardQueryLimit}
		rangeSeries = 0
	}
	stride := int64(1)
	maxSamples := seconds/step + 2
	pointBudget := max(1, 35_000-len(reads[1].series)-len(pending))
	if int64(rangeSeries)*maxSamples > int64(pointBudget) {
		// At most two extrema and three gap markers survive per bucket.
		bucketsPerSeries := max(int64(1), int64(pointBudget/max(1, rangeSeries))/5)
		stride = max(int64(2), (maxSamples+bucketsPerSeries-1)/bucketsPerSeries)
	}
	displayStep := step * stride
	found := map[string]bool{}
	observed := map[string][2]int64{}
	for lane, read := range reads {
		if read.err != nil {
			continue
		}
		for _, row := range read.series {
			key := row.Metric["dashboard_ref"]
			item, ok := pending[key]
			if !ok || item.target.Instant != (lane == 1) {
				continue
			}
			series := model.DashboardSeries{RefID: item.target.RefID, Metric: item.target.Metric, Labels: map[string]string{}, Points: []model.DashboardPoint{}}
			for _, label := range []string{item.target.GroupBy, "outcome", "ttl", "slot"} {
				if value := row.Metric[label]; label != "" && value != "" && len(value) <= 256 {
					series.Labels[label] = value
				}
			}
			values := row.Values
			if lane == 1 {
				values = [][]common.RawMessage{row.Value}
			}
			peak := !item.target.Instant && item.target.Metric == "monitor_active_requests"
			start := ((query.From + step*1000 - 1) / (step * 1000)) * step
			if peak {
				start = (query.From / (step * 1000)) * step
			}
			if lane == 0 {
				for ts := start; ts*1000 < query.To; ts += step {
					series.Points = append(series.Points, model.DashboardPoint{Ts: max(query.From, ts*1000)})
				}
			}
			for _, pair := range values {
				ts, value, ok := prometheusSample(pair, item.target.Metric == "monitor_billed_cny" || item.target.Metric == "monitor_billing_cny_per_minute")
				if !ok {
					continue
				}
				at := ts * 1000
				if lane == 1 {
					at = query.To - 1
				} else if peak && ts >= start {
					at = max(query.From, at)
				}
				if at < query.From || at >= query.To {
					continue
				}
				if lane == 1 {
					series.Points = append(series.Points, model.DashboardPoint{Ts: at, Value: &value})
				} else {
					index := (ts - start) / step
					if index < 0 || index >= int64(len(series.Points)) || (ts-start)%step != 0 {
						continue
					}
					series.Points[index].Value = &value
				}
				found[key] = true
				bounds := observed[key]
				if bounds[0] == 0 || at < bounds[0] {
					bounds[0] = at
				}
				bounds[1] = max(bounds[1], at)
				observed[key] = bounds
			}
			if len(series.Points) > 0 && found[key] {
				if lane == 0 && stride > 1 {
					series.Points = dashboardMonitoringExtrema(series.Points, int(stride))
				}
				result.Series = append(result.Series, series)
			}
		}
	}
	keys := make([]string, 0, len(pending))
	for key := range pending {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		item := pending[key]
		lane := 0
		if item.target.Instant {
			lane = 1
		}
		coverage := item.coverage
		bounds := observed[key]
		if !item.target.Instant && bounds[1] > bounds[0] {
			coverage.ObservedFrom, coverage.ObservedUntil = bounds[0], bounds[1]
		}
		if !item.target.Instant {
			coverage.EffectiveIntervalMS = displayStep * 1000
		}
		if !found[key] {
			coverage.Status, coverage.Reason = "partial", "monitoring_no_samples"
			if reads[lane].err != nil {
				coverage.Status, coverage.Reason = "unavailable", "monitoring_source_unavailable"
			}
			result.Series = append(result.Series, model.DashboardSeries{RefID: item.target.RefID, Metric: item.target.Metric, Labels: map[string]string{}, Points: []model.DashboardPoint{{Ts: query.To - 1}}})
		} else if !item.target.Instant && (bounds[0] > query.From+displayStep*2000 || bounds[1] < query.To-displayStep*2000) {
			coverage.Status, coverage.Reason = "partial", "monitoring_partial_range"
		}
		result.Coverage = append(result.Coverage, coverage)
	}
	return result
}

// Preserve measured extrema at their original timestamps, with a null marker
// wherever missing observations separate them or the neighboring buckets.
func dashboardMonitoringExtrema(points []model.DashboardPoint, stride int) []model.DashboardPoint {
	result := make([]model.DashboardPoint, 0, (len(points)+stride-1)/stride*5)
	for start := 0; start < len(points); start += stride {
		end := min(start+stride, len(points))
		low, high := -1, -1
		for i := start; i < end; i++ {
			if points[i].Value == nil {
				continue
			}
			if low < 0 || *points[i].Value < *points[low].Value {
				low = i
			}
			if high < 0 || *points[i].Value > *points[high].Value {
				high = i
			}
		}
		if low < 0 {
			result = append(result, points[start])
			continue
		}
		selected := []int{min(low, high)}
		if high != low {
			selected = append(selected, max(low, high))
		}
		selected = append(selected, end)
		previous := start
		for _, index := range selected {
			for i := previous; i < index; i++ {
				if points[i].Value == nil {
					result = append(result, points[i])
					break
				}
			}
			if index < end {
				result = append(result, points[index])
			}
			previous = index + 1
		}
	}
	return result
}
