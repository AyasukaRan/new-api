package model

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// DashboardObservation is a sealed one-second measurement, independent of
// settlement and request tracing. OriginKey makes retried node delivery idempotent.
type DashboardObservation struct {
	ID               int64  `json:"id" gorm:"primaryKey"`
	OriginKey        string `json:"origin_key" gorm:"size:64;uniqueIndex"`
	NodeName         string `json:"node" gorm:"size:128;index:idx_dashboard_observation_node_ts,priority:1"`
	Instance         string `json:"instance" gorm:"size:64"`
	Ts               int64  `json:"ts" gorm:"index;index:idx_dashboard_observation_node_ts,priority:2"`
	Username         string `json:"user" gorm:"size:128"`
	ModelName        string `json:"model" gorm:"size:128"`
	UseGroup         string `json:"group" gorm:"size:64"`
	ChannelID        int    `json:"channel"`
	Requests         int64  `json:"requests"`
	Errors           int64  `json:"errors"`
	LatencySumMS     int64  `json:"latency_sum_ms"`
	TtftSumMS        int64  `json:"ttft_sum_ms"`
	TtftCount        int64  `json:"ttft_count"`
	OutputTokens     int64  `json:"output_tokens"`
	GenerationMS     int64  `json:"generation_ms"`
	Active           int64  `json:"active"`
	Dropped          int64  `json:"dropped"`
	Histogram        []byte `json:"histogram"`
	HistogramLimited bool   `json:"histogram_limited"`
}

// This row also records a stable database generation so a reset cannot silently
// reuse an old peer cursor. It never contains credentials.
type DashboardObservationCheckpoint struct {
	NodeName   string `gorm:"primaryKey;size:128"`
	Generation string `gorm:"size:64"`
	Cursor     int64
	UpdatedAt  int64
	GapSince   int64
}

// These are the same finite bounds used by the request-token Prometheus histogram.
var DashboardTokenBounds = [...]int64{0, 1, 8, 32, 128, 512, 1024, 2048, 4096, 8192, 16384, 32768, 65536, 98304, 131072, 196608, 262144, 393216, 524288, 786432, 1048576, 1572864, 2097152, 4194304, 8388608, 16777216, 2147483647}

// Counts are disjoint buckets, so node/time aggregation preserves the request
// distribution. Sums remain exact; only quantiles use bucket interpolation.
type DashboardTokenDistribution struct {
	Count   int64                               `json:"count"`
	Sum     [4]int64                            `json:"sum"`
	Buckets [4][len(DashboardTokenBounds)]int64 `json:"buckets"`
}

// Version 1 extends the existing JSON column; old latency-array rows remain readable.
type DashboardObservationHistogram struct {
	Version int                         `json:"version"`
	Latency [][2]int64                  `json:"latency"`
	Tokens  *DashboardTokenDistribution `json:"tokens,omitempty"`
}

func (distribution *DashboardTokenDistribution) Observe(values [4]int64) {
	distribution.Count++
	for kind, value := range values {
		distribution.Sum[kind] += value
		index, _ := slices.BinarySearch(DashboardTokenBounds[:], value)
		distribution.Buckets[kind][index]++
	}
}

func (distribution *DashboardTokenDistribution) Merge(other *DashboardTokenDistribution) error {
	if other.Count < 0 || distribution.Count > math.MaxInt64-other.Count {
		return ErrDashboardInvalid
	}
	distribution.Count += other.Count
	for kind := range distribution.Sum {
		if other.Sum[kind] < 0 || distribution.Sum[kind] > math.MaxInt64-other.Sum[kind] {
			return ErrDashboardInvalid
		}
		distribution.Sum[kind] += other.Sum[kind]
		for index, count := range other.Buckets[kind] {
			if count < 0 || distribution.Buckets[kind][index] > math.MaxInt64-count {
				return ErrDashboardInvalid
			}
			distribution.Buckets[kind][index] += count
		}
	}
	return nil
}

func (distribution *DashboardTokenDistribution) Quantile(kind int, quantile float64) float64 {
	rank := quantile * float64(distribution.Count)
	previous := int64(0)
	for index, count := range distribution.Buckets[kind] {
		if rank <= float64(count) && count > 0 {
			if index == 0 {
				return 0
			}
			return float64(previous) + float64(DashboardTokenBounds[index]-previous)*rank/float64(count)
		}
		rank -= float64(count)
		previous = DashboardTokenBounds[index]
	}
	return float64(previous)
}

func decodeDashboardHistogram(encoded []byte) (DashboardObservationHistogram, error) {
	histogram := DashboardObservationHistogram{}
	encoded = bytes.TrimSpace(encoded)
	if len(encoded) == 0 || bytes.Equal(encoded, []byte("null")) {
		return histogram, nil
	}
	if encoded[0] == '[' {
		err := common.Unmarshal(encoded, &histogram.Latency)
		return histogram, err
	}
	if common.Unmarshal(encoded, &histogram) != nil || histogram.Version != 1 {
		return histogram, ErrDashboardInvalid
	}
	return histogram, nil
}

func DashboardRequestTokenMetric(metric string) (kind int, statistic string, found bool) {
	prefix, statistic, ok := strings.Cut(metric, "_tokens_")
	if !ok || !slices.Contains([]string{"mean", "p95", "p99"}, statistic) {
		return 0, "", false
	}
	kind = slices.Index([]string{"input", "output", "cache_read", "cache_write"}, prefix)
	return kind, statistic, kind >= 0
}

func DashboardObservationKey(row DashboardObservation) string {
	encoded, _ := common.Marshal([]any{row.NodeName, row.Instance, row.Ts, row.Username, row.ModelName, row.UseGroup, row.ChannelID})
	return fmt.Sprintf("%x", sha256.Sum256(encoded))
}

func validDashboardObservation(row DashboardObservation, node string) bool {
	if node == "" || row.NodeName != node || len(node) > 128 || row.OriginKey != DashboardObservationKey(row) || len(row.Instance) == 0 || len(row.Instance) > 64 || row.Ts <= 0 || row.Ts > time.Now().Add(time.Minute).Unix() || len(row.Username) > 128 || len(row.ModelName) > 128 || len(row.UseGroup) > 64 || row.ChannelID < 0 || row.Requests < 0 || row.Errors < 0 || row.Errors > row.Requests || row.Requests > 1_000_000 || row.Active < 0 || row.Active > 1_000_000 || row.Dropped < 0 || row.Dropped > math.MaxInt32 || row.LatencySumMS < 0 || row.TtftSumMS < 0 || row.TtftCount < 0 || row.TtftCount > row.Requests || row.OutputTokens < 0 || row.GenerationMS < 0 || len(row.Histogram) > 8192 {
		return false
	}
	histogram, err := decodeDashboardHistogram(row.Histogram)
	if err != nil {
		return false
	}
	if len(histogram.Latency) > 256 {
		return false
	}
	if row.LatencySumMS > row.Requests*7*24*3600*1000 || row.TtftSumMS > row.LatencySumMS || row.GenerationMS > row.LatencySumMS || row.OutputTokens > row.Requests*math.MaxInt32 {
		return false
	}
	count, previous := int64(0), int64(-1)
	for _, pair := range histogram.Latency {
		if pair[0] < 0 || pair[0] <= previous || pair[0] > 7*24*3600*1000 || pair[1] <= 0 || pair[1] > row.Requests-count {
			return false
		}
		count += pair[1]
		previous = pair[0]
	}
	if !row.HistogramLimited && count != row.Requests {
		return false
	}
	if tokens := histogram.Tokens; tokens != nil {
		if tokens.Count < 0 || tokens.Count > row.Requests {
			return false
		}
		for kind, sum := range tokens.Sum {
			if sum < 0 || sum > tokens.Count*math.MaxInt32 {
				return false
			}
			count := int64(0)
			for _, value := range tokens.Buckets[kind] {
				if value < 0 || value > tokens.Count-count {
					return false
				}
				count += value
			}
			if count != tokens.Count {
				return false
			}
		}
	}
	return true
}

func SaveDashboardObservations(ctx context.Context, node string, rows []DashboardObservation) error {
	if len(rows) == 0 {
		return nil
	}
	if len(rows) > 1000 {
		return ErrDashboardQueryLimit
	}
	for i := range rows {
		if !validDashboardObservation(rows[i], node) {
			return ErrDashboardInvalid
		}
		rows[i].ID = 0
	}
	return DB.WithContext(ctx).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "origin_key"}}, DoNothing: true}).CreateInBatches(rows, 100).Error
}

type DashboardObservationBatch struct {
	Node       string                 `json:"node"`
	Generation string                 `json:"generation"`
	Cursor     int64                  `json:"cursor"`
	More       bool                   `json:"more"`
	Gap        bool                   `json:"gap"`
	Rows       []DashboardObservation `json:"rows"`
}

func ExportDashboardObservations(ctx context.Context, node, generation string, cursor int64) (*DashboardObservationBatch, error) {
	if node == "" || len(node) > 128 || cursor < 0 {
		return nil, ErrDashboardInvalid
	}
	var checkpoint DashboardObservationCheckpoint
	err := DB.WithContext(ctx).Where("node_name = ?", "@local").Take(&checkpoint).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		checkpoint = DashboardObservationCheckpoint{NodeName: "@local", Generation: common.GetUUID(), UpdatedAt: time.Now().Unix()}
		if err = DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&checkpoint).Error; err != nil {
			return nil, err
		}
		err = DB.WithContext(ctx).Where("node_name = ?", "@local").Take(&checkpoint).Error
	}
	if err != nil {
		return nil, err
	}
	result := &DashboardObservationBatch{Node: node, Generation: checkpoint.Generation, Rows: []DashboardObservation{}}
	if generation != checkpoint.Generation {
		cursor = 0
		result.Gap = generation != ""
	}
	var oldest int64
	if err = DB.WithContext(ctx).Model(&DashboardObservation{}).Where("node_name = ?", node).Select("COALESCE(MIN(id), 0)").Scan(&oldest).Error; err != nil {
		return nil, err
	}
	result.Gap = result.Gap || (cursor > 0 && oldest > cursor+1)
	if err = DB.WithContext(ctx).Where("node_name = ? AND id > ?", node, cursor).Order("id").Limit(501).Find(&result.Rows).Error; err != nil {
		return nil, err
	}
	result.More = len(result.Rows) > 500
	if result.More {
		result.Rows = result.Rows[:500]
	}
	result.Cursor = cursor
	if len(result.Rows) > 0 {
		result.Cursor = result.Rows[len(result.Rows)-1].ID
	}
	return result, nil
}

// Import commits the deduplicated batch and cursor together. A partial write
// cannot acknowledge measurements which were not stored.
func ImportDashboardObservations(ctx context.Context, node string, batch DashboardObservationBatch) error {
	if node == "" || batch.Node != node || len(batch.Rows) > 500 || len(batch.Generation) != 32 || batch.Cursor < 0 {
		return ErrDashboardInvalid
	}
	last := int64(0)
	for _, row := range batch.Rows {
		if row.ID <= last || row.ID > batch.Cursor || !validDashboardObservation(row, node) {
			return ErrDashboardInvalid
		}
		last = row.ID
	}
	if len(batch.Rows) > 0 && batch.Cursor != last {
		return ErrDashboardInvalid
	}
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&DashboardObservationCheckpoint{NodeName: node}).Error; err != nil {
			return err
		}
		var previous DashboardObservationCheckpoint
		err := lockForUpdate(tx).Where("node_name = ?", node).Take(&previous).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil && previous.Generation == batch.Generation && previous.Cursor > batch.Cursor {
			return ErrDashboardInvalid
		}
		rows := slices.Clone(batch.Rows)
		for i := range rows {
			rows[i].ID = 0
		}
		if len(rows) > 0 {
			if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "origin_key"}}, DoNothing: true}).CreateInBatches(rows, 100).Error; err != nil {
				return err
			}
		}
		state := DashboardObservationCheckpoint{NodeName: node, Generation: batch.Generation, Cursor: batch.Cursor, UpdatedAt: time.Now().Unix(), GapSince: previous.GapSince}
		if batch.Gap {
			state.GapSince = state.UpdatedAt
		}
		return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "node_name"}}, DoUpdates: clause.AssignmentColumns([]string{"generation", "cursor", "updated_at", "gap_since"})}).Create(&state).Error
	})
}

func GetDashboardObservationCheckpoint(ctx context.Context, node string) (DashboardObservationCheckpoint, error) {
	var state DashboardObservationCheckpoint
	err := DB.WithContext(ctx).Where("node_name = ?", node).Take(&state).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = nil
	}
	return state, err
}

type dashboardObservationAggregate struct {
	requests, errors, latency, ttft, ttftCount, output, generation int64
	hist                                                           map[int64]int64
	histLimited                                                    bool
	active                                                         map[int64]int64
	tokens                                                         *DashboardTokenDistribution
}

type dashboardObservationData struct {
	groups                      map[string]map[int64]*dashboardObservationAggregate
	heartbeats                  map[string]map[int64]int64
	requiredNodes               []string
	droppedBuckets              map[string]map[int64]bool
	dropped                     bool
	incomplete                  bool
	observedFrom, observedUntil int64
}

func queryDashboardObservationData(ctx context.Context, query DashboardQuery, target DashboardTarget, step int64) (*dashboardObservationData, error) {
	firstSecond, afterLastSecond := query.From/1000, (query.To+999)/1000
	bucketSQL := "ts - (ts % " + strconv.FormatInt(step, 10) + ")"
	tx := DB.WithContext(ctx).Model(&DashboardObservation{}).Where("ts >= ? AND ts < ?", firstSecond, afterLastSecond)
	for column, values := range map[string][]string{"username": target.Filters.Users, "model_name": target.Filters.Models, "use_group": target.Filters.Groups, "node_name": target.Filters.Nodes} {
		if len(values) > 0 {
			tx = tx.Where(column+" IN ?", values)
		}
	}
	if len(target.Filters.Channels) > 0 {
		tx = tx.Where("channel_id IN ?", target.Filters.Channels)
	}
	data := &dashboardObservationData{groups: map[string]map[int64]*dashboardObservationAggregate{}, heartbeats: map[string]map[int64]int64{}, droppedBuckets: map[string]map[int64]bool{}}
	groups := data.groups
	var dropped []struct {
		NodeName string
		BucketTs int64
	}
	dropQuery := DB.WithContext(ctx).Model(&DashboardObservation{}).Where("ts >= ? AND ts < ? AND dropped > 0", firstSecond, afterLastSecond)
	if len(target.Filters.Nodes) > 0 {
		dropQuery = dropQuery.Where("node_name IN ?", target.Filters.Nodes)
	}
	if err := dropQuery.Select("node_name, " + bucketSQL + " AS bucket_ts").Group("node_name, " + bucketSQL).Scan(&dropped).Error; err != nil {
		return nil, err
	}
	data.dropped = len(dropped) > 0
	for _, bucket := range dropped {
		if data.droppedBuckets[bucket.NodeName] == nil {
			data.droppedBuckets[bucket.NodeName] = map[int64]bool{}
		}
		data.droppedBuckets[bucket.NodeName][bucket.BucketTs] = true
	}
	var peers []DashboardObservationCheckpoint
	peerQuery := DB.WithContext(ctx).Where("node_name <> ?", "@local")
	if len(target.Filters.Nodes) > 0 {
		peerQuery = peerQuery.Where("node_name IN ?", target.Filters.Nodes)
	}
	if err := peerQuery.Find(&peers).Error; err != nil {
		return nil, err
	}
	for _, peer := range peers {
		if (peer.GapSince >= query.From/1000 && peer.GapSince <= query.To/1000) || (query.To > time.Now().Add(-15*time.Second).UnixMilli() && peer.UpdatedAt < time.Now().Add(-15*time.Second).Unix()) {
			data.incomplete = true
		}
	}
	// Only node-wide heartbeats prove that a quiet second was observed. The
	// request rows themselves cannot distinguish inactivity from missing samples.
	type heartbeatWindow struct {
		NodeName                                 string
		BucketTs, FirstTs, LastTs, SampleSeconds int64
	}
	var windows []heartbeatWindow
	windowQuery := DB.WithContext(ctx).Model(&DashboardObservation{}).
		Where("ts >= ? AND ts < ? AND username = ? AND model_name = ? AND use_group = ? AND channel_id = ?", firstSecond, afterLastSecond, "", "", "", 0)
	if len(target.Filters.Nodes) > 0 {
		windowQuery = windowQuery.Where("node_name IN ?", target.Filters.Nodes)
	}
	if err := windowQuery.Select("node_name, " + bucketSQL + " AS bucket_ts, MIN(ts) AS first_ts, MAX(ts) AS last_ts, COUNT(DISTINCT ts) AS sample_seconds").Group("node_name, " + bucketSQL).Scan(&windows).Error; err != nil {
		return nil, err
	}
	expectedNodes := map[string]bool{}
	for _, node := range target.Filters.Nodes {
		expectedNodes[node] = true
	}
	if len(target.Filters.Nodes) == 0 && common.NodeName != "" {
		expectedNodes[common.NodeName] = true
	}
	for _, peer := range peers {
		expectedNodes[peer.NodeName] = true
	}
	nodeWindows := map[string]heartbeatWindow{}
	for _, window := range windows {
		if data.heartbeats[window.NodeName] == nil {
			data.heartbeats[window.NodeName] = map[int64]int64{}
		}
		data.heartbeats[window.NodeName][window.BucketTs] = window.SampleSeconds
		nodeWindow, exists := nodeWindows[window.NodeName]
		if !exists {
			nodeWindow = window
		} else {
			nodeWindow.FirstTs = min(nodeWindow.FirstTs, window.FirstTs)
			nodeWindow.LastTs = max(nodeWindow.LastTs, window.LastTs)
			nodeWindow.SampleSeconds += window.SampleSeconds
		}
		nodeWindows[window.NodeName] = nodeWindow
		expectedNodes[window.NodeName] = true
	}
	for node := range expectedNodes {
		data.requiredNodes = append(data.requiredNodes, node)
	}
	from, until := query.From, query.To
	windowNodes := map[string]bool{}
	for _, window := range nodeWindows {
		windowNodes[window.NodeName] = true
		delete(expectedNodes, window.NodeName)
		from = max(from, window.FirstTs*1000)
		until = min(until, (window.LastTs+1)*1000)
		if window.SampleSeconds != window.LastTs-window.FirstTs+1 {
			data.incomplete = true
		}
	}
	if len(expectedNodes) > 0 {
		data.incomplete = true
	}
	if len(windows) > 0 && len(expectedNodes) == 0 && from < until {
		data.observedFrom = from
		data.observedUntil = until
	}
	var rows []DashboardObservation
	count := 0
	err := tx.Order("id").FindInBatches(&rows, 500, func(_ *gorm.DB, _ int) error {
		for _, row := range rows {
			count++
			if count > 500_000 {
				return ErrDashboardQueryLimit
			}
			if !windowNodes[row.NodeName] {
				if !slices.Contains(data.requiredNodes, row.NodeName) {
					data.requiredNodes = append(data.requiredNodes, row.NodeName)
				}
				data.incomplete = true
				data.observedFrom = 0
				data.observedUntil = 0
			}
			dimension := ""
			switch target.GroupBy {
			case "user":
				dimension = row.Username
			case "model":
				dimension = row.ModelName
			case "group":
				dimension = row.UseGroup
			case "channel":
				dimension = strconv.Itoa(row.ChannelID)
			case "node":
				dimension = row.NodeName
			}
			if row.Username == "" && target.GroupBy != "node" && target.GroupBy != "" {
				continue
			}
			if groups[dimension] == nil {
				if len(groups) >= 1000 {
					return ErrDashboardQueryLimit
				}
				groups[dimension] = map[int64]*dashboardObservationAggregate{}
			}
			ts := row.Ts - row.Ts%step
			bucket := groups[dimension][ts]
			if bucket == nil {
				bucket = &dashboardObservationAggregate{hist: map[int64]int64{}, active: map[int64]int64{}}
				groups[dimension][ts] = bucket
			}
			for _, counter := range []struct {
				target *int64
				value  int64
			}{
				{&bucket.requests, row.Requests}, {&bucket.errors, row.Errors}, {&bucket.latency, row.LatencySumMS}, {&bucket.ttft, row.TtftSumMS}, {&bucket.ttftCount, row.TtftCount}, {&bucket.output, row.OutputTokens}, {&bucket.generation, row.GenerationMS},
			} {
				if counter.value < 0 || *counter.target > math.MaxInt64-counter.value {
					return ErrDashboardInvalid
				}
				*counter.target += counter.value
			}
			bucket.active[row.Ts] += row.Active
			bucket.histLimited = bucket.histLimited || row.HistogramLimited
			histogram, decodeErr := decodeDashboardHistogram(row.Histogram)
			if decodeErr != nil {
				return ErrDashboardInvalid
			}
			for _, pair := range histogram.Latency {
				if len(bucket.hist) >= 16384 && bucket.hist[pair[0]] == 0 {
					bucket.histLimited = true
					continue
				}
				bucket.hist[pair[0]] += pair[1]
			}
			if histogram.Tokens != nil {
				if bucket.tokens == nil {
					bucket.tokens = &DashboardTokenDistribution{}
				}
				if err := bucket.tokens.Merge(histogram.Tokens); err != nil {
					return err
				}
			}
		}
		return nil
	}).Error
	if err == nil && len(windows) > 0 && target.GroupBy == "" {
		if groups[""] == nil {
			groups[""] = map[int64]*dashboardObservationAggregate{}
		}
	}
	// Explicit gaps keep native time-series renderers from connecting two known
	// samples across a missing node/second. A heartbeat is required for zero too.
	points := 0
	for _, buckets := range groups {
		for ts := firstSecond - firstSecond%step; ts < afterLastSecond; ts += step {
			points++
			if points > 50_000 {
				return nil, ErrDashboardQueryLimit
			}
			if buckets[ts] == nil {
				buckets[ts] = &dashboardObservationAggregate{hist: map[int64]int64{}, active: map[int64]int64{}}
			}
		}
	}
	return data, err
}

func dashboardObservationSeries(query DashboardQuery, target DashboardTarget, step int64, data *dashboardObservationData) ([]DashboardSeries, DashboardCoverage) {
	coverage := DashboardCoverage{RefID: target.RefID, Metric: target.Metric, Source: "request_observations", Status: "partial", Reason: "observed_since_collection_started", EffectiveIntervalMS: step * 1000, Unit: "short", ObservedFrom: data.observedFrom, ObservedUntil: data.observedUntil}
	tokenKind, tokenStatistic, tokenMetric := DashboardRequestTokenMetric(target.Metric)
	if tokenMetric {
		coverage.Unit = "count:tokens/request"
		coverage.Reason = "reported_request_token_usage"
	}
	if slices.Contains([]string{"avg_latency_ms", "avg_ttft_ms", "p95_latency_ms"}, target.Metric) {
		coverage.Unit = "ms"
	}
	if target.Metric == "success_rate" {
		coverage.Unit = "percent"
	}
	switch target.Metric {
	case "qps":
		coverage.Unit = "count:req/s"
	case "avg_tps":
		coverage.Unit = "count:tok/s"
	case "rpm":
		coverage.Unit = "count:req/min"
	case "tpm":
		coverage.Unit = "count:tok/min"
	}
	if target.Metric == "active_requests" || target.Metric == "peak_concurrency" {
		coverage.Reason = "concurrency_sampled_1s"
	}
	if data.incomplete {
		coverage.Reason = "node_observations_incomplete"
	}
	if data.dropped {
		coverage.Reason = "observation_queue_dropped"
	}
	series := []DashboardSeries{}
	for dimension, buckets := range data.groups {
		item := DashboardSeries{RefID: target.RefID, Metric: target.Metric, Labels: map[string]string{}, Points: []DashboardPoint{}}
		if target.GroupBy != "" {
			item.Labels[target.GroupBy] = dimension
		}
		for ts, bucket := range buckets {
			var value *float64
			number := float64(0)
			known := true
			nodes := data.requiredNodes
			if target.GroupBy == "node" {
				nodes = []string{dimension}
			}
			completeBucket := len(nodes) > 0
			secondsRequired := min((query.To+999)/1000, ts+step) - max(query.From/1000, ts)
			for _, node := range nodes {
				if data.heartbeats[node][ts] != secondsRequired || data.droppedBuckets[node][ts] {
					completeBucket = false
					break
				}
			}
			seconds := float64(max(int64(1), min(query.To, (ts+step)*1000)-max(query.From, ts*1000))) / 1000
			switch target.Metric {
			case "requests":
				number = float64(bucket.requests)
			case "errors":
				number = float64(bucket.errors)
			case "qps":
				number = float64(bucket.requests) / seconds
			case "rpm":
				number = float64(bucket.requests) * 60 / seconds
			case "success_rate":
				known = bucket.requests > 0
				if known {
					number = 100 * float64(bucket.requests-bucket.errors) / float64(bucket.requests)
				}
			case "avg_latency_ms":
				known = bucket.requests > 0
				if known {
					number = float64(bucket.latency) / float64(bucket.requests)
				}
			case "avg_ttft_ms":
				known = bucket.ttftCount > 0
				if known {
					number = float64(bucket.ttft) / float64(bucket.ttftCount)
				}
			case "avg_tps":
				known = bucket.generation > 0
				if known {
					number = float64(bucket.output) * 1000 / float64(bucket.generation)
				}
			case "p95_latency_ms":
				known = bucket.requests > 0 && !bucket.histLimited
				if bucket.histLimited {
					coverage.Reason = "latency_histogram_limit"
				}
				if known {
					durations := make([]int64, 0, len(bucket.hist))
					for duration := range bucket.hist {
						durations = append(durations, duration)
					}
					slices.Sort(durations)
					rank := bucket.requests - bucket.requests/20
					for _, duration := range durations {
						rank -= bucket.hist[duration]
						if rank <= 0 {
							number = float64(duration)
							break
						}
					}
				}
			case "active_requests", "peak_concurrency":
				last := int64(-1)
				for sampled, active := range bucket.active {
					if target.Metric == "peak_concurrency" {
						number = max(number, float64(active))
					} else if sampled > last {
						last = sampled
						number = float64(active)
					}
				}
			default:
				known = false
			}
			if tokenMetric {
				known = bucket.tokens != nil && bucket.tokens.Count > 0
				if known {
					switch tokenStatistic {
					case "mean":
						number = float64(bucket.tokens.Sum[tokenKind]) / float64(bucket.tokens.Count)
					case "p95":
						number = bucket.tokens.Quantile(tokenKind, .95)
					case "p99":
						number = bucket.tokens.Quantile(tokenKind, .99)
					}
				}
			}
			if known && completeBucket && !math.IsNaN(number) && !math.IsInf(number, 0) {
				value = &number
			}
			item.Points = append(item.Points, DashboardPoint{Ts: max(query.From, ts*1000), Value: value})
		}
		slices.SortFunc(item.Points, func(a, b DashboardPoint) int {
			if a.Ts < b.Ts {
				return -1
			}
			if a.Ts > b.Ts {
				return 1
			}
			return 0
		})
		series = append(series, item)
	}
	slices.SortFunc(series, func(a, b DashboardSeries) int {
		return strings.Compare(a.Labels[target.GroupBy], b.Labels[target.GroupBy])
	})
	if len(series) == 0 {
		coverage.Status = "unavailable"
		coverage.Reason = "no_request_observations"
	}
	return series, coverage
}
