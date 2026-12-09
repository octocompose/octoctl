package trust

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

var (
	// ErrUnsignedCommit reports a Git commit without an SSH signature.
	ErrUnsignedCommit = errors.New("commit is not SSH-signed")
	// ErrInvalidSignature reports a malformed or cryptographically invalid SSH signature.
	ErrInvalidSignature = errors.New("invalid SSH signature")
	// ErrUntrustedSigner reports a valid SSH signature whose key is not in the trusted signers set.
	ErrUntrustedSigner = errors.New("untrusted chart signer")
	// ErrNoSigners reports an empty signers directory or trust store.
	ErrNoSigners = errors.New("no trusted signers found")
	// ErrEmptyRepo reports a repository with no refs or no commits.
	ErrEmptyRepo = errors.New("empty chart repository")
	// ErrRevokedSigner reports a commit signed by a revoked SSH key.
	ErrRevokedSigner = errors.New("chart signer key is revoked")
	// ErrInvalidRevocation reports a malformed, orphaned, or non-monotonic revocation.
	ErrInvalidRevocation = errors.New("invalid signer revocation")
	// ErrHistoryRewritten reports a non-fast-forward history rewrite in a chart repository.
	ErrHistoryRewritten = errors.New("chart repository history is not fast-forward")
)

// VerifiedCommit describes the signer of a verified Git commit.
type VerifiedCommit struct {
	CommitterTime time.Time
	Fingerprint   string
	SignerName    string
}

type sshSigBlob struct {
	Version       uint32
	PublicKey     []byte
	Namespace     string
	Reserved      string
	HashAlgorithm string
	Signature     []byte
}

type sshSigSignedData struct {
	Namespace     string
	Reserved      string
	HashAlgorithm string
	Hash          []byte
}

// VerifyCommit verifies that commit rev in repoDir has a valid SSH signature from one of trusted. modPrefix is the repo's module-root prefix ("" or "octo"/".octo").
func VerifyCommit(ctx context.Context, repoDir string, rev string, trusted []Signer, modPrefix string) (VerifiedCommit, error) {
	return verifyCommit(ctx, repoDir, rev, trusted, false, modPrefix)
}

func verifyActiveCommit(ctx context.Context, repoDir string, rev string, trusted []Signer, modPrefix string) (VerifiedCommit, error) {
	return verifyCommit(ctx, repoDir, rev, trusted, true, modPrefix)
}

func verifyCommit(ctx context.Context, repoDir string, rev string, trusted []Signer, requireActive bool, modPrefix string) (VerifiedCommit, error) {
	if len(trusted) == 0 {
		return VerifiedCommit{}, ErrNoSigners
	}

	raw, err := runGit(ctx, repoDir, "cat-file", "commit", rev)
	if err != nil {
		return VerifiedCommit{}, fmt.Errorf("reading commit %s: %w", rev, err)
	}

	pubKey, committerTime, err := verifyRawCommitSignature(raw)
	if err != nil {
		return VerifiedCommit{}, fmt.Errorf("commit %s: %w", rev, err)
	}

	fp := ssh.FingerprintSHA256(pubKey)
	matchedName := ""
	var revokedAt time.Time
	for _, s := range trusted {
		if s.Fingerprint != fp {
			continue
		}
		if matchedName == "" {
			matchedName = s.Name
		}
		if s.Revoked() && (revokedAt.IsZero() || s.RevokedAt.Before(revokedAt)) {
			revokedAt = s.RevokedAt
		}
	}
	if matchedName == "" {
		return VerifiedCommit{}, fmt.Errorf("%w: commit %s signed by %s", ErrUntrustedSigner, rev, fp)
	}

	if requireActive && !revokedAt.IsZero() {
		return VerifiedCommit{}, fmt.Errorf("%w: commit %s signed by revoked key %s", ErrRevokedSigner, rev, fp)
	}

	// Rule 1 (anti-backdating): if fp is revoked in rev's own signers/ tree, reject unconditionally.
	treeSigners, err := LoadSignersFromGitTree(ctx, repoDir, rev, modPrefix)
	if err != nil {
		return VerifiedCommit{}, err
	}
	for _, s := range treeSigners {
		if s.Fingerprint == fp && s.Revoked() {
			return VerifiedCommit{}, fmt.Errorf("%w: commit %s signed by %s which is revoked in its own tree", ErrRevokedSigner, rev, fp)
		}
	}

	// Rule 2 (historical cutoff): reject commits after the key's revocation cutoff.
	if !revokedAt.IsZero() && committerTime.After(revokedAt) {
		return VerifiedCommit{}, fmt.Errorf("%w: commit %s signed by %s at %s after cutoff %s",
			ErrRevokedSigner, rev, fp, committerTime.Format(time.RFC3339), revokedAt.Format(time.RFC3339))
	}

	return VerifiedCommit{
		CommitterTime: committerTime,
		Fingerprint:   fp,
		SignerName:    matchedName,
	}, nil
}

// InspectCommitSignature cryptographically verifies rev's SSH signature without checking a trust store.
func InspectCommitSignature(ctx context.Context, repoDir string, rev string) (VerifiedCommit, error) {
	raw, err := runGit(ctx, repoDir, "cat-file", "commit", rev)
	if err != nil {
		return VerifiedCommit{}, fmt.Errorf("reading commit %s: %w", rev, err)
	}

	pubKey, committerTime, err := verifyRawCommitSignature(raw)
	if err != nil {
		return VerifiedCommit{}, fmt.Errorf("commit %s: %w", rev, err)
	}

	return VerifiedCommit{
		CommitterTime: committerTime,
		Fingerprint:   ssh.FingerprintSHA256(pubKey),
	}, nil
}

func verifyRawCommitSignature(raw []byte) (ssh.PublicKey, time.Time, error) {
	committerTime, err := parseCommitterTime(raw)
	if err != nil {
		return nil, time.Time{}, err
	}

	payload, armoredSig, err := splitCommitSignature(raw)
	if err != nil {
		return nil, time.Time{}, err
	}

	sigBytes, err := decodeArmoredSSHSig(armoredSig)
	if err != nil {
		return nil, time.Time{}, err
	}

	const magic = "SSHSIG"
	if len(sigBytes) < len(magic) || string(sigBytes[:len(magic)]) != magic {
		return nil, time.Time{}, fmt.Errorf("%w: missing SSHSIG magic preamble", ErrInvalidSignature)
	}

	var blob sshSigBlob
	err = ssh.Unmarshal(sigBytes[len(magic):], &blob)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%w: unmarshaling SSHSIG blob: %w", ErrInvalidSignature, err)
	}
	if blob.Version != 1 {
		return nil, time.Time{}, fmt.Errorf("%w: unsupported SSHSIG version %d", ErrInvalidSignature, blob.Version)
	}
	if blob.Namespace != "git" {
		return nil, time.Time{}, fmt.Errorf("%w: unexpected SSHSIG namespace %q", ErrInvalidSignature, blob.Namespace)
	}

	pubKey, err := ssh.ParsePublicKey(blob.PublicKey)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%w: parsing signing public key: %w", ErrInvalidSignature, err)
	}

	var sig ssh.Signature
	err = ssh.Unmarshal(blob.Signature, &sig)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%w: unmarshaling signature: %w", ErrInvalidSignature, err)
	}

	var digest []byte
	switch blob.HashAlgorithm {
	case "sha256":
		sum := sha256.Sum256(payload)
		digest = sum[:]
	case "sha512":
		sum := sha512.Sum512(payload)
		digest = sum[:]
	default:
		return nil, time.Time{}, fmt.Errorf("%w: unsupported hash algorithm %q", ErrInvalidSignature, blob.HashAlgorithm)
	}

	signed := append([]byte(magic), ssh.Marshal(sshSigSignedData{
		Namespace:     blob.Namespace,
		Reserved:      blob.Reserved,
		HashAlgorithm: blob.HashAlgorithm,
		Hash:          digest,
	})...)

	err = pubKey.Verify(signed, &sig)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%w: signature verification failed: %w", ErrInvalidSignature, err)
	}

	return pubKey, committerTime, nil
}

func parseCommitterTime(raw []byte) (time.Time, error) {
	headerBytes, _, _ := bytes.Cut(raw, []byte("\n\n"))
	for _, line := range strings.Split(string(headerBytes), "\n") {
		if !strings.HasPrefix(line, "committer ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			return time.Time{}, fmt.Errorf("%w: malformed committer header", ErrInvalidSignature)
		}
		unixSec, err := strconv.ParseInt(fields[len(fields)-2], 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("%w: parsing committer timestamp: %w", ErrInvalidSignature, err)
		}
		return time.Unix(unixSec, 0).UTC(), nil
	}

	return time.Time{}, fmt.Errorf("%w: missing committer header", ErrInvalidSignature)
}

func splitCommitSignature(raw []byte) ([]byte, string, error) {
	headerBytes, bodyBytes, hasBody := bytes.Cut(raw, []byte("\n\n"))
	lines := strings.Split(string(headerBytes), "\n")

	var payloadLines []string
	var sigLines []string
	inSig := false
	foundSig := false

	for _, line := range lines {
		if inSig {
			if strings.HasPrefix(line, " ") {
				sigLines = append(sigLines, line[1:])
				continue
			}
			inSig = false
		}

		if strings.HasPrefix(line, "gpgsig ") {
			inSig = true
			foundSig = true
			sigLines = append(sigLines, strings.TrimPrefix(line, "gpgsig "))
			continue
		}

		payloadLines = append(payloadLines, line)
	}

	if !foundSig {
		return nil, "", ErrUnsignedCommit
	}

	var payload bytes.Buffer
	payload.WriteString(strings.Join(payloadLines, "\n"))
	if hasBody {
		payload.WriteString("\n\n")
		payload.Write(bodyBytes)
	}

	return payload.Bytes(), strings.Join(sigLines, "\n"), nil
}

func decodeArmoredSSHSig(armored string) ([]byte, error) {
	const beginHeader = "-----BEGIN SSH SIGNATURE-----"
	const endHeader = "-----END SSH SIGNATURE-----"

	lines := strings.Split(strings.TrimSpace(armored), "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != beginHeader || strings.TrimSpace(lines[len(lines)-1]) != endHeader {
		return nil, fmt.Errorf("%w: signature is not an SSH SIGNATURE armor block", ErrInvalidSignature)
	}

	var b64 strings.Builder
	for _, line := range lines[1 : len(lines)-1] {
		b64.WriteString(strings.TrimSpace(line))
	}

	decoded, err := base64.StdEncoding.DecodeString(b64.String())
	if err != nil {
		return nil, fmt.Errorf("%w: decoding base64 signature: %w", ErrInvalidSignature, err)
	}

	return decoded, nil
}

func runGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // executes git CLI
	cmd.Dir = dir

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		// Deliberately drop *exec.ExitError so git failures exit octoctl with 1
		// instead of leaking git's exit code (engine pass-through keeps its own).
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
		}
		errStr := err.Error()
		return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), errStr)
	}

	return stdout.Bytes(), nil
}
