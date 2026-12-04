/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
package perfmetrics

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"golang.org/x/sync/singleflight"
)

// These DTOs keep estimated Prometheus counts separate from the local exact
// integer collectors. Missing measurements remain null, never synthetic zeroes.
type GlobalLivePoint struct {
	Ts           int64    `json:"ts"`
	Model        string   `json:"model"`
	Requests     *float64 `json:"requests"`
	SuccessCount *float64 `json:"success_count"`
	LatencyMs    *float64 `json:"latency_ms"`
	TtftMs       *float64 `json:"ttft_ms"`
	Tps          *float64 `json:"tps"`
	P95Ms        *float64 `json:"p95_ms"`
	Concurrency  *float64 `json:"concurrency"`
	Samples      *float64 `json:"latency_sample_count"`
}

type MonitoringNode struct {
	Node string `json:"node"`
	Up   bool   `json:"up"`
}

type MonitoringCoverage struct {
	State             string           `json:"state"`
	Nodes             []MonitoringNode `json:"nodes"`
	ObservedFrom      *int64           `json:"observed_from"`
	ObservedUntil     *int64           `json:"observed_until"`
	ResolutionSeconds int64            `json:"resolution_seconds"`
}

type GlobalMonitoring struct {
	Scope                 string             `json:"scope"`
	Source                string             `json:"source"`
	Approximate           bool               `json:"approximate"`
	ScrapeIntervalSeconds int64              `json:"scrape_interval_seconds"`
	ModelsTruncated       bool               `json:"models_truncated"`
	Coverage              MonitoringCoverage `json:"coverage"`
}

type GlobalLiveDashboard struct {
	Monitoring      GlobalMonitoring  `json:"monitoring"`
	Instance        string            `json:"instance"`
	ObservedFrom    *int64            `json:"observed_from"`
	WindowStart     int64             `json:"window_start"`
	WindowEnd       int64             `json:"window_end"`
	StepSeconds     int64             `json:"step_seconds"`
	Active          *float64          `json:"active"`
	ModelsTruncated bool              `json:"models_truncated"`
	P95Limited      bool              `json:"p95_limited"`
	Series          []GlobalLivePoint `json:"series"`
	Totals          []GlobalLivePoint `json:"totals"`
	Summary         []GlobalLivePoint `json:"summary"`
	Total           GlobalLivePoint   `json:"total"`
}

type globalRequestDiagnostics struct {
	RequestCount       *float64 `json:"request_count"`
	SuccessCount       *float64 `json:"success_count"`
	AvgLatencyMs       *float64 `json:"avg_latency_ms"`
	AvgTtftMs          *float64 `json:"avg_ttft_ms"`
	AvgTps             *float64 `json:"avg_tps"`
	P95LatencyMs       *float64 `json:"p95_latency_ms"`
	PeakConcurrency    *float64 `json:"peak_concurrency"`
	LatencySampleCount *float64 `json:"latency_sample_count"`
}

type globalHourDiagnostics struct {
	Ts int64 `json:"ts"`
	globalRequestDiagnostics
}

type globalModelDiagnostics struct {
	ModelName string `json:"model_name"`
	globalRequestDiagnostics
}

type GlobalPerformanceSummary struct {
	Monitoring  GlobalMonitoring `json:"monitoring"`
	Summary     *Summary         `json:"summary"`
	WindowStart int64            `json:"window_start"`
	WindowEnd   int64            `json:"window_end"`
	Models      []ModelSummary   `json:"models"`
	Diagnostics struct {
		ObservedFrom *int64                   `json:"observed_from"`
		Total        globalRequestDiagnostics `json:"total"`
		Hours        []globalHourDiagnostics  `json:"hours"`
		Models       []globalModelDiagnostics `json:"models"`
	} `json:"diagnostics"`
}

func (point GlobalLivePoint) diagnostics() globalRequestDiagnostics {
	return globalRequestDiagnostics{RequestCount: point.Requests, SuccessCount: point.SuccessCount, AvgLatencyMs: point.LatencyMs, AvgTtftMs: point.TtftMs, AvgTps: point.Tps,
		P95LatencyMs: point.P95Ms, PeakConcurrency: point.Concurrency, LatencySampleCount: point.Samples}
}

func (result *GlobalLiveDashboard) PerformanceSummary() GlobalPerformanceSummary {
	value := GlobalPerformanceSummary{Monitoring: result.Monitoring, WindowStart: result.WindowStart, WindowEnd: result.WindowEnd, Models: []ModelSummary{}}
	value.Diagnostics.ObservedFrom = result.ObservedFrom
	value.Diagnostics.Total = result.Total.diagnostics()
	value.Diagnostics.Hours = []globalHourDiagnostics{}
	value.Diagnostics.Models = []globalModelDiagnostics{}
	for _, point := range result.Totals {
		value.Diagnostics.Hours = append(value.Diagnostics.Hours, globalHourDiagnostics{Ts: point.Ts, globalRequestDiagnostics: point.diagnostics()})
	}
	for _, point := range result.Summary {
		value.Diagnostics.Models = append(value.Diagnostics.Models, globalModelDiagnostics{ModelName: point.Model, globalRequestDiagnostics: point.diagnostics()})
	}
	return value
}

type prometheusQuerySeries struct {
	Metric map[string]string      `json:"metric"`
	Value  []common.RawMessage    `json:"value"`
	Values [][]common.RawMessage  `json:"values"`
	Points []model.DashboardPoint `json:"-"`
}

type prometheusQueryResponse struct {
	Status   string   `json:"status"`
	Warnings []string `json:"warnings"`
	Data     struct {
		ResultType string                  `json:"resultType"`
		Result     []prometheusQuerySeries `json:"result"`
	} `json:"data"`
}

var prometheusDashboardQueries = struct {
	sync.Mutex
	cache  map[string]*GlobalLiveDashboard
	group  singleflight.Group
	slots  chan struct{}
	client *http.Client
	now    func() time.Time
}{
	cache: make(map[string]*GlobalLiveDashboard), slots: make(chan struct{}, 2),
	now:    time.Now,
	client: &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
}

var ErrGlobalMonitoringUnavailable = errors.New("Global monitoring is temporarily unavailable")

func GlobalMonitoringConfigured() bool {
	return strings.TrimSpace(os.Getenv("PROMETHEUS_QUERY_URL")) != ""
}

// QueryGlobalDashboard performs only fixed administrator monitoring queries.
// Independent of relay/accounting: no network call is added to request handling.
func QueryGlobalDashboard(ctx context.Context, seconds, step int64, modelName string) (*GlobalLiveDashboard, error) {
	step = min(step, seconds)
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("PROMETHEUS_QUERY_URL")), "/")
	endpoint, err := url.Parse(base)
	if err != nil || endpoint.Host == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" ||
		seconds < 60 || seconds > 7*86400 || step < 60 || seconds/step > 1440 || len(modelName) > 512 {
		return nil, ErrGlobalMonitoringUnavailable
	}
	end := prometheusDashboardQueries.now().Unix() / 5 * 5
	key := fmt.Sprintf("%s/%d/%d/%d/%s", base, end, seconds, step, modelName)
	prometheusDashboardQueries.Lock()
	cached := prometheusDashboardQueries.cache[key]
	prometheusDashboardQueries.Unlock()
	if cached != nil {
		return cached, nil
	}
	result := prometheusDashboardQueries.group.DoChan(key, func() (any, error) {
		prometheusDashboardQueries.Lock()
		cached := prometheusDashboardQueries.cache[key]
		prometheusDashboardQueries.Unlock()
		if cached != nil {
			return cached, nil
		}
		select {
		case prometheusDashboardQueries.slots <- struct{}{}:
			defer func() { <-prometheusDashboardQueries.slots }()
		default:
			return nil, ErrGlobalMonitoringUnavailable
		}
		queryCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		value, err := queryPrometheusDashboard(queryCtx, base, end, seconds, step, modelName)
		if err != nil {
			return nil, ErrGlobalMonitoringUnavailable
		}
		prometheusDashboardQueries.Lock()
		for k, old := range prometheusDashboardQueries.cache {
			if old.WindowEnd < end {
				delete(prometheusDashboardQueries.cache, k)
			}
		}
		if len(prometheusDashboardQueries.cache) >= 16 {
			for k := range prometheusDashboardQueries.cache {
				delete(prometheusDashboardQueries.cache, k)
				break
			}
		}
		prometheusDashboardQueries.cache[key] = value
		prometheusDashboardQueries.Unlock()
		return value, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case answer := <-result:
		if answer.Err != nil {
			return nil, answer.Err
		}
		return answer.Val.(*GlobalLiveDashboard), nil
	}
}

const monitoredTargets = `node!="",slot=~"main|bridge|blue|green"`

func prometheusDashboardExpression(seconds int64, modelFilter string, totalRows, modelRows bool) string {
	window := strconv.FormatInt(seconds, 10) + "s"
	selector := monitoredTargets + modelFilter
	var expressions []string
	for _, byModel := range []bool{false, true} {
		if (byModel && !modelRows) || (!byModel && !totalRows) {
			continue
		}
		group, histGroup, scope := "", "le", "total"
		if byModel {
			group, histGroup, scope = "model", "model,le", "model"
		}
		sum := func(metric, extra string) string {
			if group == "" {
				return fmt.Sprintf("sum(increase(%s{%s%s}[%s]))", metric, selector, extra, window)
			}
			return fmt.Sprintf("sum by (%s)(increase(%s{%s%s}[%s]))", group, metric, selector, extra, window)
		}
		latencyCount := sum("new_api_request_duration_seconds_count", "")
		fields := []struct{ name, expression string }{
			{"requests", sum("new_api_requests_total", `,outcome=~"success|failure"`)},
			{"success", sum("new_api_requests_total", `,outcome="success"`)},
			{"latency", "1000*(" + sum("new_api_request_duration_seconds_sum", "") + ")/(" + latencyCount + " > 0)"},
			{"ttft", "1000*(" + sum("new_api_ttft_seconds_sum", "") + ")/(" + sum("new_api_ttft_seconds_count", "") + " > 0)"},
			{"tps", "(" + sum("new_api_generated_tokens_total", "") + ")/(" + sum("new_api_generation_seconds_total", "") + " > 0)"},
			{"p95", fmt.Sprintf("1000*histogram_quantile(0.95,sum by (%s)(increase(new_api_request_duration_seconds_bucket{%s}[%s])))", histGroup, selector, window)},
			{"samples", latencyCount},
		}
		for _, field := range fields {
			expressions = append(expressions, fmt.Sprintf(`label_replace(label_replace((%s),"stat","%s","__name__",".*"),"scope","%s","__name__",".*")`, field.expression, field.name, scope))
		}
	}
	if totalRows && modelFilter == "" {
		expressions = append(expressions, fmt.Sprintf(`label_replace(label_replace(max_over_time((sum(new_api_requests_active{%s}))[%s:5s]),"stat","peak","__name__",".*"),"scope","total","__name__",".*")`, monitoredTargets, window))
	}
	if totalRows {
		expressions = append(expressions,
			fmt.Sprintf(`label_replace((max by (node)(up{%s})),"stat","up","__name__",".*")`, monitoredTargets),
			fmt.Sprintf(`label_replace((sum(new_api_requests_active{%s})),"stat","active","__name__",".*")`, monitoredTargets))
	}
	return strings.Join(expressions, " or ")
}

func queryPrometheus(ctx context.Context, base, expression string, start, end, step int64, matrixPointLimit int) ([]prometheusQuerySeries, error) {
	path := "/api/v1/query"
	form := url.Values{"query": {expression}, "timeout": {"2s"}, "time": {strconv.FormatInt(end, 10)}}
	if step > 0 {
		path = "/api/v1/query_range"
		form.Del("time")
		form.Set("start", strconv.FormatInt(start, 10))
		form.Set("end", strconv.FormatInt(end, 10))
		form.Set("step", strconv.FormatInt(step, 10))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := prometheusDashboardQueries.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, ErrGlobalMonitoringUnavailable
	}
	const maxResponse = 32 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil || len(body) > maxResponse {
		return nil, ErrGlobalMonitoringUnavailable
	}
	var result prometheusQueryResponse
	decode := common.Unmarshal
	if matrixPointLimit > 0 {
		decode = common.UnmarshalNoCopy
	}
	if decode(body, &result) != nil || result.Status != "success" || len(result.Warnings) > 0 ||
		(step == 0 && matrixPointLimit == 0 && result.Data.ResultType != "vector") || ((step > 0 || matrixPointLimit > 0) && result.Data.ResultType != "matrix") {
		return nil, ErrGlobalMonitoringUnavailable
	}
	if matrixPointLimit > 0 {
		points := 0
		if len(result.Data.Result) > 64 {
			return nil, ErrGlobalMonitoringUnavailable
		}
		for _, series := range result.Data.Result {
			points += len(series.Values)
			if points > matrixPointLimit {
				return nil, ErrGlobalMonitoringUnavailable
			}
		}
	}
	return result.Data.Result, nil
}

func prometheusSample(pair []common.RawMessage, signed bool) (int64, float64, bool) {
	if len(pair) != 2 {
		return 0, 0, false
	}
	var timestamp float64
	var text string
	if common.Unmarshal(pair[0], &timestamp) != nil || common.Unmarshal(pair[1], &text) != nil {
		return 0, 0, false
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || (!signed && value < 0) || math.IsNaN(timestamp) || math.IsInf(timestamp, 0) || timestamp < 0 || timestamp > float64(math.MaxInt64) {
		return 0, 0, false
	}
	return int64(timestamp), value, true
}

func setGlobalPoint(point *GlobalLivePoint, stat string, value float64) {
	switch stat {
	case "requests":
		point.Requests = &value
	case "success":
		point.SuccessCount = &value
	case "latency":
		point.LatencyMs = &value
	case "ttft":
		point.TtftMs = &value
	case "tps":
		point.Tps = &value
	case "p95":
		point.P95Ms = &value
	case "peak":
		point.Concurrency = &value
	case "samples":
		point.Samples = &value
	}
}

func (point *GlobalLivePoint) completeCounts() {
	// A reported completed-request count proves that this model was observed.
	// Success counters are created lazily; an absent success series then means 0.
	if point.Requests != nil && point.SuccessCount == nil {
		value := 0.0
		point.SuccessCount = &value
	}
}

func queryPrometheusDashboard(ctx context.Context, base string, end, seconds, step int64, modelName string) (*GlobalLiveDashboard, error) {
	filter := ""
	if modelName != "" {
		filter = ",model=" + strconv.Quote(modelName)
	}
	summary, err := queryPrometheus(ctx, base, prometheusDashboardExpression(seconds, filter, true, true), 0, end, 0, 0)
	if err != nil {
		return nil, err
	}
	result := &GlobalLiveDashboard{WindowStart: end - seconds, WindowEnd: end, StepSeconds: step,
		Series: []GlobalLivePoint{}, Totals: []GlobalLivePoint{}, Summary: []GlobalLivePoint{}, Total: GlobalLivePoint{Ts: end - seconds, Model: modelName},
		Monitoring: GlobalMonitoring{Scope: "global", Source: "prometheus", Approximate: true, ScrapeIntervalSeconds: 5, Coverage: MonitoringCoverage{State: "none", Nodes: []MonitoringNode{}, ResolutionSeconds: 5}}}
	models := map[string]*GlobalLivePoint{}
	for _, series := range summary {
		_, value, ok := prometheusSample(series.Value, false)
		if !ok {
			continue
		}
		switch series.Metric["stat"] {
		case "up":
			result.Monitoring.Coverage.Nodes = append(result.Monitoring.Coverage.Nodes, MonitoringNode{Node: series.Metric["node"], Up: value > 0})
			continue
		case "active":
			result.Active = &value
			continue
		}
		if series.Metric["scope"] == "total" {
			setGlobalPoint(&result.Total, series.Metric["stat"], value)
			continue
		}
		name := series.Metric["model"]
		if name == "" {
			continue
		}
		if models[name] == nil {
			models[name] = &GlobalLivePoint{Ts: result.WindowStart, Model: name}
		}
		setGlobalPoint(models[name], series.Metric["stat"], value)
	}
	result.Total.completeCounts()
	for _, point := range models {
		point.completeCounts()
		result.Summary = append(result.Summary, *point)
	}
	slices.SortFunc(result.Summary, func(a, b GlobalLivePoint) int {
		var left, right float64
		if a.Requests != nil {
			left = *a.Requests
		}
		if b.Requests != nil {
			right = *b.Requests
		}
		if left != right {
			if left > right {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Model, b.Model)
	})
	if len(result.Summary) > liveModelLimit {
		result.Summary = result.Summary[:liveModelLimit]
		result.ModelsTruncated = true
		result.Monitoring.ModelsTruncated = true
	}
	modelNames := make([]string, 0, len(result.Summary))
	for _, point := range result.Summary {
		modelNames = append(modelNames, regexp.QuoteMeta(point.Model))
	}
	// Totals always include all models; limit only the per-model chart payload.
	expression := prometheusDashboardExpression(step, filter, true, false)
	if len(modelNames) > 0 {
		expression += " or " + prometheusDashboardExpression(step, ",model=~"+strconv.Quote(strings.Join(modelNames, "|")), false, true)
	}
	rows, err := queryPrometheus(ctx, base, expression, result.WindowStart+step, end, step, 0)
	if err != nil {
		return nil, err
	}
	type pointKey struct {
		ts    int64
		model string
	}
	points := map[pointKey]*GlobalLivePoint{}
	// Explicit null buckets break chart lines across scrape gaps. Omitting a
	// timestamp would connect the observations on either side of the outage.
	for ts := result.WindowStart + step; ts <= end; ts += step {
		points[pointKey{ts - step, ""}] = &GlobalLivePoint{Ts: ts - step}
		for _, point := range result.Summary {
			points[pointKey{ts - step, point.Model}] = &GlobalLivePoint{Ts: ts - step, Model: point.Model}
		}
	}
	for _, series := range rows {
		for _, pair := range series.Values {
			ts, value, ok := prometheusSample(pair, false)
			if !ok {
				continue
			}
			if series.Metric["stat"] == "up" {
				if value > 0 {
					coverage := &result.Monitoring.Coverage
					if coverage.ObservedFrom == nil || ts < *coverage.ObservedFrom {
						v := ts
						coverage.ObservedFrom = &v
					}
					if coverage.ObservedUntil == nil || ts > *coverage.ObservedUntil {
						v := ts
						coverage.ObservedUntil = &v
					}
				}
				continue
			}
			if series.Metric["stat"] == "active" {
				continue
			}
			name := series.Metric["model"]
			if series.Metric["scope"] == "total" {
				name = ""
			}
			key := pointKey{ts - step, name}
			if point := points[key]; point != nil {
				setGlobalPoint(point, series.Metric["stat"], value)
			}
		}
	}
	for key, point := range points {
		point.completeCounts()
		if key.model == "" {
			result.Totals = append(result.Totals, *point)
		} else {
			result.Series = append(result.Series, *point)
		}
	}
	sortPoints := func(a, b GlobalLivePoint) int {
		if a.Ts != b.Ts {
			if a.Ts < b.Ts {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Model, b.Model)
	}
	slices.SortFunc(result.Series, sortPoints)
	slices.SortFunc(result.Totals, sortPoints)
	coverage := &result.Monitoring.Coverage
	up := 0
	for _, node := range coverage.Nodes {
		if node.Up {
			up++
		}
	}
	if up > 0 {
		coverage.State = "partial"
		if up == len(coverage.Nodes) {
			coverage.State = "complete"
		}
	}
	slices.SortFunc(coverage.Nodes, func(a, b MonitoringNode) int { return strings.Compare(a.Node, b.Node) })
	result.ObservedFrom = coverage.ObservedFrom
	return result, nil
}
