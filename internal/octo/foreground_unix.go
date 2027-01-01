//go:build unix

package octo

import (
	"os"

	"golang.org/x/sys/unix"
)

// inForeground reports whether this process belongs to its terminal's
// foreground group, which is who the terminal sends Ctrl-C to.
func inForeground() bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	defer func() { _ = tty.Close() }()

	group, err := unix.IoctlGetInt(int(tty.Fd()), unix.TIOCGPGRP)

	return err == nil && group == unix.Getpgrp()
}
