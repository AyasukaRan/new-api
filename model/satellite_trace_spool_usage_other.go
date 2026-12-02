//go:build !linux

package model

import "os"

func getSatelliteTraceSpoolUsage(root *os.Root, _ *os.File) (*satelliteTraceSpoolUsage, error) {
	return scanSatelliteTraceSpoolUsage(root)
}
