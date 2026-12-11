package secrets_test

import (
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/secrets"
)

func editDeploy(t *testing.T, ids ...*age.HybridIdentity) (string, []age.Recipient) {
	t.Helper()
	isolateAgeEnv(t)

	cwd := t.TempDir()
	recs := make([]age.Recipient, 0, len(ids))
	for i, id := range ids {
		recs = append(recs, id.Recipient())
		writePub(t, filepath.Join(cwd, "octocompose", "recipients", "key", string(rune('a'+i))+".pub"), id.Recipient().String())
	}
	return cwd, recs
}

func TestEditWrites0600AndDecryptsExactBytes(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	cwd, _ := editDeploy(t, id)

	value := []byte("hunter2")
	res, err := secrets.Edit(secrets.EditOptions{Cwd: cwd, RelPath: "octocompose/secrets/db_password.age"}, value)
	require.NoError(t, err)
	require.Equal(t, "octocompose/secrets/db_password.age", res.Path)
	require.Equal(t, "root", res.Scope)
	require.Equal(t, 1, res.RecipientCount)
	require.True(t, res.Created)
	require.False(t, res.DryRun)
	require.Equal(t, make([]byte, len("hunter2")), value, "Edit must wipe the plaintext buffer")

	path := filepath.Join(cwd, "octocompose", "secrets", "db_password.age")
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	plain, err := readAndDecrypt(t, path, id)
	require.NoError(t, err)
	require.Equal(t, "hunter2", string(plain))
}

func TestEditWhitespaceValueIsLegitimate(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	cwd, _ := editDeploy(t, id)

	_, err = secrets.Edit(secrets.EditOptions{Cwd: cwd, RelPath: "octocompose/secrets/sp.age"}, []byte("   "))
	require.NoError(t, err)

	_, err = secrets.Edit(secrets.EditOptions{Cwd: cwd, RelPath: "octocompose/secrets/empty.age"}, []byte{})
	require.ErrorIs(t, err, secrets.ErrEmptySecret)
}

func TestEditTargetScopeEncryptsForGlobalPlusTarget(t *testing.T) {
	globalID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	targetID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	otherID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd, _ := editDeploy(t, globalID)
	writePub(t, filepath.Join(cwd, "octocompose", "targets", "dev@incus", "recipients", "dev", "dev.pub"), targetID.Recipient().String())

	res, err := secrets.Edit(secrets.EditOptions{
		Cwd:     cwd,
		RelPath: "octocompose/targets/dev@incus/secrets/db.age",
	}, []byte("dev-secret"))
	require.NoError(t, err)
	require.Equal(t, "dev@incus", res.Scope)
	require.Equal(t, 2, res.RecipientCount)

	path := filepath.Join(cwd, "octocompose", "targets", "dev@incus", "secrets", "db.age")
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	plain, err := readAndDecrypt(t, path, globalID, targetID)
	require.NoError(t, err)
	require.Equal(t, "dev-secret", string(plain))

	_, err = readAndDecrypt(t, path, otherID)
	require.Error(t, err, "a removed/non-holding identity must not decrypt")
}

func TestEditExistingReencryptsForCurrentRecipients(t *testing.T) {
	oldID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	newID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd, _ := editDeploy(t, oldID)
	path := filepath.Join(cwd, "octocompose", "secrets", "tok.age")
	require.NoError(t, secrets.WriteEncryptedSecret(path, []byte("rotate-me"), []age.Recipient{oldID.Recipient()}))

	// Rotate the repo recipient to the new key.
	require.NoError(t, os.RemoveAll(filepath.Join(cwd, "octocompose", "recipients")))
	writePub(t, filepath.Join(cwd, "octocompose", "recipients", "key", "new.pub"), newID.Recipient().String())

	res, err := secrets.Edit(secrets.EditOptions{Cwd: cwd, RelPath: "octocompose/secrets/tok.age"}, []byte("rotate-me"))
	require.NoError(t, err)
	require.False(t, res.Created)
	require.Equal(t, 1, res.RecipientCount)

	plain, err := readAndDecrypt(t, path, newID)
	require.NoError(t, err)
	require.Equal(t, "rotate-me", string(plain))
	_, err = readAndDecrypt(t, path, oldID)
	require.Error(t, err, "old key must fail after re-encryption")
}

func TestEditRefusesAmbiguousPlaintextSibling(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	cwd, _ := editDeploy(t, id)

	writeKey(t, filepath.Join(cwd, "octocompose", "secrets", "tok"), "plaintext-secret")
	_, err = secrets.Edit(secrets.EditOptions{Cwd: cwd, RelPath: "octocompose/secrets/tok.age"}, []byte("x"))
	require.ErrorIs(t, err, secrets.ErrAmbiguousSecret)
	require.NoFileExists(t, filepath.Join(cwd, "octocompose", "secrets", "tok.age"))
}

func TestEditRejectsEscapesProtectedDirsAndSymlinks(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	cwd, _ := editDeploy(t, id)

	for _, rel := range []string{"../escape.age", "builds/x.age", ".git/x.age", "octocompose/secrets/../../../x.age"} {
		_, err = secrets.Edit(secrets.EditOptions{Cwd: cwd, RelPath: rel}, []byte("x"))
		require.Error(t, err, rel)
		require.NotErrorIs(t, err, secrets.ErrEmptySecret, rel)
	}

	// Symlinked component is refused even when the target exists.
	outside := t.TempDir()
	writeKey(t, filepath.Join(outside, "real.age"), "x")
	require.NoError(t, os.Symlink(outside, filepath.Join(cwd, "linked")))
	_, err = secrets.Edit(secrets.EditOptions{Cwd: cwd, RelPath: "linked/real.age"}, []byte("x"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "symlink")
}

func TestEditNoRecipients(t *testing.T) {
	isolateAgeEnv(t)
	cwd := t.TempDir()
	_, err := secrets.Edit(secrets.EditOptions{Cwd: cwd, RelPath: "octocompose/secrets/x.age"}, []byte("x"))
	require.ErrorIs(t, err, secrets.ErrNoRecipients)
}

func TestEditVerify(t *testing.T) {
	holding, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	nonHolding, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	cwd, _ := editDeploy(t, holding)

	path := filepath.Join(cwd, "octocompose", "secrets", "v.age")

	_, err = secrets.Edit(secrets.EditOptions{
		Cwd:              cwd,
		RelPath:          "octocompose/secrets/v.age",
		VerifyIdentities: []age.Identity{nonHolding},
	}, []byte("secret"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "verifying")
	require.NoFileExists(t, path, "failed verify must leave the tree untouched")

	res, err := secrets.Edit(secrets.EditOptions{
		Cwd:              cwd,
		RelPath:          "octocompose/secrets/v.age",
		VerifyIdentities: []age.Identity{holding},
	}, []byte("secret"))
	require.NoError(t, err)
	require.True(t, res.Created)
	plain, err := readAndDecrypt(t, path, holding)
	require.NoError(t, err)
	require.Equal(t, "secret", string(plain))
}

func TestEditDryRunLeavesTreeByteIdentical(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	cwd, _ := editDeploy(t, id)

	before := map[string][]byte{}
	err = filepath.Walk(cwd, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			data, readErr := os.ReadFile(p)
			require.NoError(t, readErr)
			before[p] = data
		}
		return err
	})
	require.NoError(t, err)

	res, err := secrets.Edit(secrets.EditOptions{Cwd: cwd, RelPath: "octocompose/secrets/dry.age", DryRun: true}, []byte("dry"))
	require.NoError(t, err)
	require.True(t, res.DryRun)
	require.True(t, res.Created)
	require.NoFileExists(t, filepath.Join(cwd, "octocompose", "secrets", "dry.age"))

	err = filepath.Walk(cwd, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			data, readErr := os.ReadFile(p)
			require.NoError(t, readErr)
			require.Equal(t, before[p], data, p)
		}
		return err
	})
	require.NoError(t, err)
}

func TestResolveStrictNeverFallsBackToGlobal(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	isolateAgeEnv(t)
	cwd := t.TempDir()

	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "secrets"), 0o750))
	require.NoError(t, secrets.WriteEncryptedSecret(filepath.Join(cwd, "octocompose", "secrets", "db.age"), []byte("global"), []age.Recipient{id.Recipient()}))

	// No target: global file resolves.
	res, err := secrets.ResolveStrict(cwd, "", "octocompose/secrets/db")
	require.NoError(t, err)
	require.True(t, res.Encrypted)

	// Target given but no target file: ErrNotFound, no global fallback.
	_, err = secrets.ResolveStrict(cwd, "dev@incus", "octocompose/secrets/db")
	require.ErrorIs(t, err, secrets.ErrNotFound)

	// Target file exists: strict resolves it.
	targetPath := filepath.Join(cwd, "octocompose", "targets", "dev@incus", "secrets", "db.age")
	require.NoError(t, secrets.WriteEncryptedSecret(targetPath, []byte("dev"), []age.Recipient{id.Recipient()}))
	res, err = secrets.ResolveStrict(cwd, "dev@incus", "octocompose/secrets/db")
	require.NoError(t, err)
	require.Equal(t, targetPath, res.Path)

	// Non-octocompose/secrets/ file paths have no target override and resolve globally.
	_, err = secrets.ResolveStrict(cwd, "dev@incus", "certs/tls.pem")
	require.ErrorIs(t, err, secrets.ErrNotFound)
}

func TestEncryptPlaintextMovesToAge(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	cwd, _ := editDeploy(t, id)

	plainPath := filepath.Join(cwd, "octocompose", "secrets", "tok")
	require.NoError(t, os.MkdirAll(filepath.Dir(plainPath), 0o750))
	require.NoError(t, os.WriteFile(plainPath, []byte("plain-value-123"), 0o600))

	res, err := secrets.EncryptPlaintext(secrets.EncryptOptions{
		Cwd:              cwd,
		RelPath:          "octocompose/secrets/tok.age",
		PlaintextRelPath: "octocompose/secrets/tok",
		Identities:       []age.Identity{id},
	})
	require.NoError(t, err)
	require.Equal(t, "octocompose/secrets/tok.age", res.Path)
	require.Equal(t, "root", res.Scope)
	require.True(t, res.Created, "the .age file did not exist before the move")
	require.NoFileExists(t, plainPath, "plaintext must be removed after verified encryption")

	agePath := filepath.Join(cwd, "octocompose", "secrets", "tok.age")
	info, err := os.Stat(agePath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	plain, err := readAndDecrypt(t, agePath, id)
	require.NoError(t, err)
	require.Equal(t, "plain-value-123", string(plain))
}

func TestEncryptPlaintextRequiresVerifyIdentity(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	cwd, _ := editDeploy(t, id)

	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "secrets"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "secrets", "tok"), []byte("v"), 0o600))

	_, err = secrets.EncryptPlaintext(secrets.EncryptOptions{
		Cwd:              cwd,
		RelPath:          "octocompose/secrets/tok.age",
		PlaintextRelPath: "octocompose/secrets/tok",
	})
	require.ErrorIs(t, err, secrets.ErrNoIdentities)
	require.FileExists(t, filepath.Join(cwd, "octocompose", "secrets", "tok"))
	require.NoFileExists(t, filepath.Join(cwd, "octocompose", "secrets", "tok.age"))
}

func TestEncryptPlaintextVerifyFailureLeavesBothUntouched(t *testing.T) {
	holding, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	nonHolding, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	cwd, _ := editDeploy(t, holding)

	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "secrets"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "secrets", "tok"), []byte("v"), 0o600))

	_, err = secrets.EncryptPlaintext(secrets.EncryptOptions{
		Cwd:              cwd,
		RelPath:          "octocompose/secrets/tok.age",
		PlaintextRelPath: "octocompose/secrets/tok",
		Identities:       []age.Identity{nonHolding},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "verifying")
	require.FileExists(t, filepath.Join(cwd, "octocompose", "secrets", "tok"), "plaintext must survive a failed verify")
	require.NoFileExists(t, filepath.Join(cwd, "octocompose", "secrets", "tok.age"), ".age must not be written when verify fails")
}

func TestEncryptPlaintextDryRunAndMismatch(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	cwd, _ := editDeploy(t, id)

	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "secrets"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "secrets", "tok"), []byte("v"), 0o600))

	res, err := secrets.EncryptPlaintext(secrets.EncryptOptions{
		Cwd:              cwd,
		RelPath:          "octocompose/secrets/tok.age",
		PlaintextRelPath: "octocompose/secrets/tok",
		Identities:       []age.Identity{id},
		DryRun:           true,
	})
	require.NoError(t, err)
	require.True(t, res.DryRun)
	require.FileExists(t, filepath.Join(cwd, "octocompose", "secrets", "tok"))
	require.NoFileExists(t, filepath.Join(cwd, "octocompose", "secrets", "tok.age"))

	_, err = secrets.EncryptPlaintext(secrets.EncryptOptions{
		Cwd:              cwd,
		RelPath:          "octocompose/secrets/other.age",
		PlaintextRelPath: "octocompose/secrets/tok",
		Identities:       []age.Identity{id},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "does not match")

	require.NoError(t, os.WriteFile(filepath.Join(cwd, "octocompose", "secrets", "empty"), []byte{}, 0o600))
	_, err = secrets.EncryptPlaintext(secrets.EncryptOptions{
		Cwd:              cwd,
		RelPath:          "octocompose/secrets/empty.age",
		PlaintextRelPath: "octocompose/secrets/empty",
		Identities:       []age.Identity{id},
	})
	require.ErrorIs(t, err, secrets.ErrEmptySecret)
}
