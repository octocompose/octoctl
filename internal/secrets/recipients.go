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
	"filippo.io/age/plugin"
)

// ErrNoRecipients reports that encryption was attempted without any configured age recipients.
var ErrNoRecipients = errors.New("no age encryption recipients configured")

// LoadedRecipient pairs a parsed age.Recipient with its raw public key text and source metadata.
type LoadedRecipient struct {
	Recipient age.Recipient
	Name      string
	Raw       string
	Source    string
	InRepo    bool
}

// Recipients extracts the underlying age.Recipient slice from loaded recipients.
func Recipients(loaded []LoadedRecipient) []age.Recipient {
	out := make([]age.Recipient, len(loaded))
	for i, lr := range loaded {
		out[i] = lr.Recipient
	}
	return out
}

// ErrMixedRecipients reports a recipient set that mixes post-quantum and classic age keys.
var ErrMixedRecipients = errors.New("recipients mix post-quantum and classic age keys")

// CheckRecipientMix returns ErrMixedRecipients when both post-quantum and classic recipients are present (age refuses mixed sets).
func CheckRecipientMix(loaded []LoadedRecipient) error {
	var postQuantum []string
	var classic []string
	for _, lr := range loaded {
		_, ok := lr.Recipient.(*age.HybridRecipient)
		if ok {
			postQuantum = append(postQuantum, lr.Name)
			continue
		}
		classic = append(classic, lr.Name)
	}
	if len(postQuantum) == 0 || len(classic) == 0 {
		return nil
	}

	return fmt.Errorf("%w (post-quantum: %s, classic: %s); rotate the classic recipients to post-quantum or remove them",
		ErrMixedRecipients, strings.Join(postQuantum, ", "), strings.Join(classic, ", "))
}

// PinRecipient writes a public recipient key under <destDir>/octocompose/recipients/ and returns the relative path written.
func PinRecipient(destDir string, lr LoadedRecipient) (string, error) {
	name := strings.TrimSpace(lr.Name)
	if name == "" {
		name = "default.pub"
	}
	if filepath.Ext(name) != ".pub" {
		name += ".pub"
	}

	dest := filepath.Join(destDir, "octocompose", "recipients", filepath.FromSlash(name))
	err := os.MkdirAll(filepath.Dir(dest), 0o750)
	if err != nil {
		return "", fmt.Errorf("creating recipients dir: %w", err)
	}
	err = os.WriteFile(dest, []byte(strings.TrimSpace(lr.Raw)+"\n"), 0o644) //nolint:gosec // public encryption key
	if err != nil {
		return "", fmt.Errorf("writing recipient %s: %w", dest, err)
	}

	return filepath.ToSlash(filepath.Join("octocompose", "recipients", name)), nil
}

// RecipientOptions configures where age encryption recipients are loaded from.
type RecipientOptions struct {
	Cwd        string
	Target     string
	Inline     []string
	DefaultDir string
}

// DefaultRecipientOptions builds RecipientOptions for cwd, target, and ~/.config/octocompose/recipients/.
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
			trimmed := strings.TrimSpace(line)
			if trimmed != "" {
				opts.Inline = append(opts.Inline, trimmed)
			}
		}
	}

	cfgDir, err := os.UserConfigDir()
	if err == nil {
		opts.DefaultDir = filepath.Join(cfgDir, "octocompose", "recipients")
	}

	return opts
}

// LoadRecipients loads public age/SSH recipients from repo directories, config, or user default dir.
func LoadRecipients(opts RecipientOptions) ([]LoadedRecipient, error) {
	var recipients []LoadedRecipient

	if opts.Cwd != "" {
		globalDir := filepath.Join(opts.Cwd, "octocompose", "recipients")
		recs, err := loadRecipientsDir(globalDir, true)
		if err != nil {
			return nil, err
		}
		recipients = append(recipients, recs...)

		if opts.Target != "" {
			targetDir := filepath.Join(opts.Cwd, "octocompose", "targets", opts.Target, "recipients")
			targetRecs, err := loadRecipientsDir(targetDir, true)
			if err != nil {
				return nil, err
			}
			recipients = append(recipients, targetRecs...)
		}
	}

	for i, line := range opts.Inline {
		name := "default.pub"
		if len(opts.Inline) > 1 {
			name = fmt.Sprintf("recipient-%d.pub", i+1)
		}
		recs, err := parseRecipientLines([]byte(line), name, "config/env", false)
		if err != nil {
			return nil, fmt.Errorf("parsing configured recipient: %w", err)
		}
		recipients = append(recipients, recs...)
	}

	if len(recipients) == 0 && opts.DefaultDir != "" {
		recs, err := loadRecipientsDir(opts.DefaultDir, false)
		if err != nil {
			return nil, err
		}
		recipients = append(recipients, recs...)
	}

	return recipients, nil
}

// GenerateIdentity generates a new age identity and recipient files under <configDir>/octocompose; classic selects a legacy X25519 identity.
func GenerateIdentity(configDir string, name string, classic bool) (age.Recipient, string, string, error) {
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return nil, "", "", fmt.Errorf("invalid identity name %q", name)
	}
	if configDir == "" {
		var err error
		configDir, err = os.UserConfigDir()
		if err != nil {
			return nil, "", "", fmt.Errorf("resolving user config dir: %w", err)
		}
	}

	identitiesDir := filepath.Join(configDir, "octocompose", "identities")
	err := os.MkdirAll(identitiesDir, 0o700)
	if err != nil {
		return nil, "", "", fmt.Errorf("creating identities dir %s: %w", identitiesDir, err)
	}

	recipientsDir := filepath.Join(configDir, "octocompose", "recipients")
	err = os.MkdirAll(recipientsDir, 0o700)
	if err != nil {
		return nil, "", "", fmt.Errorf("creating recipients dir %s: %w", recipientsDir, err)
	}

	identitiesPath := filepath.Join(identitiesDir, name+".key")
	_, statErr := os.Stat(identitiesPath)
	if statErr == nil {
		return nil, "", "", fmt.Errorf("identity %s already exists (%s)", name, identitiesPath)
	}
	if !errors.Is(statErr, os.ErrNotExist) {
		return nil, "", "", fmt.Errorf("checking identity %s: %w", identitiesPath, statErr)
	}
	recipientsPath := filepath.Join(recipientsDir, name+".pub")
	_, statErr = os.Stat(recipientsPath)
	if statErr == nil {
		return nil, "", "", fmt.Errorf("recipient %s already exists (%s)", name, recipientsPath)
	}
	if !errors.Is(statErr, os.ErrNotExist) {
		return nil, "", "", fmt.Errorf("checking recipient %s: %w", recipientsPath, statErr)
	}

	var id interface {
		age.Identity
		String() string
	}
	var rec age.Recipient
	if classic {
		xid, genErr := age.GenerateX25519Identity() //nolint:staticcheck // --classic intentionally generates a non-post-quantum identity
		if genErr != nil {
			return nil, "", "", fmt.Errorf("generating age identity: %w", genErr)
		}
		id = xid
		rec = xid.Recipient()
	} else {
		hid, genErr := age.GenerateHybridIdentity()
		if genErr != nil {
			return nil, "", "", fmt.Errorf("generating age identity: %w", genErr)
		}
		id = hid
		rec = hid.Recipient()
	}

	pub := fmt.Sprint(rec)
	idContent := fmt.Sprintf("# created by octoctl\n# public key: %s\n%s\n", pub, id.String())
	err = appendFile(identitiesPath, []byte(idContent), 0o600)
	if err != nil {
		return nil, "", "", fmt.Errorf("writing identity file %s: %w", identitiesPath, err)
	}

	err = appendFile(recipientsPath, []byte(pub+"\n"), 0o644)
	if err != nil {
		return nil, "", "", fmt.Errorf("writing recipient file %s: %w", recipientsPath, err)
	}

	return rec, identitiesPath, recipientsPath, nil
}

func appendFile(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, perm) //nolint:gosec // path is under user config dir
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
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

// GenerateSecret produces a cryptographically random secret matching "<kind>:<length>" (urlsafe, password, hex).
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

func loadRecipientsDir(dir string, inRepo bool) ([]LoadedRecipient, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("opening recipients dir %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()

	var recipients []LoadedRecipient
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

		source := filepath.Join(dir, filepath.FromSlash(rel))
		recs, err := parseRecipientLines(data, filepath.ToSlash(rel), source, inRepo)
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

func parseRecipientLines(data []byte, name string, source string, inRepo bool) ([]LoadedRecipient, error) {
	var out []LoadedRecipient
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
			out = append(out, LoadedRecipient{Recipient: r, Name: name, Raw: line, Source: source, InRepo: inRepo})
			continue
		}

		// Strip inline comments (e.g. "age1... # yubikey-1").
		line, _, _ = strings.Cut(line, "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "AGE-PLUGIN-") {
			return nil, fmt.Errorf("plugin identity stub %q is not a public recipient: put the age1<plugin>... public recipient in recipients/ and move AGE-PLUGIN-... to identities/", line)
		}

		recs, err := age.ParseRecipients(strings.NewReader(line)) //nolint:staticcheck // accepts both post-quantum age1pq1 and legacy age1 recipients
		if err == nil {
			for _, r := range recs {
				out = append(out, LoadedRecipient{Recipient: r, Name: name, Raw: line, Source: source, InRepo: inRepo})
			}
			continue
		}

		if strings.HasPrefix(line, "age1") {
			pr, pluginErr := plugin.NewRecipient(line, defaultPluginUI())
			if pluginErr == nil {
				out = append(out, LoadedRecipient{Recipient: pr, Name: name, Raw: line, Source: source, InRepo: inRepo})
				continue
			}
			return nil, pluginErr
		}

		return nil, err
	}

	err := scanner.Err()
	if err != nil {
		return nil, err
	}

	return out, nil
}
