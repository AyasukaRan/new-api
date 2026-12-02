//go:build !windows

package model

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func tryLockSatelliteTraceSpool(file *os.File) (bool, error) {
	err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return false, nil
	}
	return err == nil, err
}

func unlockSatelliteTraceSpool(file *os.File) {
	_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
}

func getSatelliteTraceSpoolDiskSpace(directory string) (uint64, uint64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(directory, &stat); err != nil {
		return 0, 0, err
	}
	return uint64(stat.Blocks) * uint64(stat.Bsize), uint64(stat.Bavail) * uint64(stat.Bsize), nil
}
