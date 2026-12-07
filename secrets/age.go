package secrets

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"filippo.io/age/plugin"
	"golang.org/x/crypto/ssh"
)

// IdentityOptions configures the host-local sources searched for age decryption identities.
type IdentityOptions struct {
	InlineKey   string
	KeyFile     string
	ConfigFiles []string
	DefaultFile string
	SSHKeyFiles []string
}

// DefaultIdentityOptions builds IdentityOptions from environment variables, config paths, and user defaults.
func DefaultIdentityOptions(configFiles []string) IdentityOptions {
	envKey, _ := os.LookupEnv("OCTOCOMPOSE_AGE_KEY")
	envKeyFile, _ := os.LookupEnv("OCTOCOMPOSE_AGE_KEY_FILE")
	opts := IdentityOptions{
		InlineKey:   strings.TrimSpace(envKey),
		KeyFile:     expandHome(strings.TrimSpace(envKeyFile)),
		ConfigFiles: make([]string, 0, len(configFiles)),
	}

	for _, p := range configFiles {
		trimmed := strings.TrimSpace(p)
		if trimmed != "" {
			opts.ConfigFiles = append(opts.ConfigFiles, expandHome(trimmed))
		}
	}

	configDir, err := os.UserConfigDir()
	if err == nil {
		opts.DefaultFile = filepath.Join(configDir, "octocompose", "identities.txt")
	}

	homeDir, err := os.UserHomeDir()
	if err == nil {
		opts.SSHKeyFiles = []string{
			filepath.Join(homeDir, ".ssh", "id_ed25519"),
			filepath.Join(homeDir, ".ssh", "id_rsa"),
		}
	}

	return opts
}

// LoadIdentities loads age, plugin, and SSH decryption identities according to opts.
func LoadIdentities(opts IdentityOptions) ([]age.Identity, error) {
	var identities []age.Identity

	if opts.InlineKey != "" {
		ids, err := parseIdentityBytes([]byte(opts.InlineKey))
		if err != nil {
			return nil, fmt.Errorf("parsing OCTOCOMPOSE_AGE_KEY: %w", err)
		}
		identities = append(identities, ids...)
	}

	if opts.KeyFile != "" {
		ids, err := loadIdentityFile(opts.KeyFile, false)
		if err != nil {
			return nil, fmt.Errorf("loading identity file %s: %w", opts.KeyFile, err)
		}
		identities = append(identities, ids...)
	}

	for _, path := range opts.ConfigFiles {
		ids, err := loadIdentityFile(path, false)
		if err != nil {
			return nil, fmt.Errorf("loading configured identity %s: %w", path, err)
		}
		identities = append(identities, ids...)
	}

	if opts.DefaultFile != "" {
		ids, err := loadIdentityFile(opts.DefaultFile, true)
		if err != nil {
			return nil, fmt.Errorf("loading default identity file %s: %w", opts.DefaultFile, err)
		}
		identities = append(identities, ids...)
	}

	for _, path := range opts.SSHKeyFiles {
		ids, err := loadIdentityFile(path, true)
		if err != nil {
			var passErr *ssh.PassphraseMissingError
			if errors.As(err, &passErr) {
				continue
			}
			return nil, fmt.Errorf("loading SSH identity %s: %w", path, err)
		}
		identities = append(identities, ids...)
	}

	return identities, nil
}

// Decrypt decrypts age-encrypted ciphertext using the provided identities.
func Decrypt(ciphertext []byte, identities []age.Identity) ([]byte, error) {
	if len(identities) == 0 {
		return nil, ErrNoIdentities
	}

	r, err := age.Decrypt(bytes.NewReader(ciphertext), identities...)
	if err != nil {
		return nil, fmt.Errorf("decrypting age secret: %w", err)
	}

	plain, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("reading decrypted age secret: %w", err)
	}

	return plain, nil
}

// ReadSecret reads a resolved secret file, decrypting it with identities when encrypted.
func ReadSecret(resolved Resolved, identities []age.Identity) ([]byte, error) {
	data, err := os.ReadFile(resolved.Path)
	if err != nil {
		return nil, fmt.Errorf("reading secret %s: %w", resolved.Path, err)
	}

	if !resolved.Encrypted {
		return data, nil
	}

	plain, err := Decrypt(data, identities)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", resolved.Path, err)
	}

	return plain, nil
}

func loadIdentityFile(path string, optional bool) ([]age.Identity, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if optional && errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	return parseIdentityBytes(data)
}

func parseIdentityBytes(data []byte) ([]age.Identity, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil
	}

	if bytes.HasPrefix(trimmed, []byte("-----BEGIN ")) {
		id, err := agessh.ParseIdentity(trimmed)
		if err != nil {
			return nil, err
		}
		return []age.Identity{id}, nil
	}

	var identities []age.Identity
	scanner := bufio.NewScanner(bytes.NewReader(trimmed))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		if strings.HasPrefix(line, "AGE-PLUGIN-") {
			id, err := plugin.NewIdentity(line, nil)
			if err != nil {
				return nil, err
			}
			identities = append(identities, id)
			continue
		}

		ids, err := age.ParseIdentities(strings.NewReader(line))
		if err != nil {
			return nil, err
		}
		identities = append(identities, ids...)
	}

	err := scanner.Err()
	if err != nil {
		return nil, err
	}

	return identities, nil
}

func expandHome(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return path
		}
		if path == "~" {
			return home
		}
		return filepath.Join(home, path[2:])
	}

	return path
}
