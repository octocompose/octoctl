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

	// PackagesDir holds the chart kinds that are not apps, one directory per
	// kind: packages/<kind>/<name>/<semver>/r<N>/ holds a version, with a
	// mutable package.cue binding tags to versions and variants beside it.
	PackagesDir = "packages"

	SigningDir          = "signing"
	ACLFile             = "_acl"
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

// DefaultGitignore is the .gitignore written at deployment init: rendered
// builds and plaintext secrets stay out of git, pins, targets, recipients,
// and .age secrets are committed.
const DefaultGitignore = `# Generated runtime compose files and decrypted secrets (always gitignored)
builds/

# Local environment files often hold credentials.
.env

# Plaintext secrets never enter git; .age files are encrypted and committed.
octocompose/secrets/*
!octocompose/secrets/*.age
octocompose/targets/*/secrets/*
!octocompose/targets/*/secrets/*.age
`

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
// kindDir is the kind's directory (shared.AppsDir for apps, packages/<kind>
// for packages) and chartDir is the chart directory relative to it.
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
	case len(parts) > 0 && parts[0] == AppsDir:
		return AppsDir, 1
	case len(parts) > 1 && parts[0] == PackagesDir:
		return path.Join(PackagesDir, parts[1]), 2
	}

	return "", 0
}
