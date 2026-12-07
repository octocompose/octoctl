package git

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/octocompose/octoctl/internal/config"
)

var (
	// ErrInvalidRef reports a malformed Go-style chart repository reference.
	ErrInvalidRef = errors.New("invalid chart reference")
	// ErrInvalidVersion reports a non-conformant or malformed <semver>/r<N> version.
	ErrInvalidVersion = errors.New("invalid chart version")
	// ErrNotFound reports a missing source pin, version pin, or chart version.
	ErrNotFound = errors.New("not found")
)

var knownForges = map[string]bool{
	"github.com":    true,
	"gitlab.com":    true,
	"codeberg.org":  true,
	"bitbucket.org": true,
	"git.sr.ht":     true,
}

// Ref represents a parsed Go-style chart reference (e.g. github.com/octocompose/charts/apps/penpot@v2.5.4/r1).
type Ref struct {
	Repo     string
	CloneURL string
	Subpath  string
	Version  Version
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
	if idx := strings.LastIndexByte(trimmed, '@'); idx != -1 {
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
	rewritten := config.RewriteRepo(repo, repoRewrites)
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

	// Well-known forges and standard 3-segment hosts resolve <host>/<owner>/<repo> + subpath.
	if knownForges[strings.ToLower(parts[0])] || len(parts) >= 3 {
		repo := path.Join(parts[:3]...)
		subpath := ""
		if len(parts) > 3 {
			subpath = path.Join(parts[3:]...)
		}
		return repo, "https://" + repo + ".git", subpath, nil
	}

	return "", "", "", fmt.Errorf("cannot split repository path %q", strings.Join(parts, "/"))
}
