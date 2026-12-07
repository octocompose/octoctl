//go:build windows

package main

import "os"

// dirWritable reports whether the current user can create files in dir.
func dirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".octoctl-selfupdate-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name) == nil
}
