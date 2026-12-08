package trust

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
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
