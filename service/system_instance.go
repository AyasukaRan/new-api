package service

import (
	"context"
	"errors"
	"fmt"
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
	Sync  map[string]NodeSyncTopicState `json:"sync,omitempty"`
	Extra map[string]any                `json:"extra,omitempty"`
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
