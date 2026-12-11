package secrets_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/octocompose/octoctl/internal/secrets"
)

func isolateAgeEnv(t *testing.T) string {
	t.Helper()

	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY", "")
	t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "")
	return cfgHome
}

func writePub(t *testing.T, path string, pub string) {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(pub+"\n"), 0o644))
}

func writeKey(t *testing.T, path string, key string) {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(key+"\n"), 0o600))
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return data
}

func readAndDecrypt(t *testing.T, path string, ids ...age.Identity) ([]byte, error) {
	t.Helper()

	return secrets.Decrypt(mustReadFile(t, path), ids)
}

func genSSHTestKey(t *testing.T) (age.Recipient, age.Identity, string, string) {
	t.Helper()

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	sshPub, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	pubLine := string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(sshPub)))

	rec, err := agessh.ParseRecipient(pubLine) //nolint:staticcheck // testing SSH key interoperability
	require.NoError(t, err)

	pemBlock, err := ssh.MarshalPrivateKey(priv, "")
	require.NoError(t, err)
	privPEM := string(pem.EncodeToMemory(pemBlock))

	id, err := agessh.ParseIdentity([]byte(privPEM))
	require.NoError(t, err)

	return rec, id, pubLine, privPEM
}

func TestRekeyBasicRotationAndPayloadEdgeCases(t *testing.T) {
	isolateAgeEnv(t)

	idA, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	idB, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd := t.TempDir()

	// Payloads: empty, multiline with trailing newline, binary 0x00..0xff, large 256 KiB.
	binaryBuf := make([]byte, 256)
	for i := range binaryBuf {
		binaryBuf[i] = byte(i)
	}
	largeBuf := bytes.Repeat([]byte("0123456789abcdef"), 16*1024)

	payloads := map[string][]byte{
		"octocompose/secrets/empty.age":     []byte(""),
		"octocompose/secrets/multiline.age": []byte("line1\nline2\n"),
		"octocompose/secrets/binary.age":    binaryBuf,
		"octocompose/secrets/large.age":     largeBuf,
	}

	for rel, plain := range payloads {
		p := filepath.Join(cwd, filepath.FromSlash(rel))
		require.NoError(t, secrets.WriteEncryptedSecret(p, plain, []age.Recipient{idA.Recipient()}))
	}

	// Switch repo recipient from key A to key B.
	writePub(t, filepath.Join(cwd, "octocompose", "recipients", "ops", "keyB.pub"), idB.Recipient().String())

	oldKeyFile := filepath.Join(t.TempDir(), "old.key")
	writeKey(t, oldKeyFile, idA.String())

	res, err := secrets.Rekey(secrets.RekeyOptions{
		Cwd:             cwd,
		IdentityOptions: secrets.IdentityOptions{InlineKey: idB.String()},
		ExtraIdentities: []string{oldKeyFile},
		Verify:          true,
	})
	require.NoError(t, err)
	require.False(t, res.DryRun)
	require.Len(t, res.Files, len(payloads))

	for rel, want := range payloads {
		p := filepath.Join(cwd, filepath.FromSlash(rel))

		// New key B decrypts exact original bytes.
		got, decErr := readAndDecrypt(t, p, idB)
		require.NoError(t, decErr)
		require.Equal(t, want, got)

		// Old key A can no longer decrypt.
		_, decErr = readAndDecrypt(t, p, idA)
		require.Error(t, decErr)

		// File mode is 0600.
		info, statErr := os.Stat(p)
		require.NoError(t, statErr)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	// No leftover temp files.
	entries, err := os.ReadDir(filepath.Join(cwd, "octocompose", "secrets"))
	require.NoError(t, err)
	require.Len(t, entries, len(payloads))
}

func TestRekeyKeyTypeMigrations(t *testing.T) {
	isolateAgeEnv(t)

	t.Run("legacy X25519 to post-quantum hybrid", func(t *testing.T) {
		legacyID, err := age.GenerateX25519Identity() //nolint:staticcheck // testing legacy X25519 migration
		require.NoError(t, err)
		pqID, err := age.GenerateHybridIdentity()
		require.NoError(t, err)

		cwd := t.TempDir()
		secPath := filepath.Join(cwd, "octocompose", "secrets", "db.age")
		require.NoError(t, secrets.WriteEncryptedSecret(secPath, []byte("pg-pass"), []age.Recipient{legacyID.Recipient()}))
		writePub(t, filepath.Join(cwd, "octocompose", "recipients", "ops", "pq.pub"), pqID.Recipient().String())

		oldKey := filepath.Join(t.TempDir(), "legacy.key")
		writeKey(t, oldKey, legacyID.String())

		res, err := secrets.Rekey(secrets.RekeyOptions{
			Cwd:             cwd,
			IdentityOptions: secrets.IdentityOptions{InlineKey: pqID.String()},
			ExtraIdentities: []string{oldKey},
			Verify:          true,
		})
		require.NoError(t, err)
		require.Len(t, res.Files, 1)

		got, err := readAndDecrypt(t, secPath, pqID)
		require.NoError(t, err)
		require.Equal(t, []byte("pg-pass"), got)

		_, err = readAndDecrypt(t, secPath, legacyID)
		require.Error(t, err)
	})

	t.Run("SSH ed25519 to age and back to SSH", func(t *testing.T) {
		sshRec, sshID, sshPubLine, sshPrivPEM := genSSHTestKey(t)
		pqID, err := age.GenerateHybridIdentity()
		require.NoError(t, err)

		cwd := t.TempDir()
		secPath := filepath.Join(cwd, "octocompose", "secrets", "api.age")
		require.NoError(t, secrets.WriteEncryptedSecret(secPath, []byte("api-token"), []age.Recipient{sshRec}))

		sshKeyFile := filepath.Join(t.TempDir(), "id_ed25519")
		writeKey(t, sshKeyFile, sshPrivPEM)

		// SSH -> age PQ.
		pqPubPath := filepath.Join(cwd, "octocompose", "recipients", "ops", "pq.pub")
		writePub(t, pqPubPath, pqID.Recipient().String())

		_, err = secrets.Rekey(secrets.RekeyOptions{
			Cwd:             cwd,
			IdentityOptions: secrets.IdentityOptions{InlineKey: pqID.String()},
			ExtraIdentities: []string{sshKeyFile},
			Verify:          true,
		})
		require.NoError(t, err)

		got, err := readAndDecrypt(t, secPath, pqID)
		require.NoError(t, err)
		require.Equal(t, []byte("api-token"), got)
		_, err = readAndDecrypt(t, secPath, sshID)
		require.Error(t, err)

		// age PQ -> SSH.
		require.NoError(t, os.Remove(pqPubPath))
		writePub(t, filepath.Join(cwd, "octocompose", "recipients", "ops", "ssh.pub"), sshPubLine)

		pqKeyFile := filepath.Join(t.TempDir(), "pq.key")
		writeKey(t, pqKeyFile, pqID.String())

		_, err = secrets.Rekey(secrets.RekeyOptions{
			Cwd:             cwd,
			IdentityOptions: secrets.IdentityOptions{SSHKeyFiles: []string{sshKeyFile}},
			ExtraIdentities: []string{pqKeyFile},
			Verify:          true,
		})
		require.NoError(t, err)

		got, err = readAndDecrypt(t, secPath, sshID)
		require.NoError(t, err)
		require.Equal(t, []byte("api-token"), got)
		_, err = readAndDecrypt(t, secPath, pqID)
		require.Error(t, err)
	})

	t.Run("mixed post-quantum and classic recipients fail preflight", func(t *testing.T) {
		legacyID, err := age.GenerateX25519Identity() //nolint:staticcheck // testing legacy X25519 migration
		require.NoError(t, err)
		pqID, err := age.GenerateHybridIdentity()
		require.NoError(t, err)

		cwd := t.TempDir()
		secPath := filepath.Join(cwd, "octocompose", "secrets", "db.age")
		require.NoError(t, secrets.WriteEncryptedSecret(secPath, []byte("pg-pass"), []age.Recipient{legacyID.Recipient()}))
		writePub(t, filepath.Join(cwd, "octocompose", "recipients", "ops", "pq.pub"), pqID.Recipient().String())
		writePub(t, filepath.Join(cwd, "octocompose", "recipients", "ops", "classic.pub"), legacyID.Recipient().String())

		res, err := secrets.Rekey(secrets.RekeyOptions{
			Cwd:             cwd,
			IdentityOptions: secrets.IdentityOptions{InlineKey: legacyID.String()},
		})
		require.ErrorIs(t, err, secrets.ErrMixedRecipients)
		require.Contains(t, err.Error(), "ops/pq.pub")
		require.Contains(t, err.Error(), "ops/classic.pub")
		require.Contains(t, err.Error(), "rotate the classic recipients to post-quantum or remove them")
		require.Empty(t, res.Files)

		// Nothing was written: the original file still decrypts with the classic identity.
		got, err := readAndDecrypt(t, secPath, legacyID)
		require.NoError(t, err)
		require.Equal(t, []byte("pg-pass"), got)
	})
}

func TestRekeyMultiRecipientAddAndRevoke(t *testing.T) {
	isolateAgeEnv(t)

	ops1, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	ops2, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	alice, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd := t.TempDir()
	secPath := filepath.Join(cwd, "octocompose", "secrets", "master.age")
	require.NoError(t, secrets.WriteEncryptedSecret(secPath, []byte("master-secret"), []age.Recipient{ops1.Recipient()}))

	// Add ops2 and alice.
	writePub(t, filepath.Join(cwd, "octocompose", "recipients", "ops", "ops1.pub"), ops1.Recipient().String())
	writePub(t, filepath.Join(cwd, "octocompose", "recipients", "ops", "ops2.pub"), ops2.Recipient().String())
	alicePub := filepath.Join(cwd, "octocompose", "recipients", "alice", "key1.pub")
	writePub(t, alicePub, alice.Recipient().String())

	res, err := secrets.Rekey(secrets.RekeyOptions{
		Cwd:             cwd,
		IdentityOptions: secrets.IdentityOptions{InlineKey: ops1.String()},
		Verify:          true,
	})
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	require.Equal(t, 3, res.Files[0].RecipientCount)

	for _, id := range []age.Identity{ops1, ops2, alice} {
		got, decErr := readAndDecrypt(t, secPath, id)
		require.NoError(t, decErr)
		require.Equal(t, []byte("master-secret"), got)
	}

	// Revoke alice and rekey.
	require.NoError(t, os.Remove(alicePub))
	res, err = secrets.Rekey(secrets.RekeyOptions{
		Cwd:             cwd,
		IdentityOptions: secrets.IdentityOptions{InlineKey: ops2.String()},
		Verify:          true,
	})
	require.NoError(t, err)
	require.Equal(t, 2, res.Files[0].RecipientCount)

	for _, id := range []age.Identity{ops1, ops2} {
		got, decErr := readAndDecrypt(t, secPath, id)
		require.NoError(t, decErr)
		require.Equal(t, []byte("master-secret"), got)
	}
	_, err = readAndDecrypt(t, secPath, alice)
	require.Error(t, err)
}

func TestRekeyMultiTargetScopeIsolation(t *testing.T) {
	isolateAgeEnv(t)

	oldKey, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	opsKey, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	devKey, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	prodKey, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd := t.TempDir()
	sharedPath := filepath.Join(cwd, "octocompose", "secrets", "shared.age")
	nestedPath := filepath.Join(cwd, "octocompose", "secrets", "tls", "cert.age")
	devPath := filepath.Join(cwd, "octocompose", "targets", "dev@incus", "secrets", "db.age")
	prodPath := filepath.Join(cwd, "octocompose", "targets", "prod@incus", "secrets", "db.age")

	require.NoError(t, secrets.WriteEncryptedSecret(sharedPath, []byte("shared-val"), []age.Recipient{oldKey.Recipient()}))
	require.NoError(t, secrets.WriteEncryptedSecret(nestedPath, []byte("tls-val"), []age.Recipient{oldKey.Recipient()}))
	require.NoError(t, secrets.WriteEncryptedSecret(devPath, []byte("dev-db"), []age.Recipient{oldKey.Recipient()}))
	require.NoError(t, secrets.WriteEncryptedSecret(prodPath, []byte("prod-db"), []age.Recipient{oldKey.Recipient()}))

	writePub(t, filepath.Join(cwd, "octocompose", "recipients", "ops", "ops.pub"), opsKey.Recipient().String())
	writePub(t, filepath.Join(cwd, "octocompose", "targets", "dev@incus", "recipients", "dev", "dev.pub"), devKey.Recipient().String())
	writePub(t, filepath.Join(cwd, "octocompose", "targets", "prod@incus", "recipients", "prod", "prod.pub"), prodKey.Recipient().String())

	res, err := secrets.Rekey(secrets.RekeyOptions{
		Cwd:             cwd,
		IdentityOptions: secrets.IdentityOptions{InlineKey: oldKey.String()},
	})
	require.NoError(t, err)
	require.Len(t, res.Files, 4)

	byPath := make(map[string]secrets.RekeyEntry, len(res.Files))
	for _, f := range res.Files {
		byPath[f.Path] = f
	}
	require.Equal(t, secrets.RekeyEntry{Path: "octocompose/secrets/shared.age", Scope: "root", RecipientCount: 1}, byPath["octocompose/secrets/shared.age"])
	require.Equal(t, secrets.RekeyEntry{Path: "octocompose/secrets/tls/cert.age", Scope: "root", RecipientCount: 1}, byPath["octocompose/secrets/tls/cert.age"])
	require.Equal(t, secrets.RekeyEntry{Path: "octocompose/targets/dev@incus/secrets/db.age", Scope: "dev@incus", RecipientCount: 2}, byPath["octocompose/targets/dev@incus/secrets/db.age"])
	require.Equal(t, secrets.RekeyEntry{Path: "octocompose/targets/prod@incus/secrets/db.age", Scope: "prod@incus", RecipientCount: 2}, byPath["octocompose/targets/prod@incus/secrets/db.age"])

	// Root secrets: ops ONLY (neither dev nor prod can decrypt).
	for _, p := range []string{sharedPath, nestedPath} {
		_, decErr := readAndDecrypt(t, p, opsKey)
		require.NoError(t, decErr)
		_, decErr = readAndDecrypt(t, p, devKey)
		require.Error(t, decErr)
		_, decErr = readAndDecrypt(t, p, prodKey)
		require.Error(t, decErr)
	}

	// dev@incus secret: ops + dev (not prod).
	got, err := readAndDecrypt(t, devPath, opsKey)
	require.NoError(t, err)
	require.Equal(t, []byte("dev-db"), got)
	got, err = readAndDecrypt(t, devPath, devKey)
	require.NoError(t, err)
	require.Equal(t, []byte("dev-db"), got)
	_, err = readAndDecrypt(t, devPath, prodKey)
	require.Error(t, err)

	// prod@incus secret: ops + prod (not dev).
	got, err = readAndDecrypt(t, prodPath, opsKey)
	require.NoError(t, err)
	require.Equal(t, []byte("prod-db"), got)
	got, err = readAndDecrypt(t, prodPath, prodKey)
	require.NoError(t, err)
	require.Equal(t, []byte("prod-db"), got)
	_, err = readAndDecrypt(t, prodPath, devKey)
	require.Error(t, err)
}

func TestRekeyScopeFiltersDryRunAndExplicitPaths(t *testing.T) {
	isolateAgeEnv(t)

	idA, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	idB, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	devID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd := t.TempDir()
	rootPath := filepath.Join(cwd, "octocompose", "secrets", "root.age")
	devPath := filepath.Join(cwd, "octocompose", "targets", "dev@incus", "secrets", "dev.age")
	prodPath := filepath.Join(cwd, "octocompose", "targets", "prod@incus", "secrets", "prod.age")
	plainPath := filepath.Join(cwd, "octocompose", "secrets", "readme.txt")
	buildSecret := filepath.Join(cwd, "builds", "dev@incus", "app", "secrets", "ignored.age")

	require.NoError(t, secrets.WriteEncryptedSecret(rootPath, []byte("root"), []age.Recipient{idA.Recipient()}))
	require.NoError(t, secrets.WriteEncryptedSecret(devPath, []byte("dev"), []age.Recipient{idA.Recipient()}))
	require.NoError(t, secrets.WriteEncryptedSecret(prodPath, []byte("prod"), []age.Recipient{idA.Recipient()}))
	require.NoError(t, os.WriteFile(plainPath, []byte("plain-not-age"), 0o600))
	require.NoError(t, secrets.WriteEncryptedSecret(buildSecret, []byte("build"), []age.Recipient{idA.Recipient()}))

	writePub(t, filepath.Join(cwd, "octocompose", "recipients", "ops", "keyB.pub"), idB.Recipient().String())
	writePub(t, filepath.Join(cwd, "octocompose", "targets", "dev@incus", "recipients", "dev", "dev.pub"), devID.Recipient().String())

	origRoot, err := os.ReadFile(rootPath)
	require.NoError(t, err)
	origDev, err := os.ReadFile(devPath)
	require.NoError(t, err)
	origProd, err := os.ReadFile(prodPath)
	require.NoError(t, err)
	origBuild, err := os.ReadFile(buildSecret)
	require.NoError(t, err)

	// 1. Dry-run touches nothing on disk.
	dryRes, err := secrets.Rekey(secrets.RekeyOptions{
		Cwd:             cwd,
		IdentityOptions: secrets.IdentityOptions{InlineKey: idA.String()},
		DryRun:          true,
	})
	require.NoError(t, err)
	require.True(t, dryRes.DryRun)
	require.Len(t, dryRes.Files, 3)

	require.Equal(t, origRoot, mustReadFile(t, rootPath))
	require.Equal(t, origDev, mustReadFile(t, devPath))
	require.Equal(t, origProd, mustReadFile(t, prodPath))

	// 2. Target filter touches only dev@incus.
	res, err := secrets.Rekey(secrets.RekeyOptions{
		Cwd:             cwd,
		Target:          "dev@incus",
		IdentityOptions: secrets.IdentityOptions{InlineKey: idA.String()},
	})
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	require.Equal(t, "octocompose/targets/dev@incus/secrets/dev.age", res.Files[0].Path)

	require.Equal(t, origRoot, mustReadFile(t, rootPath))
	require.Equal(t, origProd, mustReadFile(t, prodPath))
	_, err = readAndDecrypt(t, devPath, devID)
	require.NoError(t, err)

	// 3. RootOnly touches only root secrets.
	res, err = secrets.Rekey(secrets.RekeyOptions{
		Cwd:             cwd,
		RootOnly:        true,
		IdentityOptions: secrets.IdentityOptions{InlineKey: idA.String()},
	})
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	require.Equal(t, "octocompose/secrets/root.age", res.Files[0].Path)

	require.Equal(t, origProd, mustReadFile(t, prodPath))
	_, err = readAndDecrypt(t, rootPath, idB)
	require.NoError(t, err)

	// 4. Explicit path touches only prod.age and infers prod@incus scope.
	res, err = secrets.Rekey(secrets.RekeyOptions{
		Cwd:             cwd,
		Paths:           []string{"octocompose/targets/prod@incus/secrets/prod.age"},
		IdentityOptions: secrets.IdentityOptions{InlineKey: idA.String()},
	})
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	require.Equal(t, "prod@incus", res.Files[0].Scope)
	_, err = readAndDecrypt(t, prodPath, idB)
	require.NoError(t, err)

	// Plaintext file and builds/ secret were never touched.
	require.Equal(t, []byte("plain-not-age"), mustReadFile(t, plainPath))
	require.Equal(t, origBuild, mustReadFile(t, buildSecret))
}

func TestRekeyVerifyLockoutGuardAndPreflightAtomicity(t *testing.T) {
	isolateAgeEnv(t)

	idOld, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	idNew, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	idOther, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	t.Run("verify rejects lockout when new identity cannot decrypt", func(t *testing.T) {
		cwd := t.TempDir()
		secPath := filepath.Join(cwd, "octocompose", "secrets", "app.age")
		require.NoError(t, secrets.WriteEncryptedSecret(secPath, []byte("secret"), []age.Recipient{idOld.Recipient()}))
		origBytes, err := os.ReadFile(secPath)
		require.NoError(t, err)

		// Recipient is idOther, whose private key is NOT loaded.
		writePub(t, filepath.Join(cwd, "octocompose", "recipients", "other", "key.pub"), idOther.Recipient().String())

		_, err = secrets.Rekey(secrets.RekeyOptions{
			Cwd:             cwd,
			IdentityOptions: secrets.IdentityOptions{InlineKey: idOld.String()},
			Verify:          true,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "verifying")

		// File on disk untouched.
		afterBytes, err := os.ReadFile(secPath)
		require.NoError(t, err)
		require.Equal(t, origBytes, afterBytes)
	})

	t.Run("verify with ExtraIdentities proves base IdentityOptions can decrypt", func(t *testing.T) {
		cwd := t.TempDir()
		secPath := filepath.Join(cwd, "octocompose", "secrets", "app.age")
		require.NoError(t, secrets.WriteEncryptedSecret(secPath, []byte("secret"), []age.Recipient{idOld.Recipient()}))
		origBytes, err := os.ReadFile(secPath)
		require.NoError(t, err)

		// Forgot to replace recipient: recipients/ still has only idOld!
		writePub(t, filepath.Join(cwd, "octocompose", "recipients", "ops", "old.pub"), idOld.Recipient().String())
		oldKeyFile := filepath.Join(t.TempDir(), "old.key")
		writeKey(t, oldKeyFile, idOld.String())

		// Base IdentityOptions has idNew, ExtraIdentities has idOld -> --verify MUST fail!
		_, err = secrets.Rekey(secrets.RekeyOptions{
			Cwd:             cwd,
			IdentityOptions: secrets.IdentityOptions{InlineKey: idNew.String()},
			ExtraIdentities: []string{oldKeyFile},
			Verify:          true,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "verifying")

		afterBytes, err := os.ReadFile(secPath)
		require.NoError(t, err)
		require.Equal(t, origBytes, afterBytes)
	})

	t.Run("corrupt file aborts before modifying valid sibling files", func(t *testing.T) {
		cwd := t.TempDir()
		s1 := filepath.Join(cwd, "octocompose", "secrets", "a.age")
		s2 := filepath.Join(cwd, "octocompose", "secrets", "b.age")
		corrupt := filepath.Join(cwd, "octocompose", "secrets", "c.age")

		require.NoError(t, secrets.WriteEncryptedSecret(s1, []byte("one"), []age.Recipient{idOld.Recipient()}))
		require.NoError(t, secrets.WriteEncryptedSecret(s2, []byte("two"), []age.Recipient{idOld.Recipient()}))
		require.NoError(t, os.WriteFile(corrupt, []byte("not-valid-age"), 0o600))

		orig1 := mustReadFile(t, s1)
		orig2 := mustReadFile(t, s2)

		writePub(t, filepath.Join(cwd, "octocompose", "recipients", "ops", "new.pub"), idNew.Recipient().String())

		_, err := secrets.Rekey(secrets.RekeyOptions{
			Cwd:             cwd,
			IdentityOptions: secrets.IdentityOptions{InlineKey: idOld.String()},
		})
		require.Error(t, err)

		// Zero files modified on disk.
		require.Equal(t, orig1, mustReadFile(t, s1))
		require.Equal(t, orig2, mustReadFile(t, s2))
	})

	t.Run("unheld key file aborts before modifying valid sibling files", func(t *testing.T) {
		cwd := t.TempDir()
		s1 := filepath.Join(cwd, "octocompose", "secrets", "a.age")
		unheld := filepath.Join(cwd, "octocompose", "secrets", "z.age")

		require.NoError(t, secrets.WriteEncryptedSecret(s1, []byte("one"), []age.Recipient{idOld.Recipient()}))
		require.NoError(t, secrets.WriteEncryptedSecret(unheld, []byte("locked"), []age.Recipient{idOther.Recipient()}))

		orig1 := mustReadFile(t, s1)
		writePub(t, filepath.Join(cwd, "octocompose", "recipients", "ops", "new.pub"), idNew.Recipient().String())

		_, err := secrets.Rekey(secrets.RekeyOptions{
			Cwd:             cwd,
			IdentityOptions: secrets.IdentityOptions{InlineKey: idOld.String()},
		})
		require.Error(t, err)

		require.Equal(t, orig1, mustReadFile(t, s1))
	})

	t.Run("error cases: no identities, no recipients, conflicting flags, bad paths, empty repo", func(t *testing.T) {
		cwd := t.TempDir()

		// Empty repo is a clean no-op.
		emptyRes, err := secrets.Rekey(secrets.RekeyOptions{Cwd: cwd})
		require.NoError(t, err)
		require.Empty(t, emptyRes.Files)

		// Conflicting flags.
		_, err = secrets.Rekey(secrets.RekeyOptions{Cwd: cwd, Target: "dev@incus", RootOnly: true})
		require.Error(t, err)
		_, err = secrets.Rekey(secrets.RekeyOptions{Cwd: cwd, Target: "dev@incus", Paths: []string{"octocompose/secrets/a.age"}})
		require.Error(t, err)
		_, err = secrets.Rekey(secrets.RekeyOptions{Cwd: cwd, RootOnly: true, Paths: []string{"octocompose/secrets/a.age"}})
		require.Error(t, err)

		// Create a secret for remaining error checks.
		secPath := filepath.Join(cwd, "octocompose", "secrets", "a.age")
		require.NoError(t, secrets.WriteEncryptedSecret(secPath, []byte("one"), []age.Recipient{idOld.Recipient()}))

		// No identities.
		_, err = secrets.Rekey(secrets.RekeyOptions{Cwd: cwd})
		require.ErrorIs(t, err, secrets.ErrNoIdentities)

		// No recipients.
		_, err = secrets.Rekey(secrets.RekeyOptions{
			Cwd:             cwd,
			IdentityOptions: secrets.IdentityOptions{InlineKey: idOld.String()},
		})
		require.ErrorIs(t, err, secrets.ErrNoRecipients)

		// Invalid explicit paths: traversal, builds/, .git/, missing file, non-.age file.
		plainPath := filepath.Join(cwd, "octocompose", "secrets", "plain.txt")
		require.NoError(t, os.WriteFile(plainPath, []byte("x"), 0o600))
		for _, bad := range []string{"../escape.age", "builds/x.age", ".git/x.age", "octocompose/secrets/missing.age", "octocompose/secrets/plain.txt"} {
			_, err = secrets.Rekey(secrets.RekeyOptions{
				Cwd:             cwd,
				Paths:           []string{bad},
				IdentityOptions: secrets.IdentityOptions{InlineKey: idOld.String()},
			})
			require.Error(t, err, "path=%q", bad)
		}
	})
}

func TestRekeyHostLocalRecipientsFallback(t *testing.T) {
	cfgHome := isolateAgeEnv(t)

	idA, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	idB, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	// Host-local fallback recipient in XDG_CONFIG_HOME/octocompose/recipients/.
	writePub(t, filepath.Join(cfgHome, "octocompose", "recipients", "default.pub"), idB.Recipient().String())

	cwd := t.TempDir()
	secPath := filepath.Join(cwd, "octocompose", "secrets", "db.age")
	require.NoError(t, secrets.WriteEncryptedSecret(secPath, []byte("fallback-secret"), []age.Recipient{idA.Recipient()}))

	res, err := secrets.Rekey(secrets.RekeyOptions{
		Cwd:             cwd,
		IdentityOptions: secrets.IdentityOptions{InlineKey: idA.String()},
	})
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	require.Equal(t, 1, res.Files[0].RecipientCount)

	got, err := readAndDecrypt(t, secPath, idB)
	require.NoError(t, err)
	require.Equal(t, []byte("fallback-secret"), got)
}
