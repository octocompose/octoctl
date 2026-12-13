package git

import (
	"path"
	"strings"

	"github.com/octocompose/octoctl/internal/shared"
)

// ParseChartPath splits a repo-relative path into its chart kind ("apps" for an
// app chart, the kind directory's own name for packages/<kind>/...), the chart
// directory (everything before the trailing <semver>/r<N>), and the version. ok
// is false when no <semver>/r<N> pair is found after the kind segment.
func ParseChartPath(rel string) (kind, chartDir string, ver Version, ok bool) {
	parts := strings.Split(path.Clean(rel), "/")
	kindDir, segments := chartKindDir(parts)
	if segments == 0 || len(parts) < segments+2 {
		return "", "", Version{}, false
	}

	for i := segments; i+1 < len(parts); i++ {
		if ValidateVersionSegment(parts[i]) != nil {
			continue
		}
		rev, err := parseRevision(parts[i+1])
		if err != nil {
			continue
		}
		return path.Base(kindDir), path.Join(parts[:i]...), Version{Semver: parts[i], Revision: rev}, true
	}

	return "", "", Version{}, false
}

// chartKindDir reports the chart kind owning a repo-relative path and how many
// leading segments spell its directory: apps/, or packages/<kind>/, so any
// directory under packages/ is a kind.
func chartKindDir(parts []string) (kindDir string, segments int) {
	switch {
	case len(parts) > 0 && parts[0] == shared.AppsDir:
		return shared.AppsDir, 1
	case len(parts) > 1 && parts[0] == shared.PackagesDir:
		return path.Join(shared.PackagesDir, parts[1]), 2
	}

	return "", 0
}
