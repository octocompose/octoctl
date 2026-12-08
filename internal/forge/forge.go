// Package forge wraps github.com/git-pkgs/forge with octoctl's remote-URL
// resolution and auth precedence: gh first, GITHUB_TOKEN second.
package forge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	forges "github.com/git-pkgs/forge"
	forgebitbucket "github.com/git-pkgs/forge/bitbucket"
	forgegitea "github.com/git-pkgs/forge/gitea"
	forgegithub "github.com/git-pkgs/forge/github"
	forgegitlab "github.com/git-pkgs/forge/gitlab"
)

var (
	// ErrNoForge reports a remote URL that does not map to a detectable forge.
	ErrNoForge = errors.New("no forge detected for remote")
	// ErrNoAuth reports a detectable forge with no token resolved.
	ErrNoAuth = errors.New("no forge token available (tried gh auth token, GITHUB_TOKEN, FORGE_TOKEN, provider tokens)")
)

// PRInfo is the normalized pull request metadata octoctl needs.
type PRInfo struct {
	Number      int
	Title       string
	State       string
	Draft       bool
	Merged      bool
	BaseRef     string
	HeadSHA     string
	HTMLURL     string
	AuthorLogin string
}

// Target is a forge repository resolved from a git remote URL.
type Target struct {
	Host  string
	Owner string
	Repo  string
	Forge forges.Forge
	// TokenSource names where the auth token came from (gh, GITHUB_TOKEN, ...).
	TokenSource string
}

// ResolveOpts configures Resolve.
type ResolveOpts struct {
	// RequireAuth fails with ErrNoAuth when no token resolves; otherwise an
	// unauthenticated backend is built for public reads.
	RequireAuth bool
}

// Resolve maps a git remote URL to a forge Target. Known hosts get their
// default backend; unknown hosts use OCTOCOMPOSE_FORGE_TYPE +
// OCTOCOMPOSE_FORGE_API, falling back to forge auto-detection.
func Resolve(ctx context.Context, remoteURL string, opts ResolveOpts) (*Target, error) {
	host, owner, repo, err := forges.ParseRepoURL(remoteURL)
	if err != nil || host == "" || owner == "" || repo == "" {
		return nil, fmt.Errorf("%w: %s", ErrNoForge, remoteURL)
	}

	forgeType, base := knownForge(host)
	if forgeType == "" {
		forgeType = strings.ToLower(strings.TrimSpace(os.Getenv("OCTOCOMPOSE_FORGE_TYPE")))
		base = strings.TrimSpace(os.Getenv("OCTOCOMPOSE_FORGE_API"))
		if base == "" {
			base = "https://" + host
		}
		if forgeType == "" {
			detected, detectErr := forges.DetectForgeType(ctx, base)
			if detectErr != nil {
				return nil, fmt.Errorf("%w: %s (%w)", ErrNoForge, host, detectErr)
			}
			forgeType = string(detected)
		}
	}

	token, source := ResolveToken(ctx, host, forgeType)
	if token == "" && opts.RequireAuth {
		return nil, fmt.Errorf("%w (host %s)", ErrNoAuth, host)
	}

	return &Target{Host: host, Owner: owner, Repo: repo, Forge: newBackend(forgeType, base, token), TokenSource: source}, nil
}

// NewTarget builds a Target directly around an existing forge backend (tests).
func NewTarget(host, owner, repo string, f forges.Forge) *Target {
	return &Target{Host: host, Owner: owner, Repo: repo, Forge: f}
}

// knownForge returns the forge type and API base for well-known hosts.
func knownForge(host string) (forgeType string, base string) {
	switch host {
	case "github.com":
		if api := strings.TrimSpace(os.Getenv("OCTOCOMPOSE_GITHUB_API")); api != "" {
			return "github", api
		}
		return "github", ""
	case "gitlab.com":
		return "gitlab", "https://gitlab.com"
	case "codeberg.org":
		return "gitea", "https://codeberg.org"
	case "bitbucket.org":
		return "bitbucket", ""
	}
	return "", ""
}

func newBackend(forgeType string, base string, token string) forges.Forge {
	switch forgeType {
	case "github":
		if base == "" {
			return forgegithub.New(token, nil)
		}
		return forgegithub.NewWithBase(base, token, nil)
	case "gitlab":
		return forgegitlab.New(base, token, nil)
	case "gitea", "forgejo":
		return forgegitea.New(base, token, nil)
	case "bitbucket":
		return forgebitbucket.New(token, nil)
	}
	return nil
}

// ResolveToken resolves the API token for a host and reports its source:
// gh CLI first, GITHUB_TOKEN second (GitHub hosts), then FORGE_TOKEN, then
// provider-specific env tokens. Returns ("", "") when nothing resolves.
func ResolveToken(ctx context.Context, host string, forgeType string) (string, string) {
	if tok := ghAuthToken(ctx, host); tok != "" {
		return tok, "gh auth token"
	}
	if forgeType == "github" {
		if tok := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); tok != "" {
			return tok, "GITHUB_TOKEN"
		}
		if tok := strings.TrimSpace(os.Getenv("GH_TOKEN")); tok != "" {
			return tok, "GH_TOKEN"
		}
	}
	if tok := strings.TrimSpace(os.Getenv("FORGE_TOKEN")); tok != "" {
		return tok, "FORGE_TOKEN"
	}
	switch forgeType {
	case "gitlab":
		if tok := strings.TrimSpace(os.Getenv("GITLAB_TOKEN")); tok != "" {
			return tok, "GITLAB_TOKEN"
		}
	case "gitea", "forgejo":
		if tok := strings.TrimSpace(os.Getenv("GITEA_TOKEN")); tok != "" {
			return tok, "GITEA_TOKEN"
		}
		if tok := strings.TrimSpace(os.Getenv("FORGEJO_TOKEN")); tok != "" {
			return tok, "FORGEJO_TOKEN"
		}
	case "bitbucket":
		if tok := strings.TrimSpace(os.Getenv("BITBUCKET_TOKEN")); tok != "" {
			return tok, "BITBUCKET_TOKEN"
		}
	}
	return "", ""
}

// ghAuthToken returns gh's stored token for host, or "" when gh is absent or
// not authenticated for that host.
func ghAuthToken(ctx context.Context, host string) string {
	ghPath, err := exec.LookPath("gh")
	if err != nil {
		return ""
	}
	out, err := exec.CommandContext(ctx, ghPath, "auth", "token", "--hostname", host).Output() //nolint:gosec // queries gh's local auth store
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// OpenPR creates a pull request, or returns the existing open one for the same
// head branch so re-pushing a publish branch is idempotent.
func (t *Target) OpenPR(ctx context.Context, head string, base string, title string, body string, draft bool) (*PRInfo, error) {
	pr, err := t.Forge.PullRequests().Create(ctx, t.Owner, t.Repo, forges.CreatePROpts{
		Title: title,
		Body:  body,
		Head:  head,
		Base:  base,
		Draft: draft,
	})
	if err == nil {
		return toPRInfo(pr), nil
	}

	existing, listErr := t.FindOpenPR(ctx, head)
	if listErr == nil && existing != nil {
		return existing, nil
	}

	// GitHub answers 404 both for missing resources and for tokens without
	// write access to the repo; say so instead of surfacing a bare "not found".
	if errors.Is(err, forges.ErrNotFound) {
		return nil, fmt.Errorf("creating PR %s -> %s on %s/%s: not found - the token needs write access to %s/%s and the base branch %q must exist (underlying error: %w)",
			head, base, t.Owner, t.Repo, t.Owner, t.Repo, base, err)
	}

	// 401 means the token itself was rejected (revoked/expired/wrong value).
	if strings.Contains(err.Error(), "401") {
		return nil, fmt.Errorf("creating PR %s -> %s on %s/%s: 401 Bad credentials - the token from %s was rejected (check `gh auth status` / the workflow's token secret; underlying error: %w)",
			head, base, t.Owner, t.Repo, t.TokenSource, err)
	}

	return nil, fmt.Errorf("creating PR %s -> %s on %s/%s: %w", head, base, t.Owner, t.Repo, err)
}

// FindOpenPR returns the open pull request for head, or nil when none exists.
func (t *Target) FindOpenPR(ctx context.Context, head string) (*PRInfo, error) {
	prs, err := t.Forge.PullRequests().List(ctx, t.Owner, t.Repo, forges.ListPROpts{State: "open", Head: head})
	if err != nil {
		return nil, err
	}
	for i := range prs {
		ref := prs[i].Head.Ref
		if ref == head || strings.TrimPrefix(ref, t.Owner+":") == head {
			return toPRInfo(&prs[i]), nil
		}
	}
	return nil, nil
}

// GetPR fetches pull request metadata by number.
func (t *Target) GetPR(ctx context.Context, number int) (*PRInfo, error) {
	pr, err := t.Forge.PullRequests().Get(ctx, t.Owner, t.Repo, number)
	if err != nil {
		return nil, err
	}
	return toPRInfo(pr), nil
}

// PathExistsOnBranch reports whether path exists at the given branch ref.
func (t *Target) PathExistsOnBranch(ctx context.Context, branch string, path string) (bool, error) {
	_, err := t.Forge.Files().Get(ctx, t.Owner, t.Repo, path, branch)
	if errors.Is(err, forges.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func toPRInfo(pr *forges.PullRequest) *PRInfo {
	if pr == nil {
		return nil
	}
	return &PRInfo{
		Number:      pr.Number,
		Title:       pr.Title,
		State:       string(pr.State),
		Draft:       pr.Draft,
		Merged:      pr.Merged,
		BaseRef:     pr.Base.Ref,
		HeadSHA:     pr.Head.SHA,
		HTMLURL:     pr.HTMLURL,
		AuthorLogin: pr.Author.Login,
	}
}
