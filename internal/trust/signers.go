package trust

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Signer represents one trusted SSH public key loaded from a .pub file under signers/.
type Signer struct {
	Name         string
	Fingerprint  string
	Raw          string
	RevokedAt    time.Time
	RevokeReason string
}

// Revoked reports whether s has been revoked.
func (s Signer) Revoked() bool {
	return !s.RevokedAt.IsZero()
}

type revocationEntry struct {
	until  time.Time
	reason string
}

// ParseRevocation parses a .pub.revoked sidecar file (line 1: RFC 3339 UTC, optional line 2: reason).
func ParseRevocation(data []byte) (time.Time, string, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return time.Time{}, "", fmt.Errorf("%w: empty revocation file", ErrInvalidRevocation)
	}

	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	line1 := strings.TrimSpace(lines[0])
	if !strings.HasSuffix(line1, "Z") {
		return time.Time{}, "", fmt.Errorf("%w: timestamp %q must be RFC 3339 UTC ending in Z", ErrInvalidRevocation, line1)
	}

	ts, err := time.Parse(time.RFC3339, line1)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w: parsing timestamp %q: %w", ErrInvalidRevocation, line1, err)
	}

	var reason string
	if len(lines) > 1 {
		reason = strings.TrimSpace(lines[1])
	}

	return ts.UTC(), reason, nil
}

// WriteRevocation atomically writes <dir>/<signerRel>.revoked (0644) with RFC 3339 UTC timestamp and optional reason.
func WriteRevocation(dir string, signerRel string, until time.Time, reason string) error {
	cleanRel := filepath.ToSlash(filepath.Clean(signerRel))
	if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") || strings.HasPrefix(cleanRel, "/") {
		return fmt.Errorf("invalid signer path %q", signerRel)
	}
	if !strings.HasSuffix(cleanRel, ".pub") {
		cleanRel += ".pub"
	}
	if until.IsZero() {
		return fmt.Errorf("%w: revocation timestamp is required", ErrInvalidRevocation)
	}

	trimmedReason := strings.TrimSpace(reason)
	if strings.ContainsAny(trimmedReason, "\r\n") {
		return fmt.Errorf("%w: revocation reason must be a single line", ErrInvalidRevocation)
	}

	var content strings.Builder
	content.WriteString(until.UTC().Truncate(time.Second).Format(time.RFC3339))
	content.WriteByte('\n')
	if trimmedReason != "" {
		content.WriteString(trimmedReason)
		content.WriteByte('\n')
	}

	dest := filepath.Join(dir, filepath.FromSlash(cleanRel+".revoked"))
	err := os.MkdirAll(filepath.Dir(dest), 0o750)
	if err != nil {
		return fmt.Errorf("creating signer dir: %w", err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(dest), ".revoked-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()

	_, err = tmp.WriteString(content.String())
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	err = tmp.Chmod(0o644)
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

	err = os.Rename(tmpPath, dest)
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	return nil
}

// SignersDir returns the per-repo trust directory octocompose/signers/<repo> under cwd.
func SignersDir(cwd string, repo string) string {
	return filepath.Join(cwd, "octocompose", "signers", filepath.FromSlash(repo))
}

// LoadSigners recursively reads all *.pub and *.pub.revoked files under dir (returning empty if dir is absent).
func LoadSigners(dir string) ([]Signer, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("opening signers dir %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()

	var signers []Signer
	revocations := map[string]revocationEntry{}

	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}

		slashRel := filepath.ToSlash(rel)
		switch {
		case strings.HasSuffix(d.Name(), ".pub.revoked"):
			data, readErr := root.ReadFile(rel)
			if readErr != nil {
				return fmt.Errorf("reading revocation %s: %w", rel, readErr)
			}
			until, reason, parseErr := ParseRevocation(data)
			if parseErr != nil {
				return fmt.Errorf("parsing revocation %s: %w", rel, parseErr)
			}
			pubRel := strings.TrimSuffix(slashRel, ".revoked")
			revocations[pubRel] = revocationEntry{until: until, reason: reason}
		case filepath.Ext(d.Name()) == ".pub":
			data, readErr := root.ReadFile(rel)
			if readErr != nil {
				return fmt.Errorf("reading signer %s: %w", rel, readErr)
			}
			signer, parseErr := ParseSigner(slashRel, data)
			if parseErr != nil {
				return fmt.Errorf("parsing signer %s: %w", rel, parseErr)
			}
			signers = append(signers, signer)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return applyRevocations(signers, revocations)
}

// signersPath returns the git-root-relative path of the signers/ directory for
// a module-root prefix ("" means the git root itself).
func signersPath(modPrefix string) string {
	trimmed := strings.Trim(filepath.ToSlash(modPrefix), "/")
	if trimmed == "" {
		return "signers"
	}
	return trimmed + "/signers"
}

// LoadSignersFromGitTree loads all signers/**/*.pub and *.pub.revoked blobs from commit rev without checking out files. modPrefix is the repo's module-root prefix ("" or "octo"/".octo").
func LoadSignersFromGitTree(ctx context.Context, repoDir string, rev string, modPrefix string) ([]Signer, error) {
	dir := signersPath(modPrefix)
	out, err := runGit(ctx, repoDir, "ls-tree", "-r", "--name-only", rev, "--", dir)
	if err != nil {
		return nil, fmt.Errorf("listing signers in %s: %w", rev, err)
	}

	var signers []Signer
	revocations := map[string]revocationEntry{}

	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}

		switch {
		case strings.HasSuffix(line, ".pub.revoked"):
			blob, readErr := runGit(ctx, repoDir, "cat-file", "blob", rev+":"+line)
			if readErr != nil {
				return nil, fmt.Errorf("reading %s at %s: %w", line, rev, readErr)
			}
			until, reason, parseErr := ParseRevocation(blob)
			if parseErr != nil {
				return nil, fmt.Errorf("parsing %s at %s: %w", line, rev, parseErr)
			}
			name := strings.TrimSuffix(strings.TrimPrefix(line, dir+"/"), ".revoked")
			revocations[name] = revocationEntry{until: until, reason: reason}
		case strings.HasSuffix(line, ".pub"):
			blob, readErr := runGit(ctx, repoDir, "cat-file", "blob", rev+":"+line)
			if readErr != nil {
				return nil, fmt.Errorf("reading %s at %s: %w", line, rev, readErr)
			}
			name := strings.TrimPrefix(line, dir+"/")
			signer, parseErr := ParseSigner(name, blob)
			if parseErr != nil {
				return nil, fmt.Errorf("parsing %s at %s: %w", line, rev, parseErr)
			}
			signers = append(signers, signer)
		}
	}

	return applyRevocations(signers, revocations)
}

func applyRevocations(signers []Signer, revocations map[string]revocationEntry) ([]Signer, error) {
	pubNames := make(map[string]struct{}, len(signers))
	for _, s := range signers {
		pubNames[s.Name] = struct{}{}
	}
	for pubRel := range revocations {
		_, ok := pubNames[pubRel]
		if !ok {
			return nil, fmt.Errorf("%w: orphan revocation %s.revoked without matching .pub", ErrInvalidRevocation, pubRel)
		}
	}

	earliestByFP := map[string]revocationEntry{}
	for i := range signers {
		rev, ok := revocations[signers[i].Name]
		if !ok {
			continue
		}
		signers[i].RevokeReason = rev.reason

		prev, exists := earliestByFP[signers[i].Fingerprint]
		if !exists || rev.until.Before(prev.until) {
			earliestByFP[signers[i].Fingerprint] = rev
		}
	}

	for i := range signers {
		earliest, ok := earliestByFP[signers[i].Fingerprint]
		if !ok {
			continue
		}
		signers[i].RevokedAt = earliest.until
		if signers[i].RevokeReason == "" {
			signers[i].RevokeReason = earliest.reason
		}
	}

	sort.Slice(signers, func(i, j int) bool {
		return signers[i].Name < signers[j].Name
	})

	return signers, nil
}

// ParseSigner parses a single SSH public key line into a Signer.
func ParseSigner(name string, raw []byte) (Signer, error) {
	trimmed := strings.TrimSpace(string(raw))
	pubKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(trimmed)) //nolint:dogsled // ssh.ParseAuthorizedKey returns 5 values
	if err != nil {
		return Signer{}, fmt.Errorf("invalid SSH public key: %w", err)
	}

	return Signer{
		Name:        name,
		Fingerprint: ssh.FingerprintSHA256(pubKey),
		Raw:         trimmed,
	}, nil
}

// WriteSigner validates pubKeyLine and atomically writes it to dir/relPath (ensuring .pub suffix).
func WriteSigner(dir string, relPath string, pubKeyLine string) error {
	cleanRel := filepath.ToSlash(filepath.Clean(relPath))
	if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") || strings.HasPrefix(cleanRel, "/") {
		return fmt.Errorf("invalid signer path %q", relPath)
	}
	if !strings.HasSuffix(cleanRel, ".pub") {
		cleanRel += ".pub"
	}

	signer, err := ParseSigner(cleanRel, []byte(pubKeyLine))
	if err != nil {
		return err
	}

	dest := filepath.Join(dir, filepath.FromSlash(cleanRel))
	err = os.MkdirAll(filepath.Dir(dest), 0o750)
	if err != nil {
		return fmt.Errorf("creating signer dir: %w", err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(dest), ".signer-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()

	_, err = tmp.WriteString(signer.Raw + "\n")
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	err = tmp.Chmod(0o644)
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

	err = os.Rename(tmpPath, dest)
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	return nil
}

// RemoveSigner removes a single signer .pub file or named signer subdirectory under dir.
func RemoveSigner(dir string, relPath string) error {
	cleanRel := filepath.ToSlash(filepath.Clean(relPath))
	if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") || strings.HasPrefix(cleanRel, "/") {
		return fmt.Errorf("invalid signer path %q", relPath)
	}

	target := filepath.Join(dir, filepath.FromSlash(cleanRel))
	_, err := os.Stat(target)
	if errors.Is(err, os.ErrNotExist) && !strings.HasSuffix(cleanRel, ".pub") {
		target += ".pub"
		_, err = os.Stat(target)
	}
	if err != nil {
		return fmt.Errorf("removing signer %s: %w", relPath, err)
	}

	err = os.RemoveAll(target)
	if err != nil {
		return err
	}

	if strings.HasSuffix(target, ".pub") {
		revErr := os.Remove(target + ".revoked")
		if revErr != nil && !errors.Is(revErr, os.ErrNotExist) {
			return revErr
		}
	}

	return nil
}

// ReplaceSigners atomically syncs dir to contain exactly signers (including .pub.revoked sidecars).
func ReplaceSigners(dir string, signers []Signer) error {
	if len(signers) == 0 {
		return ErrNoSigners
	}

	err := os.RemoveAll(dir)
	if err != nil {
		return fmt.Errorf("clearing signers dir %s: %w", dir, err)
	}

	for _, s := range signers {
		err = WriteSigner(dir, s.Name, s.Raw)
		if err != nil {
			return err
		}
		if s.Revoked() {
			err = WriteRevocation(dir, s.Name, s.RevokedAt, s.RevokeReason)
			if err != nil {
				return err
			}
		}
	}

	return nil
}
