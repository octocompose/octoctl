package git

import (
	"path"
	"strings"

	"github.com/octocompose/octoctl/internal/shared"
)

// ParseChartPath splits a repo-relative path into kind ("apps"|"library"), the chart directory (everything before the trailing <semver>/r<N>), and the version. ok is false when no <semver>/r<N> pair is found after the kind segment.
func ParseChartPath(rel string) (kind, chartDir string, ver Version, ok bool) {
	parts := strings.Split(path.Clean(rel), "/")
	if len(parts) < 3 || (parts[0] != shared.AppsDir && parts[0] != shared.LibraryDir) {
		return "", "", Version{}, false
	}

	for i := 1; i+1 < len(parts); i++ {
		if ValidateVersionSegment(parts[i]) != nil {
			continue
		}
		rev, err := parseRevision(parts[i+1])
		if err != nil {
			continue
		}
		return parts[0], path.Join(parts[:i]...), Version{Semver: parts[i], Revision: rev}, true
	}

	return "", "", Version{}, false
}
