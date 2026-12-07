package secrets

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"filippo.io/age"
	"filippo.io/age/agessh"
)

// ErrNoRecipients reports that encryption was attempted without any configured age recipients.
var ErrNoRecipients = errors.New("no age encryption recipients configured")

// RecipientOptions configures where age encryption recipients are loaded from.
type RecipientOptions struct {
	Cwd         string
	Target      string
	Inline      []string
	DefaultFile string
}

// DefaultRecipientOptions builds RecipientOptions for cwd, target, and ~/.config/octocompose/recipients.age.
func DefaultRecipientOptions(cwd string, target string, configRecipients []string) RecipientOptions {
	opts := RecipientOptions{
		Cwd:    cwd,
		Target: target,
		Inline: append([]string(nil), configRecipients...),
	}

	envRecip, _ := os.LookupEnv("OCTOCOMPOSE_AGE_RECIPIENTS")
	envRecip = strings.TrimSpace(envRecip)
	if envRecip != "" {
		for _, line := range strings.Split(envRecip, "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				opts.Inline = append(opts.Inline, trimmed)
			}
		}
	}

	cfgDir, err := os.UserConfigDir()
	if err == nil {
		opts.DefaultFile = filepath.Join(cfgDir, "octocompose", "recipients.age")
	}

	return opts
}

// LoadRecipients loads public age/SSH recipients from repo directories, config, or user default file.
func LoadRecipients(opts RecipientOptions) ([]age.Recipient, error) {
	var recipients []age.Recipient

	if opts.Cwd != "" {
		globalDir := filepath.Join(opts.Cwd, "octocompose", "recipients")
		recs, err := loadRecipientsDir(globalDir)
		if err != nil {
			return nil, err
		}
		recipients = append(recipients, recs...)

		if opts.Target != "" {
			targetDir := filepath.Join(opts.Cwd, "octocompose", "targets", opts.Target, "recipients")
			targetRecs, err := loadRecipientsDir(targetDir)
			if err != nil {
				return nil, err
			}
			recipients = append(recipients, targetRecs...)
		}
	}

	for _, line := range opts.Inline {
		recs, err := parseRecipientLines([]byte(line))
		if err != nil {
			return nil, fmt.Errorf("parsing configured recipient: %w", err)
		}
		recipients = append(recipients, recs...)
	}

	if len(recipients) == 0 && opts.DefaultFile != "" {
		data, err := os.ReadFile(opts.DefaultFile)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("reading recipients file %s: %w", opts.DefaultFile, err)
		}
		if err == nil {
			recs, parseErr := parseRecipientLines(data)
			if parseErr != nil {
				return nil, fmt.Errorf("parsing recipients file %s: %w", opts.DefaultFile, parseErr)
			}
			recipients = append(recipients, recs...)
		}
	}

	return recipients, nil
}

// Encrypt encrypts plaintext for recipients using age.
func Encrypt(plaintext []byte, recipients []age.Recipient) ([]byte, error) {
	if len(recipients) == 0 {
		return nil, ErrNoRecipients
	}

	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, recipients...)
	if err != nil {
		return nil, fmt.Errorf("initializing age encryption: %w", err)
	}
	_, err = w.Write(plaintext)
	if err != nil {
		return nil, fmt.Errorf("encrypting secret payload: %w", err)
	}
	err = w.Close()
	if err != nil {
		return nil, fmt.Errorf("finalizing age encryption: %w", err)
	}

	return buf.Bytes(), nil
}

// WriteEncryptedSecret encrypts plaintext for recipients and atomically writes it to path.
func WriteEncryptedSecret(path string, plaintext []byte, recipients []age.Recipient) error {
	ciphertext, err := Encrypt(plaintext, recipients)
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	err = os.MkdirAll(dir, 0o750)
	if err != nil {
		return fmt.Errorf("creating secret dir %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".secret-*")
	if err != nil {
		return fmt.Errorf("creating temp secret file: %w", err)
	}
	tmpPath := tmp.Name()

	_, err = tmp.Write(ciphertext)
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	err = tmp.Chmod(0o600)
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	err = tmp.Close()
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	err = os.Rename(tmpPath, path)
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	return nil
}

// GenerateSecret produces a cryptographically random secret matching "<kind>:<length>".
// Supported kinds are "urlsafe", "password", and "hex".
func GenerateSecret(spec string) (string, error) {
	kind, rawLen, ok := strings.Cut(strings.TrimSpace(spec), ":")
	if !ok {
		return "", fmt.Errorf("invalid secret generator spec %q", spec)
	}

	length, err := strconv.Atoi(rawLen)
	if err != nil || length <= 0 || length > 4096 {
		return "", fmt.Errorf("invalid secret generator length in %q", spec)
	}

	switch kind {
	case "urlsafe":
		raw := make([]byte, length)
		_, err = rand.Read(raw)
		if err != nil {
			return "", fmt.Errorf("generating random bytes: %w", err)
		}
		return base64.RawURLEncoding.EncodeToString(raw)[:length], nil
	case "hex":
		raw := make([]byte, (length+1)/2)
		_, err = rand.Read(raw)
		if err != nil {
			return "", fmt.Errorf("generating random bytes: %w", err)
		}
		return hex.EncodeToString(raw)[:length], nil
	case "password":
		const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789!@#$%^&*-_=+"
		maxIdx := big.NewInt(int64(len(alphabet)))
		var out strings.Builder
		out.Grow(length)
		for range length {
			n, randErr := rand.Int(rand.Reader, maxIdx)
			if randErr != nil {
				return "", fmt.Errorf("generating password: %w", randErr)
			}
			out.WriteByte(alphabet[n.Int64()])
		}
		return out.String(), nil
	default:
		return "", fmt.Errorf("unsupported secret generator kind %q", kind)
	}
}

func loadRecipientsDir(dir string) ([]age.Recipient, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("opening recipients dir %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()

	var recipients []age.Recipient
	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || filepath.Ext(d.Name()) != ".pub" {
			return nil
		}

		data, err := root.ReadFile(rel)
		if err != nil {
			return fmt.Errorf("reading recipient %s: %w", rel, err)
		}

		recs, err := parseRecipientLines(data)
		if err != nil {
			return fmt.Errorf("parsing recipient %s: %w", rel, err)
		}
		recipients = append(recipients, recs...)
		return nil
	})
	if err != nil {
		return nil, err
	}

	return recipients, nil
}

func parseRecipientLines(data []byte) ([]age.Recipient, error) {
	var out []age.Recipient
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		if strings.HasPrefix(line, "ssh-") {
			r, err := agessh.ParseRecipient(line) //nolint:staticcheck // SSH recipient interoperability per plan.md
			if err != nil {
				return nil, err
			}
			out = append(out, r)
			continue
		}

		recs, err := age.ParseRecipients(strings.NewReader(line)) //nolint:staticcheck // accepts both post-quantum age1pq1 and legacy age1 recipients
		if err != nil {
			return nil, err
		}
		out = append(out, recs...)
	}

	err := scanner.Err()
	if err != nil {
		return nil, err
	}

	return out, nil
}
