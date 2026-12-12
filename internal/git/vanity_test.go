package git_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/git"
)

// vanityServer serves only ?octo-get=1 meta responses on loopback HTTP.
// metaFn maps the server host to a path -> meta content map (missing = 404).
func vanityServer(t *testing.T, metaFn func(host string) map[string]string) string {
	t.Helper()
	var host string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("octo-get") != "1" {
			http.NotFound(w, r)
			return
		}
		content, ok := metaFn(host)[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<html><head><meta name=\"octo-import\" content=%q></head></html>", content)
	}))
	t.Cleanup(srv.Close)
	host = srv.Listener.Addr().String() // 127.0.0.1:<port>
	return host
}

func TestResolveRefVanityHostRoot(t *testing.T) {
	host := vanityServer(t, func(h string) map[string]string {
		return map[string]string{
			"/": h + " git https://github.com/octocompose/charts.git",
		}
	})

	ref, err := git.ResolveRef(context.Background(), "http://"+host+"/apps/immich@v3.4.2/r1", nil)
	require.NoError(t, err)
	require.Equal(t, "github.com/octocompose/charts", ref.Repo)
	require.Equal(t, "apps/immich", ref.Subpath)
	require.Equal(t, "https://github.com/octocompose/charts.git", ref.CloneURL)
	require.Equal(t, host, ref.Alias)
	require.Empty(t, ref.Branch)
	require.Equal(t, "v3.4.2/r1", ref.Version.String())

	// Canonical identity matches the canonical spelling (same pins/signers/cache).
	canonical, err := git.ParseRef("github.com/octocompose/charts/apps/immich@v3.4.2/r1")
	require.NoError(t, err)
	require.Equal(t, canonical.Repo, ref.Repo)
	require.Equal(t, canonical.Subpath, ref.Subpath)
	require.Empty(t, canonical.Alias)
}

func TestResolveRefVanityPerPathPrefix(t *testing.T) {
	host := vanityServer(t, func(h string) map[string]string {
		return map[string]string{
			"/apps": h + "/apps git git@github.com:octocompose/charts.git",
		}
	})

	ref, err := git.ResolveRef(context.Background(), "http://"+host+"/apps/immich@v1.0.0", nil)
	require.NoError(t, err)
	require.Equal(t, "github.com/octocompose/charts", ref.Repo)
	require.Equal(t, "immich", ref.Subpath)
	require.Equal(t, host+"/apps", ref.Alias)
	require.Equal(t, "v1.0.0", ref.Version.String())
}

func TestResolveRefVanityBranchField(t *testing.T) {
	host := vanityServer(t, func(h string) map[string]string {
		return map[string]string{
			"/v1": h + "/v1 git https://github.com/octocompose/charts.git v1",
		}
	})

	ref, err := git.ResolveRef(context.Background(), "http://"+host+"/v1/apps/immich@v3.4.2/r1", nil)
	require.NoError(t, err)
	require.Equal(t, "v1", ref.Branch)
	require.Equal(t, host+"/v1", ref.Alias)
	require.Equal(t, "github.com/octocompose/charts", ref.Repo)
	require.Equal(t, "apps/immich", ref.Subpath)
	require.Equal(t, "https://github.com/octocompose/charts.git", ref.CloneURL)
	require.Equal(t, "v3.4.2/r1", ref.Version.String())
}

func TestResolveRefVanityBranchPrefixBeatsHostRoot(t *testing.T) {
	host := vanityServer(t, func(h string) map[string]string {
		return map[string]string{
			"/":   h + " git https://github.com/octocompose/charts.git",
			"/v1": h + "/v1 git https://github.com/octocompose/charts.git v1",
		}
	})

	ref, err := git.ResolveRef(context.Background(), "http://"+host+"/v1/apps/immich@v3.4.2/r1", nil)
	require.NoError(t, err)
	require.Equal(t, "v1", ref.Branch)
	require.Equal(t, "apps/immich", ref.Subpath)

	// The host root stays on the default branch for the unversioned spelling.
	plain, err := git.ResolveRef(context.Background(), "http://"+host+"/apps/immich@v3.4.2/r1", nil)
	require.NoError(t, err)
	require.Empty(t, plain.Branch)
	require.Equal(t, host, plain.Alias)
}

func TestResolveRefVanityInvalidBranch(t *testing.T) {
	host := vanityServer(t, func(h string) map[string]string {
		return map[string]string{
			"/v1": h + "/v1 git https://github.com/octocompose/charts.git bad..branch",
		}
	})

	_, err := git.ResolveRef(context.Background(), "http://"+host+"/v1/apps/immich@v3.4.2/r1", nil)
	require.Error(t, err)
	require.ErrorIs(t, err, git.ErrInvalidBranch)
}

func TestResolveRefVanityPrefixMismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "<html><head><meta name=\"octo-import\" content=%q></head></html>", "other.dev git https://example.com/x/y.git")
	}))
	t.Cleanup(srv.Close)
	host := srv.Listener.Addr().String()

	_, err := git.ResolveRef(context.Background(), "http://"+host+"/a/b@v1.0.0/r1", nil)
	require.Error(t, err)
	require.ErrorIs(t, err, git.ErrNoOctoImport)
}

func TestResolveRefVanityNonGitVCS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "<html><head><meta name=\"octo-import\" content=%q></head></html>", r.Host+" svn https://example.com/x/y")
	}))
	t.Cleanup(srv.Close)
	host := srv.Listener.Addr().String()

	_, err := git.ResolveRef(context.Background(), "http://"+host+"/a/b@v1.0.0/r1", nil)
	require.Error(t, err)
	require.ErrorIs(t, err, git.ErrNonGitVCS)
}

func TestResolveRefPlainHTTPNonLoopbackRefused(t *testing.T) {
	_, err := git.ResolveRef(context.Background(), "http://example.com/a/b@v1.0.0/r1", nil)
	require.Error(t, err)
	require.ErrorIs(t, err, git.ErrPlainHTTP)
}

func TestResolveRefKnownForgeNoLookup(t *testing.T) {
	ref, err := git.ResolveRef(context.Background(), "github.com/octocompose/charts/apps/penpot@v2.19.5/r1", nil)
	require.NoError(t, err)
	require.Equal(t, "github.com/octocompose/charts", ref.Repo)
	require.Equal(t, "apps/penpot", ref.Subpath)
	require.Empty(t, ref.Alias)
}

func TestResolveRefWritesNoCacheFiles(t *testing.T) {
	cacheDir, err := git.DefaultCacheDir()
	require.NoError(t, err)
	snapshot := func() map[string]bool {
		out := map[string]bool{}
		_ = filepath.WalkDir(cacheDir, func(p string, d os.DirEntry, err error) error {
			if err == nil {
				out[p] = d.IsDir()
			}
			return nil
		})
		return out
	}
	before := snapshot()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "<html><head><meta name=\"octo-import\" content=%q></head></html>", r.Host+" git https://github.com/octocompose/charts.git")
	}))
	t.Cleanup(srv.Close)

	_, err = git.ResolveRef(context.Background(), "http://"+srv.Listener.Addr().String()+"/apps/x@v1.0.0/r1", nil)
	require.NoError(t, err)
	require.Equal(t, before, snapshot(), "vanity resolution must not write cache files")
}

func TestSourcePinAliasesRoundTrip(t *testing.T) {
	cwd := t.TempDir()
	pin := git.SourcePin{
		URL:         "https://github.com/octocompose/charts.git",
		Branch:      "main",
		Revision:    "0123456789abcdef0123456789abcdef01234567",
		SignersHash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Aliases:     []string{"octocompose.dev", "charts.octocompose.dev"},
	}
	require.NoError(t, git.WriteSourcePin(cwd, "github.com/octocompose/charts", pin))

	got, err := git.ReadSourcePin(cwd, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Equal(t, pin, got)

	listed, err := git.ListSourcePins(cwd)
	require.NoError(t, err)
	require.Equal(t, pin, listed["github.com/octocompose/charts"])

	// Old pins without an aliases file still load (empty = unknown).
	require.NoError(t, os.Remove(filepath.Join(cwd, "octocompose", "sources", "github.com", "octocompose", "charts", "aliases")))
	got, err = git.ReadSourcePin(cwd, "github.com/octocompose/charts")
	require.NoError(t, err)
	require.Empty(t, got.Aliases)
	require.Equal(t, pin.URL, got.URL)

	// Writing without aliases removes the file.
	pin.Aliases = nil
	require.NoError(t, git.WriteSourcePin(cwd, "github.com/octocompose/charts", pin))
	_, statErr := os.Stat(filepath.Join(cwd, "octocompose", "sources", "github.com", "octocompose", "charts", "aliases"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
}
