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

// ResolveRef parses raw like ParseRef, but resolves vanity hosts Go-style via
// `?octo-get=1` meta discovery: the canonical identity (Repo, pins, signers,
// cache) comes from the advertised repoRoot, and Ref.Alias records the vanity
// prefix. Known forges and hosts without a dot never trigger a lookup.
// Plain HTTP is only allowed for loopback hosts.
func ResolveRef(ctx context.Context, raw string, repoRewrites map[string]string) (Ref, error) {
	trimmed := strings.TrimSpace(raw)

	scheme := "https"
	pathPart := trimmed
	if rest, ok := strings.CutPrefix(trimmed, "http://"); ok {
		host := firstSegment(rest)
		if !isLoopbackHost(host) {
			return Ref{}, fmt.Errorf("refusing plain-HTTP vanity host %s (HTTPS or loopback only)", host)
		}
		scheme = "http"
		pathPart = rest
	}

	ref, err := ParseRef(pathPart)
	if err != nil {
		return Ref{}, err
	}

	// A rewrite rule for the ref's own repo takes precedence over discovery.
	if rewritten := config.RewriteRepo(ref.Repo, repoRewrites); rewritten != ref.Repo {
		return ref, nil
	}

	noVersion := pathPart
	verPart := ""
	if idx := strings.LastIndexByte(pathPart, '@'); idx != -1 {
		noVersion = pathPart[:idx]
		verPart = pathPart[idx:]
	}

	host := firstSegment(noVersion)
	if knownForges[host] || !strings.Contains(host, ".") {
		return ref, nil
	}

	prefix, repoRoot, err := lookupVanity(ctx, scheme, noVersion)
	if err != nil {
		return Ref{}, fmt.Errorf("%w (if the chart lives at a canonical host, use that full ref instead, e.g. github.com/<owner>/<repo>)", err)
	}

	canonicalRepo, err := repoRootHostPath(repoRoot)
	if err != nil {
		return Ref{}, err
	}
	remainder := strings.Trim(strings.TrimPrefix(noVersion, prefix), "/")
	canonicalPath := canonicalRepo
	if remainder != "" {
		canonicalPath += "/" + remainder
	}

	resolved, err := ParseRef(canonicalPath + verPart)
	if err != nil {
		return Ref{}, err
	}
	resolved.Alias = prefix
	return resolved, nil
}

// lookupVanity walks the requested path from longest to host root, fetching
// `<scheme>://<candidate>?octo-get=1`, and returns the first octo-import meta
// whose prefix equals the requested candidate path.
func lookupVanity(ctx context.Context, scheme string, path string) (string, string, error) {
	candidates := vanityCandidates(path)
	for _, candidate := range candidates {
		if cached, ok := vanityMemo.Load(scheme + "://" + candidate); ok {
			entry, ok := cached.(vanityMemoEntry)
			if !ok {
				continue
			}
			if entry.err != nil {
				return "", "", entry.err
			}
			return entry.prefix, entry.repoRoot, nil
		}

		prefix, vcs, repoRoot, found, err := fetchOctoImportMeta(ctx, scheme, candidate)
		if err != nil {
			return "", "", err
		}
		if !found || prefix != candidate {
			continue
		}
		if vcs != "git" {
			err := fmt.Errorf("vanity host %s advertises non-git vcs %q", candidate, vcs)
			vanityMemo.Store(scheme+"://"+candidate, vanityMemoEntry{err: err})
			return "", "", err
		}
		vanityMemo.Store(scheme+"://"+candidate, vanityMemoEntry{prefix: prefix, repoRoot: repoRoot})
		return prefix, repoRoot, nil
	}

	return "", "", fmt.Errorf("no octo-import meta tag found for %s (tried %s)", path, strings.Join(candidates, ", "))
}

type vanityMemoEntry struct {
	prefix   string
	repoRoot string
	err      error
}

// vanityCandidates returns path and every ancestor up to the host root.
func vanityCandidates(path string) []string {
	parts := strings.Split(path, "/")
	var out []string
	for i := len(parts); i >= 1; i-- {
		out = append(out, strings.Join(parts[:i], "/"))
	}
	return out
}

// fetchOctoImportMeta GETs the ?octo-get=1 page and extracts the first
// <meta name="octo-import" content="<prefix> <vcs> <repoRoot>"> tag.
func fetchOctoImportMeta(ctx context.Context, scheme string, candidate string) (string, string, string, bool, error) {
	reqURL := scheme + "://" + candidate + "?octo-get=1"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return "", "", "", false, fmt.Errorf("building vanity lookup for %s: %w", candidate, err)
	}
	resp, err := vanityHTTPClient.Do(req)
	if err != nil {
		return "", "", "", false, fmt.Errorf("fetching %s: %w", reqURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", "", false, fmt.Errorf("reading %s: %w", reqURL, err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", "", false, nil
	}

	prefix, vcs, repoRoot, found := parseOctoImportMeta(body)
	return prefix, vcs, repoRoot, found, nil
}

// parseOctoImportMeta scans HTML for the octo-import meta tag (stdlib only).
func parseOctoImportMeta(body []byte) (string, string, string, bool) {
	s := string(body)
	for {
		idx := strings.Index(s, "<meta")
		if idx == -1 {
			return "", "", "", false
		}
		rest := s[idx+len("<meta"):]
		end := strings.Index(rest, ">")
		if end == -1 {
			return "", "", "", false
		}
		tag := rest[:end]
		s = rest[end+1:]

		name := metaAttr(tag, "name")
		if name != "octo-import" {
			continue
		}
		content := metaAttr(tag, "content")
		fields := strings.Fields(content)
		if len(fields) != 3 {
			continue
		}
		return fields[0], fields[1], fields[2], true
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
	if after, ok := strings.CutPrefix(repoRoot, "git@"); ok {
		host, p, hasColon := strings.Cut(after, ":")
		if hasColon && host != "" {
			return host + "/" + strings.TrimSuffix(strings.Trim(p, "/"), ".git"), nil
		}
	}
	if strings.Contains(repoRoot, "://") {
		u, err := url.Parse(repoRoot)
		if err != nil || u.Host == "" {
			return "", fmt.Errorf("invalid vanity repoRoot %q", repoRoot)
		}
		return u.Hostname() + "/" + strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"), nil
	}
	return "", fmt.Errorf("invalid vanity repoRoot %q (expected https:// or git@ URL)", repoRoot)
}

func firstSegment(path string) string {
	seg, _, _ := strings.Cut(path, "/")
	return seg
}

// isLoopbackHost reports whether host (optionally with port) is localhost,
// 127.0.0.1, or [::1]/::1.
func isLoopbackHost(host string) bool {
	bare := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		bare = h
	}
	bare = strings.TrimSuffix(strings.TrimPrefix(bare, "["), "]")
	return bare == "localhost" || bare == "127.0.0.1" || bare == "::1"
}
