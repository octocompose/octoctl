// Package registry queries OCI registries for image tags (anonymous auth).
package registry

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"

	"golang.org/x/mod/semver"
)

// responseTimeout bounds a single registry HTTP round trip.
const responseTimeout = 15 * time.Second

// LatestTag returns the highest semver-shaped tag of image (e.g.
// "docker.io/library/nginx:1.27" -> "v1.28.0" when the registry serves it).
// The image's own tag or digest is ignored; only the tag list is consulted.
func LatestTag(ctx context.Context, image string) (string, error) {
	ref, err := ParseImageRef(image)
	if err != nil {
		return "", err
	}

	client := &auth.Client{
		Client: &http.Client{Timeout: responseTimeout},
		Cache:  auth.NewCache(),
	}
	repo := &remote.Repository{
		Client:    client,
		Reference: ref,
		PlainHTTP: isLoopbackHost(ref.Host()),
	}

	var latest string
	err = repo.Tags(ctx, "", func(tags []string) error {
		for _, tag := range tags {
			if !semver.IsValid(tag) {
				continue
			}
			if latest == "" || semver.Compare(tag, latest) > 0 {
				latest = tag
			}
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("listing tags for %s: %w", ref.Repository, err)
	}
	if latest == "" {
		return "", fmt.Errorf("no semver tags for %s", ref.Repository)
	}

	return latest, nil
}

// ParseImageRef parses image ("nginx", "library/nginx:1.27",
// "ghcr.io/acme/app:v2") into a registry reference, normalizing docker.io to
// registry-1.docker.io and adding the library/ prefix for single-segment
// docker.io repositories.
func ParseImageRef(image string) (registry.Reference, error) {
	raw := strings.TrimSpace(image)
	if raw == "" {
		return registry.Reference{}, fmt.Errorf("empty image reference")
	}

	host := "docker.io"
	rest := raw
	if i := strings.IndexByte(raw, '/'); i > 0 && (strings.ContainsAny(raw[:i], ".:") || raw[:i] == "localhost") {
		host = raw[:i]
		rest = raw[i+1:]
	}
	if host == "docker.io" {
		host = "registry-1.docker.io"
		if !strings.Contains(rest, "/") {
			rest = "library/" + rest
		}
	}

	// Split off any :tag or @digest; the tag list is what matters.
	repo := rest
	if i := strings.IndexByte(rest, '@'); i >= 0 {
		repo = rest[:i]
	}
	if i := strings.LastIndexByte(repo, ':'); i >= 0 {
		repo = repo[:i]
	}
	if repo == "" {
		return registry.Reference{}, fmt.Errorf("image %q has no repository", raw)
	}

	ref, err := registry.ParseReference(host + "/" + repo)
	if err != nil {
		return registry.Reference{}, fmt.Errorf("parsing image %q: %w", raw, err)
	}
	return ref, nil
}

// isLoopbackHost reports whether host (with optional :port) is a loopback address.
func isLoopbackHost(host string) bool {
	hostname, _, _ := strings.Cut(host, ":")
	if hostname == "localhost" {
		return true
	}
	ip := net.ParseIP(hostname)
	return ip != nil && ip.IsLoopback()
}
