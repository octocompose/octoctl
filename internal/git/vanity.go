package git

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v6/plumbing"

	"github.com/octocompose/octoctl/internal/config"
)

// knownForges are hosts whose refs resolve without any vanity lookup.
var knownForges = map[string]bool{
	"github.com":    true,
	"gitlab.com":    true,
	"codeberg.org":  true,
	"bitbucket.org": true,
	"sourcehut.org": true,
}

// vanityMemo caches successful vanity resolutions in-process for the lifetime
// of one command. There is deliberately no on-disk cache.
var vanityMemo sync.Map

var vanityHTTPClient = &http.Client{Timeout: 10 * time.Second}

// ResolveRef parses raw like ParseRef but resolves vanity hosts via ?octo-get=1 meta discovery, recording the vanity prefix in Ref.Alias; plain HTTP is allowed for loopback hosts only.
func ResolveRef(ctx context.Context, raw string, repoRewrites map[string]string) (Ref, error) {
	trimmed := strings.TrimSpace(raw)

	scheme := "https"
	pathPart := trimmed
	rest, ok := strings.CutPrefix(trimmed, "http://")
	if ok {
		host := firstSegment(rest)
		bare := host
		h, _, splitErr := net.SplitHostPort(host)
		if splitErr == nil {
			bare = h
		}
		bare = strings.TrimSuffix(strings.TrimPrefix(bare, "["), "]")
		if bare != "localhost" && bare != "127.0.0.1" && bare != "::1" {
			return Ref{}, fmt.Errorf("%w %s (HTTPS or loopback only)", ErrPlainHTTP, host)
		}
		scheme = "http"
		pathPart = rest
	}

	ref, err := ParseRef(pathPart)
	if err != nil {
		return Ref{}, err
	}

	// A rewrite rule for the ref's own repo takes precedence over discovery.
	rewritten := config.RewriteRepo(ref.Repo, repoRewrites)
	if rewritten != ref.Repo {
		return ref, nil
	}

	noVersion := pathPart
	verPart := ""
	idx := strings.LastIndexByte(pathPart, '@')
	if idx != -1 {
		noVersion = pathPart[:idx]
		verPart = pathPart[idx:]
	}

	host := firstSegment(noVersion)
	if knownForges[host] || !strings.Contains(host, ".") {
		return ref, nil
	}

	meta, err := lookupVanity(ctx, scheme, noVersion)
	if err != nil {
		return Ref{}, fmt.Errorf("%w (if the chart lives at a canonical host, use that full ref instead, e.g. github.com/<owner>/<repo>)", err)
	}

	canonicalRepo, err := repoRootHostPath(meta.repoRoot)
	if err != nil {
		return Ref{}, err
	}
	remainder := strings.Trim(strings.TrimPrefix(noVersion, meta.prefix), "/")
	canonicalPath := canonicalRepo
	if remainder != "" {
		canonicalPath += "/" + remainder
	}

	resolved, err := ParseRef(canonicalPath + verPart)
	if err != nil {
		return Ref{}, err
	}
	resolved.Alias = meta.prefix
	resolved.Branch = meta.branch
	return resolved, nil
}

// lookupVanity walks the requested path from longest to host root, fetching
// `<scheme>://<candidate>?octo-get=1`, and returns the first octo-import meta
// whose prefix equals the requested candidate path.
func lookupVanity(ctx context.Context, scheme string, path string) (octoImportMeta, error) {
	parts := strings.Split(path, "/")
	var candidates []string
	for i := len(parts); i >= 1; i-- {
		candidates = append(candidates, strings.Join(parts[:i], "/"))
	}
	for _, candidate := range candidates {
		cached, ok := vanityMemo.Load(scheme + "://" + candidate)
		if ok {
			entry, ok := cached.(vanityMemoEntry)
			if !ok {
				continue
			}
			if entry.err != nil {
				return octoImportMeta{}, entry.err
			}
			return entry.meta, nil
		}

		meta, found, err := fetchOctoImportMeta(ctx, scheme, candidate)
		if err != nil {
			return octoImportMeta{}, err
		}
		if !found || meta.prefix != candidate {
			continue
		}
		if meta.vcs != "git" {
			err := fmt.Errorf("%w: %s advertises vcs %q", ErrNonGitVCS, candidate, meta.vcs)
			vanityMemo.Store(scheme+"://"+candidate, vanityMemoEntry{err: err})
			return octoImportMeta{}, err
		}
		vanityMemo.Store(scheme+"://"+candidate, vanityMemoEntry{meta: meta})
		return meta, nil
	}

	return octoImportMeta{}, fmt.Errorf("%w for %s (tried %s)", ErrNoOctoImport, path, strings.Join(candidates, ", "))
}

// octoImportMeta is the content of one `<prefix> git <repoRoot> [<branch>]` octo-import meta tag.
type octoImportMeta struct {
	prefix   string
	vcs      string
	repoRoot string
	branch   string
}

type vanityMemoEntry struct {
	meta octoImportMeta
	err  error
}

// fetchOctoImportMeta GETs the ?octo-get=1 page and extracts the first
// <meta name="octo-import" content="<prefix> <vcs> <repoRoot> [<branch>]"> tag.
func fetchOctoImportMeta(ctx context.Context, scheme string, candidate string) (octoImportMeta, bool, error) {
	reqURL := scheme + "://" + candidate + "?octo-get=1"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return octoImportMeta{}, false, fmt.Errorf("building vanity lookup for %s: %w", candidate, err)
	}
	resp, err := vanityHTTPClient.Do(req)
	if err != nil {
		return octoImportMeta{}, false, fmt.Errorf("fetching %s: %w", reqURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return octoImportMeta{}, false, fmt.Errorf("reading %s: %w", reqURL, err)
	}
	if resp.StatusCode != http.StatusOK {
		return octoImportMeta{}, false, nil
	}

	return parseOctoImportMeta(body)
}

// parseOctoImportMeta scans HTML for the octo-import meta tag (stdlib only).
func parseOctoImportMeta(body []byte) (octoImportMeta, bool, error) {
	s := string(body)
	for {
		idx := strings.Index(s, "<meta")
		if idx == -1 {
			return octoImportMeta{}, false, nil
		}
		rest := s[idx+len("<meta"):]
		end := strings.Index(rest, ">")
		if end == -1 {
			return octoImportMeta{}, false, nil
		}
		tag := rest[:end]
		s = rest[end+1:]

		name := metaAttr(tag, "name")
		if name != "octo-import" {
			continue
		}
		content := metaAttr(tag, "content")
		fields := strings.Fields(content)
		if len(fields) != 3 && len(fields) != 4 {
			continue
		}
		meta := octoImportMeta{prefix: fields[0], vcs: fields[1], repoRoot: fields[2]}
		if len(fields) == 4 {
			err := plumbing.ValidateBranchName(fields[3])
			if err != nil {
				return octoImportMeta{}, false, fmt.Errorf("%w %q: %w", ErrInvalidBranch, fields[3], err)
			}
			meta.branch = fields[3]
		}
		return meta, true, nil
	}
}

// metaAttr extracts an HTML attribute value from a tag body (quote styles ' or ").
func metaAttr(tag string, name string) string {
	for _, q := range []string{`"`, `'`} {
		key := name + "=" + q
		idx := strings.Index(tag, key)
		if idx == -1 {
			continue
		}
		rest := tag[idx+len(key):]
		end := strings.Index(rest, q)
		if end == -1 {
			return ""
		}
		return rest[:end]
	}
	return ""
}

// repoRootHostPath converts an advertised repoRoot URL (https://host/path.git
// or git@host:path.git) into the canonical host path (host/path).
func repoRootHostPath(repoRoot string) (string, error) {
	after, ok := strings.CutPrefix(repoRoot, "git@")
	if ok {
		host, p, hasColon := strings.Cut(after, ":")
		if hasColon && host != "" {
			return host + "/" + strings.TrimSuffix(strings.Trim(p, "/"), ".git"), nil
		}
	}
	if strings.Contains(repoRoot, "://") {
		u, err := url.Parse(repoRoot)
		if err != nil || u.Host == "" {
			return "", fmt.Errorf("%w %q", ErrInvalidRepoRoot, repoRoot)
		}
		return u.Hostname() + "/" + strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"), nil
	}
	return "", fmt.Errorf("%w %q (expected https:// or git@ URL)", ErrInvalidRepoRoot, repoRoot)
}

func firstSegment(path string) string {
	seg, _, _ := strings.Cut(path, "/")
	return seg
}
