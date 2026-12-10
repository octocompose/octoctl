package registry_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/registry"
)

func TestParseImageRef(t *testing.T) {
	tests := []struct {
		image string
		host  string
		repo  string
	}{
		{image: "nginx", host: "registry-1.docker.io", repo: "library/nginx"},
		{image: "nginx:1.27", host: "registry-1.docker.io", repo: "library/nginx"},
		{image: "library/nginx:1.27", host: "registry-1.docker.io", repo: "library/nginx"},
		{image: "docker.io/library/nginx:1.27", host: "registry-1.docker.io", repo: "library/nginx"},
		{image: "ghcr.io/acme/app:v2", host: "ghcr.io", repo: "acme/app"},
		{image: "ghcr.io/acme/app@sha256:abc", host: "ghcr.io", repo: "acme/app"},
		{image: "localhost:5000/myapp:dev", host: "localhost:5000", repo: "myapp"},
	}

	for _, tc := range tests {
		t.Run(tc.image, func(t *testing.T) {
			ref, err := registry.ParseImageRef(tc.image)
			require.NoError(t, err)
			require.Equal(t, tc.host, ref.Host())
			require.Equal(t, tc.repo, ref.Repository)
		})
	}

	_, err := registry.ParseImageRef("")
	require.Error(t, err)
}

// fakeRegistry serves a minimal OCI /v2/ tags list for one repository.
func fakeRegistry(t *testing.T, repo string, tags []string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v2/"+repo+"/tags/list", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"name": repo, "tags": tags})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLatestTagPicksHighestSemver(t *testing.T) {
	srv := fakeRegistry(t, "library/nginx", []string{"latest", "1.27", "v1.28.0", "v1.27.4", "nightly"})
	host := srv.Listener.Addr().String()

	tag, err := registry.LatestTag(context.Background(), host+"/library/nginx:latest")
	require.NoError(t, err)
	require.Equal(t, "v1.28.0", tag)
}

func TestLatestTagNoSemverTags(t *testing.T) {
	srv := fakeRegistry(t, "acme/app", []string{"latest", "nightly"})
	host := srv.Listener.Addr().String()

	_, err := registry.LatestTag(context.Background(), host+"/acme/app:latest")
	require.Error(t, err)
	require.Contains(t, err.Error(), "no semver tags")
}

func TestLatestTagUnreachable(t *testing.T) {
	_, err := registry.LatestTag(context.Background(), "127.0.0.1:1/library/nginx:latest")
	require.Error(t, err)
}
