package service

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sync"

	"github.com/QuantumNous/new-api/common"
)

var componentWorkers sync.WaitGroup

// ValidateComponentWorkers catches a misspelled lane before a process can report ready.
func ValidateComponentWorkers() error {
	lane := os.Getenv("SYNC_LANE")
	if lane == "" {
		return nil
	}
	if common.AppComponent != common.ComponentSync || !slices.Contains([]string{
		SatelliteSyncModeConfig, SatelliteSyncModeLogs, SatelliteSyncModeHeartbeat,
		SatelliteSyncModeKeyUsage, "daily_quota", "archive", "observations",
	}, lane) {
		return fmt.Errorf("SYNC_LANE requires APP_COMPONENT=sync and a supported synchronization lane")
	}
	return nil
}

func componentSyncLaneEnabled(lane string) bool {
	if common.SatelliteReceiverOnly || !common.ComponentEnabled(common.ComponentSync) {
		return false
	}
	configured := os.Getenv("SYNC_LANE")
	return configured == "" || configured == lane
}

func startComponentWorker(run func()) {
	componentWorkers.Add(1)
	go func() {
		defer componentWorkers.Done()
		run()
	}()
}

// WaitComponentWorkers is called after cancellation and before closing either database.
func WaitComponentWorkers(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		componentWorkers.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
