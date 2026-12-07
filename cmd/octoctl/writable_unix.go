//go:build !windows

package main

import "golang.org/x/sys/unix"

// dirWritable reports whether the current user can create and rename files in dir.
// Uses access(2) so there are no filesystem side effects on read-only mounts or /nix/store.
func dirWritable(dir string) bool {
	return unix.Access(dir, unix.W_OK|unix.X_OK) == nil
}
