package service

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"

	"github.com/bytedance/gopkg/util/gopool"
)

const systemInstanceReportInterval = 30 * time.Second

var systemInstanceReporterOnce sync.Once

// systemInstanceReportMu orders the heartbeat and the writes after a sync, so
// an older snapshot never lands after a newer one.
var systemInstanceReportMu sync.Mutex

type SystemInstanceInfo struct {
	SchemaVersion int                       `json:"schema_version"`
	Node          common.NodeIdentity       `json:"node"`
	Role          SystemInstanceRoleInfo    `json:"role"`
	Runtime       SystemInstanceRuntimeInfo `json:"runtime"`
	Host          SystemInstanceHostInfo    `json:"host"`
	Resources     SystemInstanceResources   `json:"resources"`
	// Sync is what this node has applied of each sync topic.
	Sync           map[string]NodeSyncTopicState  `json:"sync,omitempty"`
	SatelliteSync  *SatelliteSyncProgress         `json:"satellite_sync,omitempty"`
	ConsumeLogging *model.SatelliteConsumeLogging `json:"consume_logging,omitempty"`
	Extra          map[string]any                 `json:"extra,omitempty"`
}

type SystemInstanceRoleInfo struct {
	IsMaster    bool `json:"is_master"`
	IsSatellite bool `json:"is_satellite,omitempty"`
}

type SystemInstanceRuntimeInfo struct {
	Version   string `json:"version"`
	GOOS      string `json:"goos"`
	GOARCH    string `json:"goarch"`
	StartedAt int64  `json:"started_at"`
}

type SystemInstanceHostInfo struct {
	Hostname string `json:"hostname"`
}

type SystemInstanceResources struct {
	CPU     SystemInstanceResourceUsage  `json:"cpu"`
	Memory  SystemInstanceResourceUsage  `json:"memory"`
	Storage SystemInstanceStorageMetrics `json:"storage"`
}

type SystemInstanceResourceUsage struct {
	UsagePercent float64 `json:"usage_percent"`
}

type SystemInstanceStorageMetrics struct {
	TotalBytes  uint64  `json:"total_bytes"`
	UsedBytes   uint64  `json:"used_bytes"`
	FreeBytes   uint64  `json:"free_bytes"`
	UsedPercent float64 `json:"used_percent"`
}

func StartSystemInstanceReporter() {
	systemInstanceReporterOnce.Do(func() {
		gopool.Go(func() {
			reportSystemInstanceWithLog()

			ticker := time.NewTicker(systemInstanceReportInterval)
			defer ticker.Stop()
			for range ticker.C {
				reportSystemInstanceWithLog()
			}
		})
	})
}

func ReportCurrentSystemInstance() error {
	systemInstanceReportMu.Lock()
	defer systemInstanceReportMu.Unlock()
	info, err := currentSystemInstanceInfo()
	if err != nil {
		return err
	}
	return model.UpsertSystemInstance(info.Node.Name, info, info.Runtime.StartedAt, common.GetTimestamp())
}

func currentSystemInstanceInfo() (*SystemInstanceInfo, error) {
	identity := common.GetNodeIdentity()
	hostname, hostnameErr := os.Hostname()
	if strings.TrimSpace(identity.Name) == "" {
		if hostnameErr != nil || strings.TrimSpace(hostname) == "" {
			return nil, fmt.Errorf("system instance node name is empty")
		}
		identity.Name = hostname
		identity.Source = common.NodeNameSourceHostname
		identity.ManuallyConfigured = false
		identity.ShouldConfigureManually = true
	}
	systemStatus := common.GetSystemStatus()
	diskInfo := common.GetDiskSpaceInfo()
	info := SystemInstanceInfo{
		SchemaVersion: 1,
		Node:          identity,
		Role: SystemInstanceRoleInfo{
			IsMaster:    common.IsMasterNode,
			IsSatellite: common.IsSatellite(),
		},
		Runtime: SystemInstanceRuntimeInfo{
			Version:   common.Version,
			GOOS:      runtime.GOOS,
			GOARCH:    runtime.GOARCH,
			StartedAt: common.StartTime,
		},
		Host: SystemInstanceHostInfo{
			Hostname: hostname,
		},
		Resources: SystemInstanceResources{
			CPU: SystemInstanceResourceUsage{
				UsagePercent: systemStatus.CPUUsage,
			},
			Memory: SystemInstanceResourceUsage{
				UsagePercent: systemStatus.MemoryUsage,
			},
			Storage: SystemInstanceStorageMetrics{
				TotalBytes:  diskInfo.Total,
				UsedBytes:   diskInfo.Used,
				FreeBytes:   diskInfo.Free,
				UsedPercent: diskInfo.UsedPercent,
			},
		},
		Sync: NodeSyncStates(),
	}
	if info.Role.IsSatellite {
		info.Role.IsMaster = false
		info.Sync = nil
		info.SatelliteSync = currentSatelliteSyncProgress()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		info.ConsumeLogging, _ = model.GetSatelliteConsumeLogging(ctx)
		cancel()
	}
	return &info, nil
}

var ErrInvalidSatelliteInstance = errors.New("invalid satellite instance heartbeat")

// RecordSatelliteSystemInstance accepts only the identity authenticated by the
// sync endpoint. Heartbeat time is the primary's receipt time, never peer input.
func RecordSatelliteSystemInstance(ctx context.Context, nodeID string, info *SystemInstanceInfo, receivedAt int64) error {
	if info == nil {
		return nil // Older nodes do not send instance metadata.
	}
	if !ValidSatelliteNodeID(nodeID) || strings.EqualFold(nodeID, strings.TrimSpace(common.NodeName)) || info.Node.Name != nodeID ||
		info.SchemaVersion != 1 || !info.Role.IsSatellite || info.Runtime.StartedAt <= 0 || info.Runtime.StartedAt > receivedAt+90 {
		return ErrInvalidSatelliteInstance
	}
	// Whitelist typed runtime fields. Arbitrary extensions and shared-database
	// sync revisions cannot be copied from an independent satellite.
	safe := SystemInstanceInfo{
		SchemaVersion: 1,
		Node:          info.Node,
		Role:          SystemInstanceRoleInfo{IsSatellite: true},
		Runtime:       info.Runtime,
		Host:          info.Host,
		Resources:     info.Resources,
	}
	if progress := info.SatelliteSync; progress != nil {
		if progress.UpdatedAt < 0 || progress.UpdatedAt > receivedAt+90 {
			return ErrInvalidSatelliteInstance
		}
		for _, lane := range []SatelliteSyncLaneProgress{progress.Config, progress.Logs, progress.Traces} {
			if lane.UpdatedAt < 0 || lane.UpdatedAt > receivedAt+90 || lane.LastStartedAtMS < 0 || lane.LastStartedAtMS > (receivedAt+90)*1000 || lane.LastTransferAtMS < 0 || lane.LastTransferAtMS > (receivedAt+90)*1000 ||
				lane.LastSuccessAt < 0 || lane.LastSuccessAt > receivedAt+90 || lane.LastFailureAt < 0 || lane.LastFailureAt > receivedAt+90 || lane.DurationMS < 0 || lane.DurationMS > 3600000 || lane.LastAckCount < 0 || lane.LastAckCount > 128 ||
				lane.PendingCount != nil && *lane.PendingCount < 0 || lane.OldestPendingAt != nil && (*lane.OldestPendingAt < 0 || *lane.OldestPendingAt > receivedAt+90) {
				return ErrInvalidSatelliteInstance
			}
			if lane.AcknowledgedCount < 0 || lane.RateWindowSeconds < 0 || lane.RateWindowSeconds > 60 ||
				math.IsNaN(lane.RatePerSecond) || math.IsInf(lane.RatePerSecond, 0) || lane.RatePerSecond < 0 ||
				math.IsNaN(lane.BytesPerSecond) || math.IsInf(lane.BytesPerSecond, 0) || lane.BytesPerSecond < 0 {
				return ErrInvalidSatelliteInstance
			}
			if lane.ErrorCode != "" && lane.ErrorCode != "sync_failed" && lane.ErrorCode != "queue_unavailable" {
				return ErrInvalidSatelliteInstance
			}
			if lane.Digest != "" {
				decoded, err := hex.DecodeString(lane.Digest)
				if err != nil || len(decoded) != 32 {
					return ErrInvalidSatelliteInstance
				}
			}
		}
		if daily := progress.DailyQuota; daily != nil {
			if daily.UpdatedAt < 0 || daily.UpdatedAt > receivedAt+90 || daily.SnapshotAt < 0 || daily.SnapshotAt > receivedAt+90 ||
				daily.ProcessedCount < 0 || daily.RemainingCount < 0 || daily.TotalCount < daily.RemainingCount ||
				daily.ProcessedCount != daily.TotalCount-daily.RemainingCount || daily.PendingSyncCount < 0 ||
				daily.PendingSyncCount > daily.TotalCount || daily.ErrorCode != "" && daily.ErrorCode != "queue_unavailable" {
				return ErrInvalidSatelliteInstance
			}
		}
		safe.SatelliteSync = progress
	}
	if logging := info.ConsumeLogging; logging != nil {
		if logging.Since < 0 || logging.Since > receivedAt+90 || (logging.Enabled && logging.Since == 0) {
			return ErrInvalidSatelliteInstance
		}
		safe.ConsumeLogging = &model.SatelliteConsumeLogging{Enabled: logging.Enabled, Since: logging.Since}
	}
	encoded, err := common.Marshal(safe)
	if err != nil || len(encoded) > 16*1024 {
		return ErrInvalidSatelliteInstance
	}
	return model.UpsertSatelliteSystemInstance(ctx, nodeID, string(encoded), safe.Runtime.StartedAt, receivedAt)
}

func reportSystemInstanceWithLog() {
	if err := ReportCurrentSystemInstance(); err != nil {
		logger.LogWarn(context.Background(), common.LogText("system instance report failed: %v", err))
	}
}

type SatelliteSyncLaneProgress struct {
	Active            bool    `json:"active"`
	UpdatedAt         int64   `json:"updated_at"`
	LastStartedAtMS   int64   `json:"last_started_at_ms"`
	LastTransferAtMS  int64   `json:"last_transfer_at_ms"`
	PendingCount      *int64  `json:"pending_count,omitempty"`
	OldestPendingAt   *int64  `json:"oldest_pending_at,omitempty"`
	LastSuccessAt     int64   `json:"last_success_at"`
	LastFailureAt     int64   `json:"last_failure_at"`
	DurationMS        int64   `json:"duration_ms"`
	LastAckCount      int     `json:"last_ack_count"`
	ErrorCode         string  `json:"error_code,omitempty"`
	Digest            string  `json:"digest,omitempty"`
	AcknowledgedCount int64   `json:"acknowledged_count"`
	RatePerSecond     float64 `json:"rate_per_second"`
	BytesPerSecond    float64 `json:"bytes_per_second"`
	RateWindowSeconds int64   `json:"rate_window_seconds"`
	transfers         []satelliteSyncTransfer
}

type SatelliteSyncProgress struct {
	UpdatedAt  int64                                   `json:"updated_at"`
	Config     SatelliteSyncLaneProgress               `json:"config"`
	Logs       SatelliteSyncLaneProgress               `json:"logs"`
	Traces     SatelliteSyncLaneProgress               `json:"traces"`
	DailyQuota *model.DailyQuotaInitializationProgress `json:"daily_quota,omitempty"`
}

type satelliteSyncTransfer struct {
	at    int64
	count int64
	bytes int64
}

var satelliteProgressMu sync.Mutex
var satelliteProgress SatelliteSyncProgress

func recordSatelliteSyncTransfer(mode string, acknowledged int, compressedBytes int64) {
	satelliteProgressMu.Lock()
	defer satelliteProgressMu.Unlock()
	var lane *SatelliteSyncLaneProgress
	switch mode {
	case SatelliteSyncModeLogs:
		lane = &satelliteProgress.Logs
	case SatelliteSyncModeTraces:
		lane = &satelliteProgress.Traces
	default:
		return
	}
	if acknowledged <= 0 {
		return
	}
	lane.AcknowledgedCount += int64(acknowledged)
	// Workers send at most four batches per second; keep only a bounded minute.
	if len(lane.transfers) == 256 {
		copy(lane.transfers, lane.transfers[1:])
		lane.transfers = lane.transfers[:255]
	}
	lane.transfers = append(lane.transfers, satelliteSyncTransfer{at: common.GetTimestamp(), count: int64(acknowledged), bytes: compressedBytes})
}

func (lane *SatelliteSyncLaneProgress) updateTransferRates(now int64) {
	lane.RateWindowSeconds = max(1, min(60, now-common.StartTime))
	var acknowledged, compressedBytes int64
	first := 0
	for i, transfer := range lane.transfers {
		if transfer.at <= now-60 {
			first = i + 1
			continue
		}
		acknowledged += transfer.count
		compressedBytes += transfer.bytes
	}
	lane.transfers = lane.transfers[first:]
	lane.RatePerSecond = float64(acknowledged) / float64(lane.RateWindowSeconds)
	lane.BytesPerSecond = float64(compressedBytes) / float64(lane.RateWindowSeconds)
}

func recordDailyQuotaInitializationProgress(ctx context.Context) {
	if !common.IsSatellite() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	progress, err := model.GetSatelliteDailyQuotaProgress(ctx)
	satelliteProgressMu.Lock()
	defer satelliteProgressMu.Unlock()
	if err != nil {
		progress = &model.DailyQuotaInitializationProgress{}
		if previous := satelliteProgress.DailyQuota; previous != nil {
			*progress = *previous
		}
		progress.ErrorCode = "queue_unavailable"
		progress.UpdatedAt = common.GetTimestamp()
	}
	satelliteProgress.DailyQuota = progress
}

func recordSatelliteSyncProgress(mode string, active bool, started time.Time, acknowledged int, err error) {
	satelliteProgressMu.Lock()
	defer satelliteProgressMu.Unlock()
	var lane *SatelliteSyncLaneProgress
	switch mode {
	case SatelliteSyncModeConfig:
		lane = &satelliteProgress.Config
	case SatelliteSyncModeLogs:
		lane = &satelliteProgress.Logs
	case SatelliteSyncModeTraces:
		lane = &satelliteProgress.Traces
	default:
		return
	}
	now := common.GetTimestamp()
	lane.Active = active
	lane.UpdatedAt = now
	satelliteProgress.UpdatedAt = now
	if active {
		lane.LastStartedAtMS = started.UnixMilli()
		return
	}
	if mode != SatelliteSyncModeConfig && acknowledged == 0 && err == nil {
		lane.ErrorCode = ""
		return
	}
	lane.DurationMS = time.Since(started).Milliseconds()
	lane.LastAckCount = acknowledged
	if err != nil {
		lane.LastFailureAt, lane.ErrorCode = now, "sync_failed"
	} else {
		lane.ErrorCode = ""
		if mode == SatelliteSyncModeConfig || acknowledged > 0 {
			lane.LastSuccessAt = now
		}
		if acknowledged > 0 {
			lane.LastTransferAtMS = time.Now().UnixMilli()
		}
	}
}

func setSatelliteConfigProgressDigest(digest string) {
	satelliteProgressMu.Lock()
	defer satelliteProgressMu.Unlock()
	satelliteProgress.Config.Digest = digest
}

func currentSatelliteSyncProgress() *SatelliteSyncProgress {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	states, err := model.SatelliteLogQueueStates(ctx)
	satelliteProgressMu.Lock()
	defer satelliteProgressMu.Unlock()
	if err == nil {
		var logs, traces, oldestLog, oldestTrace int64
		for _, state := range states {
			switch state.Kind {
			case "log":
				logs = state.PendingCount
				oldestLog = state.OldestPendingAt
			case "trace", "trace_chunk":
				traces += state.PendingCount
				if oldestTrace == 0 || state.OldestPendingAt < oldestTrace {
					oldestTrace = state.OldestPendingAt
				}
			}
		}
		satelliteProgress.Logs.PendingCount, satelliteProgress.Logs.OldestPendingAt = &logs, &oldestLog
		satelliteProgress.Traces.PendingCount, satelliteProgress.Traces.OldestPendingAt = &traces, &oldestTrace
		if satelliteProgress.Logs.ErrorCode == "queue_unavailable" {
			satelliteProgress.Logs.ErrorCode = ""
		}
		if satelliteProgress.Traces.ErrorCode == "queue_unavailable" {
			satelliteProgress.Traces.ErrorCode = ""
		}
		satelliteProgress.UpdatedAt = common.GetTimestamp()
	} else {
		satelliteProgress.Logs.ErrorCode, satelliteProgress.Traces.ErrorCode = "queue_unavailable", "queue_unavailable"
	}
	satelliteProgress.Logs.updateTransferRates(common.GetTimestamp())
	satelliteProgress.Traces.updateTransferRates(common.GetTimestamp())
	progress := satelliteProgress
	return &progress
}
