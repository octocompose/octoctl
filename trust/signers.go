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

	"golang.org/x/crypto/ssh"
)

// Signer represents one trusted SSH public key loaded from a .pub file under signers/.
type Signer struct {
	Name        string
	PublicKey   ssh.PublicKey
	Fingerprint string
	Raw         string
}

// SignersDir returns the per-repo trust directory octocompose/signers/<repo> under cwd.
func SignersDir(cwd string, repo string) string {
	return filepath.Join(cwd, "octocompose", "signers", filepath.FromSlash(repo))
}

// LoadSigners recursively reads all *.pub files under dir (returning empty if dir is absent).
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
	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || filepath.Ext(d.Name()) != ".pub" {
			return nil
		}

		data, err := root.ReadFile(rel)
		if err != nil {
			return fmt.Errorf("reading signer %s: %w", rel, err)
		}

		signer, err := ParseSigner(filepath.ToSlash(rel), data)
		if err != nil {
			return fmt.Errorf("parsing signer %s: %w", rel, err)
		}

		signers = append(signers, signer)
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(signers, func(i, j int) bool {
		return signers[i].Name < signers[j].Name
	})

	return signers, nil
}

// LoadSignersFromGitTree loads all signers/**/*.pub blobs from commit rev without checking out files.
func LoadSignersFromGitTree(ctx context.Context, repoDir string, rev string) ([]Signer, error) {
	out, err := runGit(ctx, repoDir, "ls-tree", "-r", "--name-only", rev, "--", "signers")
	if err != nil {
		return nil, fmt.Errorf("listing signers in %s: %w", rev, err)
	}

	var signers []Signer
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" || !strings.HasSuffix(line, ".pub") {
			continue
		}

		blob, err := runGit(ctx, repoDir, "cat-file", "blob", rev+":"+line)
		if err != nil {
			return nil, fmt.Errorf("reading %s at %s: %w", line, rev, err)
		}

		name := strings.TrimPrefix(line, "signers/")
		signer, err := ParseSigner(name, blob)
		if err != nil {
			return nil, fmt.Errorf("parsing %s at %s: %w", line, rev, err)
		}
		signers = append(signers, signer)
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
		PublicKey:   pubKey,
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

	return os.RemoveAll(target)
}

// ReplaceSigners atomically syncs dir to contain exactly signers.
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
	}

	return nil
}
