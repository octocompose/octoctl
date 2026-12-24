package trust

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"
)

// ResolveSigningPublicKey returns the SSH public key line for a git
// user.signingkey value: a key:: literal or a path to the public key file.
func ResolveSigningPublicKey(signingKey string) (string, error) {
	trimmed := strings.TrimSpace(signingKey)
	if trimmed == "" {
		return "", fmt.Errorf("git user.signingkey is not configured")
	}
	literal, ok := strings.CutPrefix(trimmed, "key::")
	if ok {
		return strings.TrimSpace(literal), nil
	}

	expanded := trimmed
	if strings.HasPrefix(expanded, "~/") {
		home, err := os.UserHomeDir()
		if err == nil {
			expanded = filepath.Join(home, expanded[2:])
		}
	}

	for _, candidate := range []string{expanded, expanded + ".pub"} {
		data, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}
		_, _, _, _, parseErr := ssh.ParseAuthorizedKey(data)
		if parseErr == nil {
			return strings.TrimSpace(string(data)), nil
		}
	}

	return "", fmt.Errorf("cannot read SSH public key from user.signingkey %q", signingKey)
}
