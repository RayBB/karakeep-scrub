//go:build !darwin && !linux

package main

import "os"

// isTerminal is a best-effort fallback for platforms without an ioctl check.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
