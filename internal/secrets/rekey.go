package secrets

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"filippo.io/age"
)

// RekeyOptions configures an in-place re-encryption run for .age secrets.
type RekeyOptions struct {
	Cwd              string
	Target           string
	RootOnly         bool
	Paths            []string
	IdentityOptions  IdentityOptions
	ExtraIdentities  []string
	ConfigRecipients []string
	DryRun           bool
	Verify           bool
}

// RekeyEntry describes one re-encrypted (or planned, in DryRun) secret file.
type RekeyEntry struct {
	Path           string `json:"path"`
	Scope          string `json:"scope"`
	RecipientCount int    `json:"recipient_count"`
}

// RekeyResult summarizes a completed or dry-run rekey operation.
type RekeyResult struct {
	DryRun bool         `json:"dry_run"`
	Files  []RekeyEntry `json:"files"`
}

type discoveredSecret struct {
	relPath     string
	scopeTarget string
	scopeLabel  string
}

type pendingRekey struct {
	relPath    string
	ciphertext []byte
	entry      RekeyEntry
}

// Rekey decrypts all matching .age files and re-encrypts them for each scope's current recipients.
func Rekey(opts RekeyOptions) (RekeyResult, error) {
	if opts.Cwd == "" {
		return RekeyResult{}, fmt.Errorf("rekey requires a working directory")
	}
	if opts.Target != "" && opts.RootOnly {
		return RekeyResult{}, fmt.Errorf("--target and --root-only are mutually exclusive")
	}
	if len(opts.Paths) > 0 && (opts.Target != "" || opts.RootOnly) {
		return RekeyResult{}, fmt.Errorf("explicit paths cannot be combined with --target or --root-only")
	}

	root, err := os.OpenRoot(opts.Cwd)
	if err != nil {
		return RekeyResult{}, fmt.Errorf("opening working directory %s: %w", opts.Cwd, err)
	}
	defer func() { _ = root.Close() }()

	discovered, err := discoverRekeySecrets(root, opts)
	if err != nil {
		return RekeyResult{}, err
	}
	if len(discovered) == 0 {
		return RekeyResult{DryRun: opts.DryRun, Files: []RekeyEntry{}}, nil
	}

	baseIDs, err := LoadIdentities(opts.IdentityOptions)
	if err != nil {
		return RekeyResult{}, err
	}

	var extraIDs []age.Identity
	for _, rawPath := range opts.ExtraIdentities {
		trimmed := strings.TrimSpace(rawPath)
		if trimmed == "" {
			continue
		}
		expanded := expandHome(trimmed)
		ids, loadErr := loadIdentityFile(expanded, false)
		if loadErr != nil {
			return RekeyResult{}, fmt.Errorf("loading identity %s: %w", expanded, loadErr)
		}
		extraIDs = append(extraIDs, ids...)
	}

	decryptIDs := make([]age.Identity, 0, len(baseIDs)+len(extraIDs))
	decryptIDs = append(decryptIDs, baseIDs...)
	decryptIDs = append(decryptIDs, extraIDs...)
	if len(decryptIDs) == 0 {
		return RekeyResult{}, ErrNoIdentities
	}

	verifyIDs := decryptIDs
	if len(extraIDs) > 0 && len(baseIDs) > 0 {
		verifyIDs = baseIDs
	}

	scopeRecipients := make(map[string][]age.Recipient)
	for _, item := range discovered {
		_, cached := scopeRecipients[item.scopeTarget]
		if cached {
			continue
		}
		recOpts := DefaultRecipientOptions(opts.Cwd, item.scopeTarget, opts.ConfigRecipients)
		loaded, loadErr := LoadRecipients(recOpts)
		if loadErr != nil {
			return RekeyResult{}, fmt.Errorf("loading recipients for %s: %w", item.scopeLabel, loadErr)
		}
		if len(loaded) == 0 {
			return RekeyResult{}, fmt.Errorf("scope %s: %w", item.scopeLabel, ErrNoRecipients)
		}
		mixErr := CheckRecipientMix(loaded)
		if mixErr != nil {
			return RekeyResult{}, fmt.Errorf("recipients for %s: %w", item.scopeLabel, mixErr)
		}
		scopeRecipients[item.scopeTarget] = Recipients(loaded)
	}

	pending := make([]pendingRekey, 0, len(discovered))
	for _, item := range discovered {
		ciphertext, readErr := root.ReadFile(item.relPath)
		if readErr != nil {
			return RekeyResult{}, fmt.Errorf("reading %s: %w", item.relPath, readErr)
		}

		plain, decErr := Decrypt(ciphertext, decryptIDs)
		if decErr != nil {
			return RekeyResult{}, fmt.Errorf("decrypting %s: %w", item.relPath, decErr)
		}

		recs := scopeRecipients[item.scopeTarget]
		nextCiphertext, encErr := Encrypt(plain, recs)
		if encErr != nil {
			clear(plain)
			return RekeyResult{}, fmt.Errorf("encrypting %s: %w", item.relPath, encErr)
		}

		if opts.Verify {
			checkPlain, verifyErr := Decrypt(nextCiphertext, verifyIDs)
			if verifyErr != nil {
				clear(plain)
				return RekeyResult{}, fmt.Errorf("verifying %s with current identities: %w", item.relPath, verifyErr)
			}
			equal := bytes.Equal(plain, checkPlain)
			clear(checkPlain)
			if !equal {
				clear(plain)
				return RekeyResult{}, fmt.Errorf("verifying %s: decrypted payload mismatch", item.relPath)
			}
		}

		clear(plain)

		pending = append(pending, pendingRekey{
			relPath:    item.relPath,
			ciphertext: nextCiphertext,
			entry: RekeyEntry{
				Path:           item.relPath,
				Scope:          item.scopeLabel,
				RecipientCount: len(recs),
			},
		})
	}

	result := RekeyResult{
		DryRun: opts.DryRun,
		Files:  make([]RekeyEntry, 0, len(pending)),
	}
	for _, p := range pending {
		if !opts.DryRun {
			writeErr := writeAtomicInRoot(root, p.relPath, p.ciphertext)
			if writeErr != nil {
				return RekeyResult{}, fmt.Errorf("writing %s: %w", p.entry.Path, writeErr)
			}
		}
		result.Files = append(result.Files, p.entry)
	}

	return result, nil
}

func writeAtomicInRoot(root *os.Root, relPath string, data []byte) error {
	var randBytes [8]byte
	_, err := rand.Read(randBytes[:])
	if err != nil {
		return fmt.Errorf("generating temp filename: %w", err)
	}

	dir := path.Dir(relPath)
	tmpRel := ".secret-" + hex.EncodeToString(randBytes[:])
	if dir != "." {
		tmpRel = path.Join(dir, tmpRel)
	}

	f, err := root.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("creating temp secret file: %w", err)
	}

	_, err = f.Write(data)
	if err != nil {
		_ = f.Close()
		_ = root.Remove(tmpRel)
		return err
	}
	err = f.Close()
	if err != nil {
		_ = root.Remove(tmpRel)
		return err
	}

	err = root.Rename(tmpRel, relPath)
	if err != nil {
		_ = root.Remove(tmpRel)
		return err
	}

	return nil
}

func discoverRekeySecrets(root *os.Root, opts RekeyOptions) ([]discoveredSecret, error) {
	seen := make(map[string]discoveredSecret)

	if len(opts.Paths) > 0 {
		for _, raw := range opts.Paths {
			rel, normErr := normalizeRekeyPath(opts.Cwd, raw)
			if normErr != nil {
				return nil, normErr
			}
			info, statErr := root.Stat(rel)
			if statErr != nil {
				return nil, fmt.Errorf("stat %s: %w", rel, statErr)
			}
			if info.IsDir() {
				err := walkAgeFiles(root, rel, seen)
				if err != nil {
					return nil, err
				}
				continue
			}
			if !strings.HasSuffix(rel, ".age") {
				return nil, fmt.Errorf("secret path %s must end in .age", rel)
			}
			target, label := inferSecretScope(rel)
			seen[rel] = discoveredSecret{
				relPath:     rel,
				scopeTarget: target,
				scopeLabel:  label,
			}
		}
	} else if opts.Target != "" {
		relDir := path.Join("octocompose", "targets", opts.Target, "secrets")
		err := walkAgeFiles(root, relDir, seen)
		if err != nil {
			return nil, err
		}
	} else {
		err := walkAgeFiles(root, "secrets", seen)
		if err != nil {
			return nil, err
		}
		if !opts.RootOnly {
			targetsDir := filepath.Join(opts.Cwd, "octocompose", "targets")
			entries, readErr := os.ReadDir(targetsDir)
			if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
				return nil, fmt.Errorf("reading targets dir: %w", readErr)
			}
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				relDir := path.Join("octocompose", "targets", e.Name(), "secrets")
				err = walkAgeFiles(root, relDir, seen)
				if err != nil {
					return nil, err
				}
			}
		}
	}

	out := make([]discoveredSecret, 0, len(seen))
	for _, item := range seen {
		out = append(out, item)
	}
	slices.SortFunc(out, func(a discoveredSecret, b discoveredSecret) int {
		return cmp.Compare(a.relPath, b.relPath)
	})

	return out, nil
}

func walkAgeFiles(root *os.Root, relDir string, seen map[string]discoveredSecret) error {
	_, err := root.Stat(relDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat %s: %w", relDir, err)
	}

	return fs.WalkDir(root.FS(), relDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel := filepath.ToSlash(p)
		if d.IsDir() {
			if isForbiddenRekeyDir(rel) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".age") {
			return nil
		}
		target, label := inferSecretScope(rel)
		seen[rel] = discoveredSecret{
			relPath:     rel,
			scopeTarget: target,
			scopeLabel:  label,
		}
		return nil
	})
}

func normalizeRekeyPath(cwd string, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("empty secret path")
	}

	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}

	candidate := trimmed
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(absCwd, candidate)
	}
	absPath, err := filepath.Abs(candidate)
	if err != nil {
		return "", err
	}

	rel, err := filepath.Rel(absCwd, absPath)
	if err != nil {
		return "", err
	}
	rel = filepath.ToSlash(rel)
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("path %q escapes deployment directory", raw)
	}
	if isForbiddenRekeyDir(rel) {
		return "", fmt.Errorf("path %q is inside a protected directory", raw)
	}

	return rel, nil
}

func isForbiddenRekeyDir(rel string) bool {
	return rel == "builds" || strings.HasPrefix(rel, "builds/") ||
		rel == ".git" || strings.HasPrefix(rel, ".git/")
}

func inferSecretScope(rel string) (string, string) {
	rest, ok := strings.CutPrefix(rel, "octocompose/targets/")
	if !ok {
		return "", "root"
	}
	target, afterTarget, hasSlash := strings.Cut(rest, "/")
	if !hasSlash || target == "" {
		return "", "root"
	}
	if afterTarget == "secrets" || strings.HasPrefix(afterTarget, "secrets/") {
		return target, target
	}

	return "", "root"
}
