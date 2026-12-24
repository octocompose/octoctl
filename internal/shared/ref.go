package shared

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

var (
	// ErrInvalidRef reports a malformed Go-style chart repository reference.
	ErrInvalidRef = errors.New("invalid chart reference")
	// ErrInvalidVersion reports a non-conformant or malformed <semver>/r<N> version.
	ErrInvalidVersion = errors.New("invalid chart version")
	// ErrNotFound reports a missing source pin, version pin, or chart version.
	ErrNotFound = errors.New("not found")
	// ErrNoOctoImport reports a vanity host without a matching octo-import meta tag.
	ErrNoOctoImport = errors.New("no octo-import meta tag found")
	// ErrNonGitVCS reports a vanity host advertising a non-git vcs.
	ErrNonGitVCS = errors.New("vanity host advertises non-git vcs")
	// ErrPlainHTTP reports a plain-HTTP vanity host that is not loopback.
	ErrPlainHTTP = errors.New("refusing plain-HTTP vanity host")
	// ErrInvalidRepoRoot reports an advertised vanity repoRoot that is not a git URL.
	ErrInvalidRepoRoot = errors.New("invalid vanity repoRoot")
	// ErrInvalidBranch reports an advertised vanity branch that is not a valid git branch name.
	ErrInvalidBranch = errors.New("invalid vanity branch")
)

// Ref represents a parsed Go-style chart reference (e.g. github.com/octocompose/charts/apps/penpot@v2.5.4/r1).
// Alias is the vanity prefix a ref was resolved through (e.g. octocompose.dev), empty for canonical refs.
// Branch is the branch a vanity meta pinned the ref on, empty for the remote's default branch.
type Ref struct {
	Repo     string
	CloneURL string
	Subpath  string
	Version  Version
	Alias    string
	Branch   string
}

// ParseRef parses a Go-style chart reference with optional @<semver>[/r<N>] version suffix.
func ParseRef(raw string) (Ref, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return Ref{}, fmt.Errorf("%w: empty reference", ErrInvalidRef)
	}

	if strings.HasPrefix(trimmed, ".") || strings.HasPrefix(trimmed, "/") || strings.Contains(trimmed, "://") {
		return Ref{}, fmt.Errorf("%w: %q must be a host-qualified Go-style ref", ErrInvalidRef, raw)
	}

	pathPart := trimmed
	var ver Version
	idx := strings.LastIndexByte(trimmed, '@')
	if idx != -1 {
		pathPart = trimmed[:idx]
		verPart := trimmed[idx+1:]
		if verPart == "" {
			return Ref{}, fmt.Errorf("%w: empty version after '@'", ErrInvalidRef)
		}
		var err error
		ver, err = ParseVersion(verPart)
		if err != nil {
			return Ref{}, fmt.Errorf("%w: %w", ErrInvalidRef, err)
		}
	}

	parts := strings.Split(pathPart, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return Ref{}, fmt.Errorf("%w: invalid path segment in %q", ErrInvalidRef, raw)
		}
	}

	repo, cloneURL, subpath, err := splitRepoAndSubpath(parts)
	if err != nil {
		return Ref{}, fmt.Errorf("%w: %w", ErrInvalidRef, err)
	}

	return Ref{
		Repo:     repo,
		CloneURL: cloneURL,
		Subpath:  subpath,
		Version:  ver,
	}, nil
}

// ResolveCloneURL applies octoctl.repos.rewrite rules and returns a git-cloneable URL.
func ResolveCloneURL(repo string, repoRewrites map[string]string) string {
	rewritten := RewriteRepo(repo, repoRewrites)
	if rewritten == "" {
		return ""
	}

	if strings.Contains(rewritten, "://") || strings.HasPrefix(rewritten, "git@") {
		return rewritten
	}
	if strings.HasPrefix(rewritten, "/") {
		return "file://" + rewritten
	}

	if strings.HasSuffix(rewritten, ".git") {
		return "https://" + rewritten
	}

	return "https://" + rewritten + ".git"
}

func splitRepoAndSubpath(parts []string) (string, string, string, error) {
	if len(parts) < 2 || !strings.ContainsAny(parts[0], ".:") {
		return "", "", "", fmt.Errorf("missing host/repository in %q", strings.Join(parts, "/"))
	}

	// Explicit .git delimiter works for any self-hosted or nested Git server path.
	for i := 1; i < len(parts); i++ {
		if strings.HasSuffix(parts[i], ".git") {
			repoWithGit := path.Join(parts[:i+1]...)
			repo := strings.TrimSuffix(repoWithGit, ".git")
			subpath := ""
			if i+1 < len(parts) {
				subpath = path.Join(parts[i+1:]...)
			}
			return repo, "https://" + repoWithGit, subpath, nil
		}
	}

	if len(parts) < 3 {
		return "", "", "", fmt.Errorf("expected <host>/<owner>/<repo> in %q", strings.Join(parts, "/"))
	}

	repo := path.Join(parts[:3]...)
	subpath := ""
	if len(parts) > 3 {
		subpath = path.Join(parts[3:]...)
	}
	return repo, "https://" + repo + ".git", subpath, nil
}

// RewriteRepo rewrites a Git chart repository reference using longest-prefix rules.
func RewriteRepo(repo string, rules map[string]string) string {
	if repo == "" || len(rules) == 0 {
		return repo
	}

	bestPrefix := ""
	bestTarget := ""
	for prefix, target := range rules {
		cleanPrefix := strings.TrimRight(prefix, "/")
		if cleanPrefix == "" || len(cleanPrefix) <= len(bestPrefix) {
			continue
		}
		if repo != cleanPrefix && !strings.HasPrefix(repo, cleanPrefix+"/") {
			continue
		}
		bestPrefix = cleanPrefix
		bestTarget = strings.TrimRight(target, "/")
	}

	if bestPrefix == "" {
		return repo
	}

	return bestTarget + repo[len(bestPrefix):]
}
