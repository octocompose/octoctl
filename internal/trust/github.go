package trust

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// DefaultGitHubAPI is the default GitHub REST API base URL.
const DefaultGitHubAPI = "https://api.github.com"

// GitHubKey represents one SSH signing key returned by GitHub's API.
type GitHubKey struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
	Key   string `json:"key"`
}

// GitHubPR represents pull request metadata returned by GitHub's REST API.
type GitHubPR struct {
	Title       string
	State       string
	Draft       bool
	Merged      bool
	BaseRef     string
	HeadSHA     string
	AuthorLogin string
	AuthorID    int64
}

// FetchGitHubPullRequest fetches pull request metadata from /repos/{owner}/{repo}/pulls/{id}.
func FetchGitHubPullRequest(ctx context.Context, apiBase string, ownerRepo string, prID int, token string) (GitHubPR, error) {
	if apiBase == "" {
		apiBase = DefaultGitHubAPI
	}
	if prID <= 0 {
		return GitHubPR{}, fmt.Errorf("invalid pull request number %d", prID)
	}
	owner, repo, ok := strings.Cut(strings.Trim(ownerRepo, "/"), "/")
	if !ok || owner == "" || repo == "" {
		return GitHubPR{}, fmt.Errorf("invalid GitHub repository %q (expected owner/repo)", ownerRepo)
	}

	endpoint := fmt.Sprintf("%s/repos/%s/%s/pulls/%d",
		strings.TrimRight(apiBase, "/"), url.PathEscape(owner), url.PathEscape(repo), prID)

	var raw struct {
		Title  string `json:"title"`
		State  string `json:"state"`
		Draft  bool   `json:"draft"`
		Merged bool   `json:"merged"`
		Base   struct {
			Ref string `json:"ref"`
		} `json:"base"`
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
		User struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		} `json:"user"`
	}

	err := fetchGitHubJSON(ctx, endpoint, token, &raw)
	if err != nil {
		return GitHubPR{}, fmt.Errorf("fetching PR #%d for %s: %w", prID, ownerRepo, err)
	}

	return GitHubPR{
		Title:       strings.TrimSpace(raw.Title),
		State:       strings.TrimSpace(raw.State),
		Draft:       raw.Draft,
		Merged:      raw.Merged,
		BaseRef:     strings.TrimSpace(raw.Base.Ref),
		HeadSHA:     strings.TrimSpace(raw.Head.SHA),
		AuthorLogin: strings.TrimSpace(raw.User.Login),
		AuthorID:    raw.User.ID,
	}, nil
}

// FetchGitHubSigningKeys fetches a user's public SSH signing keys from /users/{u}/ssh_signing_keys.
func FetchGitHubSigningKeys(ctx context.Context, apiBase string, username string, token string) ([]GitHubKey, error) {
	if apiBase == "" {
		apiBase = DefaultGitHubAPI
	}
	if strings.TrimSpace(username) == "" {
		return nil, fmt.Errorf("GitHub username is required")
	}

	endpoint := strings.TrimRight(apiBase, "/") + "/users/" + url.PathEscape(username) + "/ssh_signing_keys"
	var keys []GitHubKey
	err := fetchGitHubJSON(ctx, endpoint, token, &keys)
	if err != nil {
		return nil, fmt.Errorf("fetching SSH signing keys for github:%s: %w", username, err)
	}

	for _, k := range keys {
		_, err = ParseSigner(fmt.Sprintf("%s/key-%d.pub", username, k.ID), []byte(k.Key))
		if err != nil {
			return nil, fmt.Errorf("validating GitHub key %d for %s: %w", k.ID, username, err)
		}
	}

	return keys, nil
}

// FetchGitHubPushCollaborators fetches collaborators with push access to ownerRepo ("owner/repo").
func FetchGitHubPushCollaborators(ctx context.Context, apiBase string, ownerRepo string, token string) ([]string, error) {
	if apiBase == "" {
		apiBase = DefaultGitHubAPI
	}
	owner, repo, ok := strings.Cut(strings.Trim(ownerRepo, "/"), "/")
	if !ok || owner == "" || repo == "" {
		return nil, fmt.Errorf("invalid GitHub repository %q (expected owner/repo)", ownerRepo)
	}

	endpoint := fmt.Sprintf("%s/repos/%s/%s/collaborators?permission=push&per_page=100",
		strings.TrimRight(apiBase, "/"), url.PathEscape(owner), url.PathEscape(repo))

	var collabs []struct {
		Login string `json:"login"`
	}
	err := fetchGitHubJSON(ctx, endpoint, token, &collabs)
	if err != nil {
		return nil, fmt.Errorf("fetching collaborators for %s: %w", ownerRepo, err)
	}

	users := make([]string, 0, len(collabs))
	for _, c := range collabs {
		if c.Login != "" {
			users = append(users, c.Login)
		}
	}
	sort.Strings(users)

	return users, nil
}

func fetchGitHubJSON(ctx context.Context, endpoint string, token string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "octoctl")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub API returned HTTP %d for %s", resp.StatusCode, endpoint)
	}

	return json.NewDecoder(resp.Body).Decode(dst)
}
