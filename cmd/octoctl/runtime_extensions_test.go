package main

import (
	"regexp"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// runtimeExtensionName is the shape a runtime extension name has to keep: a
// chart builds CUE paths, file names and tags from it, so it stays lowercase
// and dash-separated.
var runtimeExtensionName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func TestRuntimeExtensionNames(t *testing.T) {
	require.True(t, slices.IsSorted(extensions), "extensions must stay sorted: %v", extensions)
	for _, name := range extensions {
		require.Regexp(t, runtimeExtensionName, name)
	}

	tests := []struct {
		name string
		want bool
	}{
		{"forge", true},
		{"forge-2", true},
		{"Forge", false},
		{"for_ge", false},
		{"-forge", false},
		{"forge/x", false},
	}
	for _, tc := range tests {
		require.Equal(t, tc.want, runtimeExtensionName.MatchString(tc.name), tc.name)
	}
}
