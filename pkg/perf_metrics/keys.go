package perfmetrics

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"gorm.io/gorm"
)

// AdminKeyResult is deliberately separate from public performance DTOs.
// ObservedAt uses seconds; Success preserves an expired diagnostic observation,
// whereas CurrentAvailable is absent when a key is disabled or stale.
type AdminKeyResult struct {
	KeyIndex         int    `json:"key_index"`
	KeyHint          string `json:"key_hint"`
	Enabled          bool   `json:"enabled"`
	CurrentAvailable *bool  `json:"current_available,omitempty"`
	ObservedAt       int64  `json:"observed_at"`
	Success          *bool  `json:"success,omitempty"`
	Source           string `json:"source,omitempty"`
	StatusCode       int    `json:"status_code,omitempty"`
	Error            string `json:"error,omitempty"`
}

type AdminChannelResult struct {
	ChannelID         int              `json:"channel_id"`
	ChannelName       string           `json:"channel_name"`
	Status            int              `json:"status"`
	CurrentAvailable  *bool            `json:"current_available,omitempty"`
	CurrentObservedAt int64            `json:"current_observed_at,omitempty"`
	AvailabilityRate  *float64         `json:"availability_rate,omitempty"`
	Keys              []AdminKeyResult `json:"keys"`
}

type AdminModelResult struct {
	ModelName string               `json:"model_name"`
	Channels  []AdminChannelResult `json:"channels"`
}

// matchingChannelKeyObservation accepts legacy identities only when they bind
// to the current complete configuration. Mixed-version nodes can still write
// either format, so the latest observation wins; equal times prefer v2.
func matchingChannelKeyObservation(channel *model.Channel, modelName, key string, observations map[string]model.ChannelKeyObservation) (model.ChannelKeyObservation, bool) {
	id, err := model.ChannelKeyObservationID(channel, modelName, key)
	if err != nil {
		return model.ChannelKeyObservation{}, false
	}
	row, found := observations[id]
	legacyID, err := model.LegacyChannelKeyObservationID(channel, modelName, key)
	if err == nil {
		if legacyRow, legacyFound := observations[legacyID]; legacyFound && (!found || legacyRow.ObservedAt > row.ObservedAt) {
			return legacyRow, true
		}
	}
	return row, found
}

// currentChannelKeyAvailability shares the same three-state OR for both views.
// Every enabled key must have a fresh failure to declare the channel failed;
// one fresh success is sufficient, and unknown keys never become failures.
func currentChannelKeyAvailability(channel *model.Channel, modelName string, observations map[string]model.ChannelKeyObservation, now int64) currentAvailability {
	if channel.Status != common.ChannelStatusEnabled {
		return currentAvailability{}
	}
	keys := []string{channel.Key}
	if channel.ChannelInfo.IsMultiKey {
		keys = channel.GetKeys()
	}
	cutoff := now - operation_setting.ChannelTestInterval().Milliseconds()
	states := []currentAvailability{}
	for index, key := range keys {
		status, exists := channel.ChannelInfo.MultiKeyStatusList[index]
		if key == "" || (channel.ChannelInfo.IsMultiKey && exists && status != common.ChannelStatusEnabled) {
			continue
		}
		state := currentAvailability{}
		if row, found := matchingChannelKeyObservation(channel, modelName, key, observations); found {
			state.observedAt = row.ObservedAt / 1000
			if row.ObservedAt >= cutoff && row.ObservedAt <= now {
				state.available = common.GetPointer(row.Success)
			}
		}
		states = append(states, state)
	}
	return modelCurrentAvailability(states)
}

type channelKeyResultTarget struct {
	database *gorm.DB
	id       string
}

type channelKeyResult struct {
	database         *gorm.DB
	channel          model.Channel
	modelName        string
	key              string
	observedAt       int64
	attemptStartedAt int64
	success          bool
	statusCode       int
	errorMessage     string
}

type channelKeyResultBatch struct {
	latest   channelKeyResult
	recovery channelKeyResult
}

var channelKeyResults = struct {
	sync.Mutex
	flushMu sync.Mutex
	once    sync.Once
	wake    chan struct{}
	pending map[channelKeyResultTarget]channelKeyResultBatch
	dropped int
}{wake: make(chan struct{}, 1), pending: make(map[channelKeyResultTarget]channelKeyResultBatch)}

// RecordChannelKeyResult captures immutable attempt metadata before a retry.
// A single worker coalesces diagnostics without making the relay wait for SQL.
func RecordChannelKeyResult(info *relaycommon.RelayInfo, channel *model.Channel, success *bool, statusCode int, errorMessage string) {
	if model.DB == nil || info == nil || info.ChannelMeta == nil || info.ApiKey == "" || info.IsChannelTest || channel == nil || success == nil || channel.Key == "" {
		return
	}
	snapshot := *channel
	snapshot.Keys, snapshot.BalanceMonitor, snapshot.BalanceDetail = nil, nil, nil
	snapshot.ChannelInfo = model.ChannelInfo{IsMultiKey: channel.ChannelInfo.IsMultiKey, MultiKeyMode: channel.ChannelInfo.MultiKeyMode}
	for _, field := range []**string{&snapshot.BaseURL, &snapshot.OpenAIOrganization, &snapshot.ModelMapping, &snapshot.ParamOverride, &snapshot.HeaderOverride, &snapshot.Setting} {
		if *field != nil {
			value := **field
			*field = &value
		}
	}
	id, err := model.ChannelKeyObservationID(&snapshot, info.OriginModelName, info.ApiKey)
	if err != nil {
		return
	}
	if *success {
		errorMessage = ""
	} else {
		errorMessage = model.SanitizeChannelObservationError(&snapshot, info.ApiKey, errorMessage)
	}
	target := channelKeyResultTarget{database: model.DB, id: id}
	result := channelKeyResult{database: target.database, channel: snapshot, modelName: info.OriginModelName, key: info.ApiKey, observedAt: time.Now().UnixMilli(), attemptStartedAt: info.ChannelAttemptStartTime.UnixMilli(), success: *success, statusCode: statusCode, errorMessage: errorMessage}
	batch := channelKeyResultBatch{latest: result}
	if result.success {
		batch.recovery = result
	}
	channelKeyResults.Lock()
	if previous, found := channelKeyResults.pending[target]; found {
		channelKeyResults.pending[target] = mergeChannelKeyResults(previous, batch)
	} else if len(channelKeyResults.pending) < maxPendingChannelObservations {
		channelKeyResults.pending[target] = batch
	} else {
		channelKeyResults.dropped++
	}
	channelKeyResults.Unlock()
	channelKeyResults.once.Do(func() { go persistChannelKeyResults() })
	select {
	case channelKeyResults.wake <- struct{}{}:
	default:
	}
}

func mergeChannelKeyResults(earlier, later channelKeyResultBatch) channelKeyResultBatch {
	if earlier.latest.observedAt > later.latest.observedAt {
		later.latest = earlier.latest
	}
	// A later failure must not erase an earlier successful probe recovery.
	if earlier.recovery.success && (!later.recovery.success || earlier.recovery.recoveryAt() > later.recovery.recoveryAt()) {
		later.recovery = earlier.recovery
	}
	return later
}

func (result channelKeyResult) recoveryAt() int64 {
	if result.attemptStartedAt > 0 {
		return min(result.observedAt, result.attemptStartedAt)
	}
	return result.observedAt
}

func (result channelKeyResult) persist() error {
	return model.RecordChannelKeyObservationWithDB(result.database, &result.channel, result.modelName, result.key, result.observedAt, &result.success, result.statusCode, result.errorMessage, SourceRequest, result.attemptStartedAt)
}

func flushChannelKeyResults() error {
	channelKeyResults.flushMu.Lock()
	defer channelKeyResults.flushMu.Unlock()
	channelKeyResults.Lock()
	pending := channelKeyResults.pending
	dropped := channelKeyResults.dropped
	channelKeyResults.dropped = 0
	channelKeyResults.pending = make(map[channelKeyResultTarget]channelKeyResultBatch)
	channelKeyResults.Unlock()
	if dropped > 0 {
		common.SysError(fmt.Sprintf("channel key observation buffer full: dropped=%d", dropped))
	}
	var firstErr error
	for target, batch := range pending {
		if target.database != model.DB {
			continue
		}
		err := firstErr
		if err == nil && batch.recovery.success && (!batch.latest.success || batch.recovery.recoveryAt() != batch.latest.recoveryAt()) {
			err = batch.recovery.persist()
		}
		if err == nil {
			err = batch.latest.persist()
		}
		if err == nil {
			continue
		}
		channelKeyResults.Lock()
		if latest, found := channelKeyResults.pending[target]; found {
			channelKeyResults.pending[target] = mergeChannelKeyResults(batch, latest)
		} else if len(channelKeyResults.pending) < maxPendingChannelObservations {
			channelKeyResults.pending[target] = batch
		} else {
			channelKeyResults.dropped++
		}
		channelKeyResults.Unlock()
		if firstErr == nil {
			firstErr = fmt.Errorf("channel key observation persistence failed: channel_id=%d model=%q", batch.latest.channel.Id, batch.latest.modelName)
		}
	}
	return firstErr
}

func persistChannelKeyResults() {
	for range channelKeyResults.wake {
		for {
			if err := flushChannelKeyResults(); err != nil {
				common.SysError(err.Error())
				time.Sleep(time.Second)
				continue
			}
			break
		}
	}
}

// QueryAdminModel requires server-side administrator authorization at its route.
// It fetches credentials solely to match opaque identities and mask their hints;
// neither raw channel models nor observation fingerprints enter the response.
func QueryAdminModel(modelName string, hours int) (AdminModelResult, error) {
	result := AdminModelResult{ModelName: modelName, Channels: []AdminChannelResult{}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var channels []model.Channel
	if err := model.DB.WithContext(ctx).Order("id ASC").Find(&channels).Error; err != nil {
		return result, err
	}
	configured := channels[:0]
	ids := []int{}
	for _, channel := range channels {
		for _, name := range channel.GetModels() {
			if strings.TrimSpace(name) == modelName {
				configured = append(configured, channel)
				ids = append(ids, channel.Id)
				break
			}
		}
	}
	channels = configured
	observations, err := model.GetChannelKeyObservations(ids, modelName)
	if err != nil {
		return result, err
	}
	byID := make(map[string]model.ChannelKeyObservation, len(observations))
	for _, row := range observations {
		byID[row.ID] = row
	}
	currentStates, err := queryCurrentAvailability(channels)
	if err != nil {
		return result, err
	}
	buckets, err := queryChannelBuckets(modelName, 0, nil, hours, SourceRequest, SourceProbe, SourceRouteState)
	if err != nil {
		return result, err
	}
	observedSeries, fallbackSeries := map[int]map[int64]counters{}, map[int]map[int64]counters{}
	for key, value := range buckets {
		if key.source != SourceRequest && key.group != "" {
			continue
		}
		series := observedSeries
		if key.source == SourceRouteState {
			series = fallbackSeries
		}
		if series[key.channelID] == nil {
			series[key.channelID] = map[int64]counters{}
		}
		series[key.channelID][key.bucketTs] = addCounterValues(series[key.channelID][key.bucketTs], value)
	}
	now := time.Now().UnixMilli()
	cutoff := now - operation_setting.ChannelTestInterval().Milliseconds()
	for _, channel := range channels {
		entry := AdminChannelResult{ChannelID: channel.Id, ChannelName: channel.Name, Status: channel.Status, Keys: []AdminKeyResult{}}
		entry.AvailabilityRate, _ = mergeAvailabilityHistory(fallbackSeries[channel.Id], observedSeries[channel.Id])
		keys := []string{channel.Key}
		if channel.ChannelInfo.IsMultiKey {
			keys = channel.GetKeys()
		}
		for index, key := range keys {
			if key == "" {
				continue
			}
			keyStatus, exists := channel.ChannelInfo.MultiKeyStatusList[index]
			enabled := !channel.ChannelInfo.IsMultiKey || !exists || keyStatus == common.ChannelStatusEnabled
			keyResult := AdminKeyResult{KeyIndex: index, KeyHint: model.MaskTokenKey(key), Enabled: enabled}
			if row, found := matchingChannelKeyObservation(&channel, modelName, key, byID); found {
				keyResult.ObservedAt, keyResult.Success = row.ObservedAt/1000, common.GetPointer(row.Success)
				keyResult.Source, keyResult.StatusCode, keyResult.Error = row.Source, row.StatusCode, row.ErrorText
				if enabled && channel.Status == common.ChannelStatusEnabled && row.ObservedAt >= cutoff && row.ObservedAt <= now {
					keyResult.CurrentAvailable = keyResult.Success
				}
			}
			entry.Keys = append(entry.Keys, keyResult)
		}
		if channel.Status == common.ChannelStatusEnabled {
			state := currentStates[channel.Id][modelName]
			entry.CurrentAvailable, entry.CurrentObservedAt = state.available, state.observedAt
		}
		result.Channels = append(result.Channels, entry)
	}
	return result, nil
}
