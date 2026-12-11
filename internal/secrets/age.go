package secrets

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
	DefaultDir  string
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
		opts.DefaultDir = filepath.Join(configDir, "octocompose", "identities")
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

	if opts.DefaultDir != "" {
		ids, err := loadIdentitiesDir(opts.DefaultDir)
		if err != nil {
			return nil, fmt.Errorf("loading default identities dir %s: %w", opts.DefaultDir, err)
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

func loadIdentitiesDir(dir string) ([]age.Identity, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = root.Close() }()

	var identities []age.Identity
	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") || filepath.Ext(d.Name()) == ".pub" {
			return nil
		}

		data, readErr := root.ReadFile(rel)
		if readErr != nil {
			return fmt.Errorf("reading identity %s: %w", rel, readErr)
		}

		ids, parseErr := parseIdentityBytes(data)
		if parseErr != nil {
			return fmt.Errorf("parsing identity %s: %w", rel, parseErr)
		}
		identities = append(identities, ids...)
		return nil
	})
	if err != nil {
		return nil, err
	}

	return identities, nil
}

// LoadIdentityFiles loads additional identity files (e.g. --identity extras).
func LoadIdentityFiles(paths []string) ([]age.Identity, error) {
	var identities []age.Identity
	for _, rawPath := range paths {
		trimmed := strings.TrimSpace(rawPath)
		if trimmed == "" {
			continue
		}
		expanded := expandHome(trimmed)
		ids, err := loadIdentityFile(expanded, false)
		if err != nil {
			return nil, fmt.Errorf("loading identity %s: %w", expanded, err)
		}
		identities = append(identities, ids...)
	}
	return identities, nil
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
		line, _, _ := strings.Cut(scanner.Text(), "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "AGE-PLUGIN-") {
			id, err := plugin.NewIdentity(line, defaultPluginUI())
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

func defaultPluginUI() *plugin.ClientUI {
	return plugin.NewTerminalUI(
		func(format string, v ...any) {
			_, _ = fmt.Fprintf(os.Stderr, format+"\n", v...)
		},
		func(format string, v ...any) {
			_, _ = fmt.Fprintf(os.Stderr, "warning: "+format+"\n", v...)
		},
	)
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
