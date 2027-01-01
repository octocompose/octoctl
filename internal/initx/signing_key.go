package initx

import (
	"fmt"
	"path/filepath"
	"strings"

	octogit "github.com/octocompose/octo/git"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/trust"
)

const defaultSSHKey = "~/.ssh/id_ed25519"

// chooseSigningKey returns the SSH key to write to the new deployment's local
// git config, or "" when the configured user.signingkey is used as it is. It
// asks unless git already signs with SSH: with any other gpg.format the
// configured key is usually a GPG key ID.
func chooseSigningKey(eng *octo.Engine) (string, error) {
	configured, err := octogit.ConfigValue("", "user.signingkey")
	if err != nil {
		return "", err
	}
	format, err := octogit.ConfigValue("", "gpg.format")
	if err != nil {
		return "", err
	}
	if format == "ssh" && configured != "" {
		return "", nil
	}

	if !eng.Interactive() {
		if isSSHKeyFile(configured) {
			return "", nil
		}
		return "", fmt.Errorf("git user.signingkey is not an SSH key; the deployment repository is signed with SSH from its genesis commit on, run octo init in a terminal to choose a key, or set one: git config --global gpg.format ssh && git config --global user.signingkey <path-to-key>")
	}

	suggested := ""
	for _, key := range []string{configured, defaultSSHKey} {
		if isSSHKeyFile(key) {
			suggested = key
			break
		}
	}
	key, err := eng.PromptLine("SSH key to sign this deployment with", suggested)
	if err != nil {
		return "", err
	}
	if key == "" {
		return "", fmt.Errorf("no SSH key given; create one with ssh-keygen -t ed25519")
	}
	if key == configured && isSSHKeyFile(key) {
		return "", nil
	}
	// Git resolves a relative key against its working directory, not ours.
	if !filepath.IsAbs(key) && !strings.HasPrefix(key, "~/") {
		key = filepath.Join(eng.Cwd, key)
	}
	if !isSSHKeyFile(key) {
		return "", fmt.Errorf("%s is not an SSH key with a readable public key (%s.pub)", key, strings.TrimSuffix(key, ".pub"))
	}

	return key, nil
}

// isSSHKeyFile reports whether key is the path of an SSH key. A key:: literal
// is not: octo signs with a key file.
func isSSHKeyFile(key string) bool {
	if key == "" || strings.HasPrefix(key, "key::") {
		return false
	}
	_, err := trust.ResolveSigningPublicKey(key)
	return err == nil
}
