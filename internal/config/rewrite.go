package config

import (
	"net"
	"net/netip"
	"strings"
)

// RewriteImage rewrites an OCI image reference using longest-prefix registry rules.
func RewriteImage(image string, rules map[string]string) string {
	if image == "" || len(rules) == 0 {
		return image
	}

	registry, norm := normalizeImageRef(image)
	if isLoopbackRegistry(registry) {
		return image
	}

	bestPrefix := ""
	bestTarget := ""
	for prefix, target := range rules {
		cleanPrefix := strings.TrimRight(prefix, "/")
		if cleanPrefix == "" || len(cleanPrefix) <= len(bestPrefix) {
			continue
		}
		if !matchesImagePrefix(norm, cleanPrefix) {
			continue
		}
		bestPrefix = cleanPrefix
		bestTarget = strings.TrimRight(target, "/")
	}

	if bestPrefix == "" {
		return image
	}

	return bestTarget + norm[len(bestPrefix):]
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

func normalizeImageRef(image string) (string, string) {
	slash := strings.IndexByte(image, '/')
	if slash == -1 {
		return "docker.io", "docker.io/library/" + image
	}

	first := image[:slash]
	rest := image[slash+1:]
	if !isRegistryHost(first) {
		return "docker.io", "docker.io/" + image
	}

	if first == "index.docker.io" {
		first = "docker.io"
	}
	if first == "docker.io" && !strings.ContainsRune(rest, '/') {
		return "docker.io", "docker.io/library/" + rest
	}

	return first, first + "/" + rest
}

func isRegistryHost(segment string) bool {
	if strings.EqualFold(segment, "localhost") {
		return true
	}
	if strings.HasPrefix(segment, "[") {
		return true
	}

	return strings.ContainsAny(segment, ".:")
}

func isLoopbackRegistry(registry string) bool {
	host := registry
	if strings.HasPrefix(registry, "[") {
		h, _, err := net.SplitHostPort(registry)
		if err == nil {
			host = h
		} else {
			host = strings.TrimSuffix(strings.TrimPrefix(registry, "["), "]")
		}
	} else if strings.ContainsRune(registry, ':') {
		h, _, err := net.SplitHostPort(registry)
		if err == nil {
			host = h
		}
	}

	if strings.EqualFold(host, "localhost") {
		return true
	}

	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}

	return addr.IsLoopback()
}

func matchesImagePrefix(norm string, prefix string) bool {
	if norm == prefix {
		return true
	}
	if !strings.HasPrefix(norm, prefix) {
		return false
	}

	next := norm[len(prefix)]
	return next == '/' || next == ':' || next == '@'
}
