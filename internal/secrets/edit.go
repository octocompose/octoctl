package secrets

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"filippo.io/age"
)

var (
	// ErrEmptySecret reports an empty secret value; whitespace alone is legitimate.
	ErrEmptySecret = errors.New("secret value is empty")
	// ErrSecretExists reports that a secret file already exists at the addressed path.
	ErrSecretExists = errors.New("secret file already exists")
)

// EditOptions configures a single-secret encrypt-and-write operation.
type EditOptions struct {
	Cwd              string
	RelPath          string // cwd-relative, settled by the caller
	ConfigRecipients []string
	VerifyIdentities []age.Identity // only when --verify
	DryRun           bool
}

// EditResult summarizes an Edit call.
type EditResult struct {
	Path           string `json:"path"`
	Scope          string `json:"scope"`
	RecipientCount int    `json:"recipient_count"`
	Created        bool   `json:"created"`
	Unchanged      bool   `json:"unchanged"`
	Declared       bool   `json:"declared"`
	DryRun         bool   `json:"dry_run"`
}

// Edit encrypts plaintext for the scope's current recipients and atomically
// writes it at RelPath (always 0600). It consumes and wipes plaintext.
func Edit(opts EditOptions, plaintext []byte) (EditResult, error) {
	defer clear(plaintext)

	if len(plaintext) == 0 {
		return EditResult{}, ErrEmptySecret
	}
	if opts.Cwd == "" {
		return EditResult{}, fmt.Errorf("edit requires a working directory")
	}

	rel, err := normalizeSecretPath(opts.Cwd, opts.RelPath)
	if err != nil {
		return EditResult{}, err
	}
	if !strings.HasSuffix(rel, ".age") {
		return EditResult{}, fmt.Errorf("secret path %s must end in .age", rel)
	}

	root, err := os.OpenRoot(opts.Cwd)
	if err != nil {
		return EditResult{}, fmt.Errorf("opening working directory %s: %w", opts.Cwd, err)
	}
	defer func() { _ = root.Close() }()

	plainSibling := strings.TrimSuffix(rel, ".age")
	if plainSibling != rel {
		_, statErr := root.Stat(plainSibling)
		if statErr == nil {
			return EditResult{}, fmt.Errorf("%w: %s and %s", ErrAmbiguousSecret, plainSibling, rel)
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			return EditResult{}, fmt.Errorf("stat %s: %w", plainSibling, statErr)
		}
	}

	return writeEncrypted(root, opts.Cwd, rel, plaintext, opts.ConfigRecipients, opts.VerifyIdentities, opts.DryRun)
}

// EncryptOptions configures an in-place plaintext-to-.age migration of one secret file.
type EncryptOptions struct {
	Cwd              string
	RelPath          string // cwd-relative .age destination, settled by the caller
	PlaintextRelPath string // cwd-relative plaintext source; must equal RelPath without .age
	ConfigRecipients []string
	Identities       []age.Identity // mandatory: the fresh .age must verify before the plaintext is removed
	DryRun           bool
}

// EncryptPlaintext encrypts an existing plaintext secret file to .age and
// removes the plaintext only after the fresh ciphertext verifies with Identities.
func EncryptPlaintext(opts EncryptOptions) (EditResult, error) {
	if opts.Cwd == "" {
		return EditResult{}, fmt.Errorf("encrypt requires a working directory")
	}

	rel, err := normalizeSecretPath(opts.Cwd, opts.RelPath)
	if err != nil {
		return EditResult{}, err
	}
	if !strings.HasSuffix(rel, ".age") {
		return EditResult{}, fmt.Errorf("secret path %s must end in .age", rel)
	}
	plainRel, err := normalizeSecretPath(opts.Cwd, opts.PlaintextRelPath)
	if err != nil {
		return EditResult{}, err
	}
	if plainRel+".age" != rel {
		return EditResult{}, fmt.Errorf("plaintext source %s does not match .age destination %s", plainRel, rel)
	}
	if len(opts.Identities) == 0 {
		return EditResult{}, fmt.Errorf("%w: refusing to remove plaintext %s without a verify identity", ErrNoIdentities, plainRel)
	}

	root, err := os.OpenRoot(opts.Cwd)
	if err != nil {
		return EditResult{}, fmt.Errorf("opening working directory %s: %w", opts.Cwd, err)
	}
	defer func() { _ = root.Close() }()

	data, err := root.ReadFile(plainRel)
	if err != nil {
		return EditResult{}, fmt.Errorf("reading plaintext %s: %w", plainRel, err)
	}
	defer clear(data)
	if len(data) == 0 {
		return EditResult{}, fmt.Errorf("%w: %s", ErrEmptySecret, plainRel)
	}

	res, err := writeEncrypted(root, opts.Cwd, rel, data, opts.ConfigRecipients, opts.Identities, opts.DryRun)
	if err != nil {
		return EditResult{}, err
	}
	if opts.DryRun {
		return res, nil
	}

	err = root.Remove(plainRel)
	if err != nil {
		return res, fmt.Errorf("removing plaintext %s after verified encryption: %w", plainRel, err)
	}

	return res, nil
}

// writeEncrypted encrypts plaintext for the scope of rel and atomically writes
// the ciphertext (0600), verifying first when verifyIDs is non-empty.
func writeEncrypted(root *os.Root, cwd string, rel string, plaintext []byte, configRecipients []string, verifyIDs []age.Identity, dryRun bool) (EditResult, error) {
	scopeTarget, scopeLabel := SecretScope(rel)

	_, statErr := root.Stat(rel)
	created := false
	if statErr != nil {
		if !errors.Is(statErr, os.ErrNotExist) {
			return EditResult{}, fmt.Errorf("stat %s: %w", rel, statErr)
		}
		created = true
	}

	recOpts := DefaultRecipientOptions(cwd, scopeTarget, configRecipients)
	loaded, loadErr := LoadRecipients(recOpts)
	if loadErr != nil {
		return EditResult{}, fmt.Errorf("loading recipients for %s: %w", scopeLabel, loadErr)
	}
	if len(loaded) == 0 {
		return EditResult{}, fmt.Errorf("scope %s: %w", scopeLabel, ErrNoRecipients)
	}
	mixErr := CheckRecipientMix(loaded)
	if mixErr != nil {
		return EditResult{}, fmt.Errorf("recipients for %s: %w", scopeLabel, mixErr)
	}
	recs := Recipients(loaded)

	ciphertext, encErr := Encrypt(plaintext, recs)
	if encErr != nil {
		return EditResult{}, fmt.Errorf("encrypting %s: %w", rel, encErr)
	}

	if len(verifyIDs) > 0 {
		checkPlain, verifyErr := Decrypt(ciphertext, verifyIDs)
		if verifyErr != nil {
			return EditResult{}, fmt.Errorf("verifying %s with current identities: %w", rel, verifyErr)
		}
		equal := bytes.Equal(plaintext, checkPlain)
		clear(checkPlain)
		if !equal {
			return EditResult{}, fmt.Errorf("verifying %s: decrypted payload mismatch", rel)
		}
	}

	result := EditResult{
		Path:           rel,
		Scope:          scopeLabel,
		RecipientCount: len(recs),
		Created:        created,
		DryRun:         dryRun,
	}
	if dryRun {
		return result, nil
	}

	if dir := path.Dir(rel); dir != "." {
		err := root.MkdirAll(dir, 0o750)
		if err != nil {
			return EditResult{}, fmt.Errorf("creating secret dir %s: %w", dir, err)
		}
	}

	err := writeAtomicInRoot(root, rel, ciphertext)
	if err != nil {
		return EditResult{}, fmt.Errorf("writing %s: %w", rel, err)
	}

	return result, nil
}
