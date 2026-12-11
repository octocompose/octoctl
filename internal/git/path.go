package git

import (
	"path"
	"strings"

	"github.com/octocompose/octoctl/internal/shared"
)

// ParseChartPath splits a repo-relative path into kind ("apps"|"library"), the chart directory (everything before the trailing <semver>/r<N>), and the version. ok is false when no <semver>/r<N> pair is found after the kind segment.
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
		return chartKindName(kindDir), path.Join(parts[:i]...), Version{Semver: parts[i], Revision: rev}, true
	}

	return "", "", Version{}, false
}

// chartKindName maps a kind directory back to its kind name.
func chartKindName(kindDir string) string {
	if kindDir == shared.LibraryDir {
		return "library"
	}

	return kindDir
}

// chartKindDir reports the chart kind owning a repo-relative path and how many
// leading segments spell its directory. Library tracks live under packages/.
func chartKindDir(parts []string) (kindDir string, segments int) {
	switch {
	case len(parts) > 0 && parts[0] == shared.AppsDir:
		return shared.AppsDir, 1
	case len(parts) > 1 && parts[0] == shared.PackagesDir && parts[1] == "library":
		return shared.LibraryDir, 2
	}

	return "", 0
}
