//go:build darwin

package main

import (
	"os"
	"syscall"
	"unsafe"
)

// isTerminal reports whether f is attached to a terminal. Checking the file mode
// is not enough: /dev/null is a character device, and that is what a test suite
// or a cron job hands you. An ioctl is the real test.
func isTerminal(f *os.File) bool {
	var termios syscall.Termios
	_, _, errno := syscall.Syscall6(
		syscall.SYS_IOCTL,
		f.Fd(),
		uintptr(syscall.TIOCGETA),
		uintptr(unsafe.Pointer(&termios)),
		0, 0, 0,
	)
	return errno == 0
}
