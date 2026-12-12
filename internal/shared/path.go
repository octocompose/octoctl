// Package shared holds chart-repo layout constants, path helpers, and small
// self-contained utilities shared across packages without import cycles.
package shared

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/mod/semver"
)

// Chart-repo layout directory names.
const (
	AppsDir     = "apps"
	FeaturesDir = "features"

	// PackagesDir holds the chart kinds that are not apps, so the tree mirrors
	// the module paths charts import (github.com/<owner>/<repo>/packages/...).
	PackagesDir = "packages"

	// LibraryDir is the library kind's repo-relative directory: reusable
	// service packages live at packages/library/<name>/<semver>/r<N>/version.cue
	// with a mutable package.cue binding tags to versions and variants next to
	// them.
	LibraryDir = PackagesDir + "/library"

	SignersDir          = "signers"
	CueModDir           = "cue.mod"
	PublishBranchPrefix = "octo/"
	ModuleRootPrefix    = "octo"
	ModuleRootPrefixAlt = ".octo"
)

// Deployment-local layout under the working directory.
const (
	DeploymentDir = "octocompose"
	SourcesDir    = "sources"
	TargetsDir    = "targets"
)

// Version identifies an immutable <semver>/r<N> chart directory (Revision 0 means latest r<N>).
type Version struct {
	Semver   string
	Revision int
}

// String formats v as "<semver>/r<N>" (or "<semver>" when Revision is 0).
func (v Version) String() string {
	if v.Semver == "" {
		return ""
	}
	if v.Revision <= 0 {
		return v.Semver
	}

	return fmt.Sprintf("%s/r%d", v.Semver, v.Revision)
}

// Major returns the major version prefix (e.g. "v2" for "v2.5.4").
func (v Version) Major() string {
	return semver.Major(v.Semver)
}

// ChartVersionPath returns the repo-relative path of a chart version, where
// kindDir is the kind's directory (shared.AppsDir for apps, shared.LibraryDir
// for library tracks) and chartDir is the chart directory relative to it.
func ChartVersionPath(kindDir string, chartDir string, ver Version) string {
	return path.Join(kindDir, chartDir, ver.String())
}

// PublishBranch returns the publish branch name octo/<gitPath>.
func PublishBranch(gitPath string) string {
	return PublishBranchPrefix + gitPath
}

// PrefixPath joins a module-root prefix onto a module-relative git path (prefix "" is the identity).
func PrefixPath(prefix string, p string) string {
	cleaned := strings.Trim(p, "/")
	trimmed := strings.Trim(prefix, "/")
	if trimmed == "" {
		return cleaned
	}
	return trimmed + "/" + cleaned
}

// ResolvePath resolves p against cwd (absolute paths stay cleaned).
func ResolvePath(cwd string, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}

	return filepath.Clean(filepath.Join(cwd, p))
}
