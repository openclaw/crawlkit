//go:build !darwin && !linux

package store

import "fmt"

const dbPathFD = -1

func prepareLongDBFile(_, _ string, _ dbPublisher, err error) error {
	return fmt.Errorf("prepare sqlite db: %w", err)
}
