package perfmetrics

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"gorm.io/gorm"
)

const maxPendingChannelObservations = 4096

type channelActivityPair struct {
	database  *gorm.DB
	channelID int
	modelName string
}

type channelActiveRequests struct {
	count         int
	nextHeartbeat time.Time
}

// One worker renews and persists leases; requests only update bounded memory.
var channelRequestActivity = struct {
	sync.Mutex
	flushMu sync.Mutex
	once    sync.Once
	wake    chan struct{}
	entries map[channelActivityPair]*channelActiveRequests
	pending map[channelActivityPair]model.ChannelModelActivity
	dropped int
}{wake: make(chan struct{}, 1), entries: make(map[channelActivityPair]*channelActiveRequests), pending: make(map[channelActivityPair]model.ChannelModelActivity)}

// BeginChannelRequest captures the attempt's pair before retries can change
// RelayInfo. Cancellation and the returned completion callback are idempotent.
// Activity must still be recorded when optional performance metrics are off.
func BeginChannelRequest(ctx context.Context, info *relaycommon.RelayInfo, channelID int) func(success *bool) {
	if model.DB == nil || info == nil || info.IsChannelTest || channelID <= 0 || strings.TrimSpace(info.OriginModelName) == "" || utf8.RuneCountInString(info.OriginModelName) > 128 {
		return func(*bool) {}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return func(*bool) {}
	}
	pair := channelActivityPair{database: model.DB, channelID: channelID, modelName: info.OriginModelName}
	channelRequestActivity.Lock()
	entry := channelRequestActivity.entries[pair]
	if entry == nil {
		if len(channelRequestActivity.entries) >= maxPendingChannelObservations {
			channelRequestActivity.dropped++
			channelRequestActivity.Unlock()
			return func(*bool) {}
		}
		entry = &channelActiveRequests{nextHeartbeat: time.Now()}
		channelRequestActivity.entries[pair] = entry
	}
	entry.count++
	channelRequestActivity.Unlock()
	channelRequestActivity.once.Do(func() { go renewChannelRequestActivity() })
	select {
	case channelRequestActivity.wake <- struct{}{}:
	default:
	}

	var cleanupOnce, resultOnce sync.Once
	finish := func(success *bool) bool {
		cleaned := false
		cleanupOnce.Do(func() {
			cleaned = true
			channelRequestActivity.Lock()
			entry.count--
			if entry.count == 0 {
				delete(channelRequestActivity.entries, pair)
			}
			channelRequestActivity.Unlock()
			recordChannelRequestActivity(pair, time.Now().UnixMilli(), 0, success)
		})
		return cleaned
	}
	stopCancellation := context.AfterFunc(ctx, func() { finish(nil) })
	return func(success *bool) {
		resultOnce.Do(func() {
			stopCancellation()
			if !finish(success) && success != nil {
				recordChannelRequestActivity(pair, time.Now().UnixMilli(), 0, success)
			}
		})
	}
}

// HasActiveChannelRequest prevents local probes from racing the asynchronous
// first lease write. Other nodes use the renewable SQL lease as before.
func HasActiveChannelRequest(channelID int, modelName string) bool {
	channelRequestActivity.Lock()
	defer channelRequestActivity.Unlock()
	return channelRequestActivity.entries[channelActivityPair{database: model.DB, channelID: channelID, modelName: modelName}] != nil
}

func recordChannelRequestActivity(pair channelActivityPair, at, activeUntil int64, success *bool) {
	row := model.ChannelModelActivity{ChannelID: pair.channelID, ModelName: pair.modelName, LastRequestAt: at, RequestActiveUntil: activeUntil}
	if success != nil {
		row.LastResultAt, row.LastResultSuccess = at, *success
	}
	channelRequestActivity.Lock()
	if previous, found := channelRequestActivity.pending[pair]; found {
		channelRequestActivity.pending[pair] = mergeRequestActivity(previous, row)
	} else if len(channelRequestActivity.pending) < maxPendingChannelObservations {
		channelRequestActivity.pending[pair] = row
	} else {
		channelRequestActivity.dropped++
	}
	channelRequestActivity.Unlock()
	select {
	case channelRequestActivity.wake <- struct{}{}:
	default:
	}
}

func mergeRequestActivity(earlier, later model.ChannelModelActivity) model.ChannelModelActivity {
	later.LastRequestAt = max(earlier.LastRequestAt, later.LastRequestAt)
	later.RequestActiveUntil = max(earlier.RequestActiveUntil, later.RequestActiveUntil)
	if earlier.LastResultAt > later.LastResultAt {
		later.LastResultAt, later.LastResultSuccess = earlier.LastResultAt, earlier.LastResultSuccess
	}
	return later
}

func flushChannelRequestActivity() error {
	channelRequestActivity.flushMu.Lock()
	defer channelRequestActivity.flushMu.Unlock()
	now := time.Now()
	lease := min(30*time.Second, operation_setting.ChannelTestInterval())
	channelRequestActivity.Lock()
	pending := channelRequestActivity.pending
	dropped := channelRequestActivity.dropped
	channelRequestActivity.dropped = 0
	channelRequestActivity.pending = make(map[channelActivityPair]model.ChannelModelActivity)
	for pair, entry := range channelRequestActivity.entries {
		if pair.database != model.DB {
			delete(channelRequestActivity.entries, pair)
			continue
		}
		if entry.nextHeartbeat.After(now) {
			continue
		}
		row := model.ChannelModelActivity{ChannelID: pair.channelID, ModelName: pair.modelName, LastRequestAt: now.UnixMilli(), RequestActiveUntil: now.Add(lease).UnixMilli()}
		pending[pair] = mergeRequestActivity(pending[pair], row)
		entry.nextHeartbeat = now.Add(lease / 3)
	}
	channelRequestActivity.Unlock()
	if dropped > 0 {
		common.SysError(fmt.Sprintf("channel activity observation buffer full: dropped=%d", dropped))
	}
	var firstErr error
	for pair, row := range pending {
		// Retired database generations must not leak into a replacement store.
		if pair.database != model.DB {
			continue
		}
		err := firstErr
		if err == nil {
			err = model.RecordChannelModelRequestBatchWithDB(pair.database, row)
		}
		if err != nil {
			channelRequestActivity.Lock()
			if latest, found := channelRequestActivity.pending[pair]; found {
				channelRequestActivity.pending[pair] = mergeRequestActivity(row, latest)
			} else if len(channelRequestActivity.pending) < maxPendingChannelObservations {
				channelRequestActivity.pending[pair] = row
			} else {
				channelRequestActivity.dropped++
			}
			channelRequestActivity.Unlock()
			if firstErr == nil {
				firstErr = fmt.Errorf("channel activity persistence failed: channel_id=%d model=%q: %w", row.ChannelID, row.ModelName, err)
			}
		}
	}
	return firstErr
}

// FlushChannelObservations drains activity and key observations during shutdown or component replacement.
func FlushChannelObservations() error {
	return errors.Join(flushChannelRequestActivity(), flushChannelKeyResults())
}

func renewChannelRequestActivity() {
	for {
		if err := flushChannelRequestActivity(); err != nil {
			common.SysError(err.Error())
			// A failing database never causes request goroutines to queue behind it.
			time.Sleep(time.Second)
		}
		channelRequestActivity.Lock()
		var next time.Time
		if len(channelRequestActivity.pending) > 0 {
			next = time.Now()
		}
		for _, entry := range channelRequestActivity.entries {
			if next.IsZero() || entry.nextHeartbeat.Before(next) {
				next = entry.nextHeartbeat
			}
		}
		channelRequestActivity.Unlock()
		if next.IsZero() {
			<-channelRequestActivity.wake
			continue
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-channelRequestActivity.wake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-timer.C:
		}
	}
}
