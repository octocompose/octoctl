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

func encryptFor(t *testing.T, plaintext []byte, recipients ...age.Recipient) []byte {
	t.Helper()

	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, recipients...)
	require.NoError(t, err)
	_, err = w.Write(plaintext)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	return buf.Bytes()
}

func TestResolve(t *testing.T) {
	t.Run("prefers per-target secret over root fallback", func(t *testing.T) {
		cwd := t.TempDir()
		rootSecret := filepath.Join(cwd, "secrets", "db_password.age")
		targetSecret := filepath.Join(cwd, "octocompose", "targets", "prod@incus", "secrets", "db_password.age")

		require.NoError(t, os.MkdirAll(filepath.Dir(rootSecret), 0o750))
		require.NoError(t, os.MkdirAll(filepath.Dir(targetSecret), 0o750))
		require.NoError(t, os.WriteFile(rootSecret, []byte("root"), 0o600))
		require.NoError(t, os.WriteFile(targetSecret, []byte("prod"), 0o600))

		res, err := secrets.Resolve(cwd, "prod@incus", "./secrets/db_password")
		require.NoError(t, err)
		require.Equal(t, targetSecret, res.Path)
		require.True(t, res.Encrypted)

		// Another target falls back to root secrets/.
		resDev, err := secrets.Resolve(cwd, "dev@incus", "./secrets/db_password")
		require.NoError(t, err)
		require.Equal(t, rootSecret, resDev.Path)
		require.True(t, resDev.Encrypted)
	})

	t.Run("auto-detects plaintext when only plaintext exists", func(t *testing.T) {
		cwd := t.TempDir()
		plain := filepath.Join(cwd, "secrets", "api_key")
		require.NoError(t, os.MkdirAll(filepath.Dir(plain), 0o750))
		require.NoError(t, os.WriteFile(plain, []byte("plain-secret"), 0o600))

		res, err := secrets.Resolve(cwd, "default@incus", "./secrets/api_key")
		require.NoError(t, err)
		require.Equal(t, plain, res.Path)
		require.False(t, res.Encrypted)
	})

	t.Run("explicit .age path resolves directly even if plaintext also exists", func(t *testing.T) {
		cwd := t.TempDir()
		plain := filepath.Join(cwd, "secrets", "token")
		enc := plain + ".age"
		require.NoError(t, os.MkdirAll(filepath.Dir(plain), 0o750))
		require.NoError(t, os.WriteFile(plain, []byte("plain"), 0o600))
		require.NoError(t, os.WriteFile(enc, []byte("enc"), 0o600))

		res, err := secrets.Resolve(cwd, "default@incus", "./secrets/token.age")
		require.NoError(t, err)
		require.Equal(t, enc, res.Path)
		require.True(t, res.Encrypted)
	})

	t.Run("rejects ambiguous plaintext and .age files", func(t *testing.T) {
		cwd := t.TempDir()
		plain := filepath.Join(cwd, "secrets", "password")
		enc := plain + ".age"
		require.NoError(t, os.MkdirAll(filepath.Dir(plain), 0o750))
		require.NoError(t, os.WriteFile(plain, []byte("plain"), 0o600))
		require.NoError(t, os.WriteFile(enc, []byte("enc"), 0o600))

		_, err := secrets.Resolve(cwd, "default@incus", "./secrets/password")
		require.ErrorIs(t, err, secrets.ErrAmbiguousSecret)
	})

	t.Run("returns ErrNotFound when secret is missing", func(t *testing.T) {
		_, err := secrets.Resolve(t.TempDir(), "default@incus", "./secrets/missing")
		require.ErrorIs(t, err, secrets.ErrNotFound)
	})

	t.Run("rejects empty path with ErrNotFound", func(t *testing.T) {
		_, err := secrets.Resolve(t.TempDir(), "default@incus", "")
		require.ErrorIs(t, err, secrets.ErrNotFound)
	})

	t.Run("target-level ambiguity fails instead of falling back to root", func(t *testing.T) {
		cwd := t.TempDir()
		rootEnc := filepath.Join(cwd, "secrets", "pw.age")
		targetPlain := filepath.Join(cwd, "octocompose", "targets", "prod@incus", "secrets", "pw")
		targetEnc := targetPlain + ".age"

		require.NoError(t, os.MkdirAll(filepath.Dir(rootEnc), 0o750))
		require.NoError(t, os.MkdirAll(filepath.Dir(targetPlain), 0o750))
		require.NoError(t, os.WriteFile(rootEnc, []byte("root"), 0o600))
		require.NoError(t, os.WriteFile(targetPlain, []byte("plain"), 0o600))
		require.NoError(t, os.WriteFile(targetEnc, []byte("enc"), 0o600))

		_, err := secrets.Resolve(cwd, "prod@incus", "./secrets/pw")
		require.ErrorIs(t, err, secrets.ErrAmbiguousSecret)
	})

	t.Run("resolves nested subdirectories under per-target secrets", func(t *testing.T) {
		cwd := t.TempDir()
		nested := filepath.Join(cwd, "octocompose", "targets", "prod@incus", "secrets", "tls", "key.pem.age")
		require.NoError(t, os.MkdirAll(filepath.Dir(nested), 0o750))
		require.NoError(t, os.WriteFile(nested, []byte("enc"), 0o600))

		res, err := secrets.Resolve(cwd, "prod@incus", "./secrets/tls/key.pem")
		require.NoError(t, err)
		require.Equal(t, nested, res.Path)
		require.True(t, res.Encrypted)
	})

	t.Run("resolves absolute paths and paths outside secrets/", func(t *testing.T) {
		cwd := t.TempDir()
		outside := filepath.Join(cwd, "certs", "tls.key.age")
		require.NoError(t, os.MkdirAll(filepath.Dir(outside), 0o750))
		require.NoError(t, os.WriteFile(outside, []byte("enc"), 0o600))

		resRel, err := secrets.Resolve(cwd, "prod@incus", "./certs/tls.key")
		require.NoError(t, err)
		require.Equal(t, outside, resRel.Path)
		require.True(t, resRel.Encrypted)

		absBase := filepath.Join(t.TempDir(), "abs_secret")
		require.NoError(t, os.WriteFile(absBase+".age", []byte("enc"), 0o600))

		resAbs, err := secrets.Resolve(cwd, "prod@incus", absBase)
		require.NoError(t, err)
		require.Equal(t, absBase+".age", resAbs.Path)
		require.True(t, resAbs.Encrypted)
	})

	t.Run("ignores directories matching secret name", func(t *testing.T) {
		cwd := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(cwd, "secrets", "not_a_file"), 0o750))

		_, err := secrets.Resolve(cwd, "", "./secrets/not_a_file")
		require.ErrorIs(t, err, secrets.ErrNotFound)
	})
}

func TestAgeDecryptAndIdentities(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd := t.TempDir()
	secretPath := filepath.Join(cwd, "secrets", "db_pass.age")
	require.NoError(t, os.MkdirAll(filepath.Dir(secretPath), 0o750))
	ciphertext := encryptFor(t, []byte("super-secret-value\n"), id.Recipient())
	require.NoError(t, os.WriteFile(secretPath, ciphertext, 0o600))

	resolved, err := secrets.Resolve(cwd, "default@incus", "./secrets/db_pass")
	require.NoError(t, err)

	// Missing identity fails with ErrNoIdentities.
	_, err = secrets.ReadSecret(resolved, nil)
	require.ErrorIs(t, err, secrets.ErrNoIdentities)

	// Inline identity decrypts cleanly.
	ids, err := secrets.LoadIdentities(secrets.IdentityOptions{
		InlineKey: id.String(),
	})
	require.NoError(t, err)

	plain, err := secrets.ReadSecret(resolved, ids)
	require.NoError(t, err)
	require.Equal(t, []byte("super-secret-value\n"), plain)

	// Wrong identity fails decryption.
	other, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	_, err = secrets.ReadSecret(resolved, []age.Identity{other})
	require.Error(t, err)

	// Missing explicit KeyFile fails; missing optional DefaultFile is ignored.
	_, err = secrets.LoadIdentities(secrets.IdentityOptions{
		KeyFile: filepath.Join(cwd, "missing.txt"),
	})
	require.Error(t, err)

	emptyIDs, err := secrets.LoadIdentities(secrets.IdentityOptions{
		DefaultFile: filepath.Join(cwd, "missing-default.txt"),
	})
	require.NoError(t, err)
	require.Empty(t, emptyIDs)
}

func TestSSHIdentityDecrypt(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	sshPub, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	recipient, err := agessh.ParseRecipient(string(ssh.MarshalAuthorizedKey(sshPub))) //nolint:staticcheck // testing SSH key interoperability
	require.NoError(t, err)

	pemBlock, err := ssh.MarshalPrivateKey(priv, "")
	require.NoError(t, err)
	keyPath := filepath.Join(t.TempDir(), "id_ed25519")
	require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(pemBlock), 0o600))

	ids, err := secrets.LoadIdentities(secrets.IdentityOptions{
		SSHKeyFiles: []string{keyPath},
	})
	require.NoError(t, err)
	require.Len(t, ids, 1)

	ciphertext := encryptFor(t, []byte("ssh-encrypted-secret"), recipient)
	plain, err := secrets.Decrypt(ciphertext, ids)
	require.NoError(t, err)
	require.Equal(t, []byte("ssh-encrypted-secret"), plain)

	// Passphrase-protected default SSH keys are skipped gracefully instead of breaking decryption.
	encBlock, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte("passphrase"))
	require.NoError(t, err)
	encKeyPath := filepath.Join(t.TempDir(), "id_ed25519_enc")
	require.NoError(t, os.WriteFile(encKeyPath, pem.EncodeToMemory(encBlock), 0o600))

	skipped, err := secrets.LoadIdentities(secrets.IdentityOptions{
		SSHKeyFiles: []string{encKeyPath, keyPath},
	})
	require.NoError(t, err)
	require.Len(t, skipped, 1)
}

func TestIdentityFilesAndDefaultOptions(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(home, ".config")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)

	id1, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	id2, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	keyFile := filepath.Join(home, "my-key.txt")
	require.NoError(t, os.WriteFile(keyFile, []byte("# comment\n\n"+id1.String()+"\n"), 0o600))

	cfgKeyFile := filepath.Join(home, "extra-key.txt")
	require.NoError(t, os.WriteFile(cfgKeyFile, []byte(id2.String()+"\n"), 0o600))

	t.Setenv("OCTOCOMPOSE_AGE_KEY", id1.String())
	t.Setenv("OCTOCOMPOSE_AGE_KEY_FILE", "~/my-key.txt")

	opts := secrets.DefaultIdentityOptions([]string{" ~/extra-key.txt ", ""})
	require.Equal(t, id1.String(), opts.InlineKey)
	require.Equal(t, keyFile, opts.KeyFile)
	require.Equal(t, []string{cfgKeyFile}, opts.ConfigFiles)
	require.Equal(t, filepath.Join(xdg, "octocompose", "identities.txt"), opts.DefaultFile)
	require.Equal(t, []string{
		filepath.Join(home, ".ssh", "id_ed25519"),
		filepath.Join(home, ".ssh", "id_rsa"),
	}, opts.SSHKeyFiles)

	// LoadIdentities combines all configured sources and decrypts ciphertext for id2.
	ids, err := secrets.LoadIdentities(opts)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(ids), 2)

	ct := encryptFor(t, []byte("for-id2"), id2.Recipient())
	plain, err := secrets.Decrypt(ct, ids)
	require.NoError(t, err)
	require.Equal(t, []byte("for-id2"), plain)

	// Empty identity file yields zero identities without error.
	emptyFile := filepath.Join(t.TempDir(), "empty.txt")
	require.NoError(t, os.WriteFile(emptyFile, []byte("   \n"), 0o600))
	none, err := secrets.LoadIdentities(secrets.IdentityOptions{KeyFile: emptyFile})
	require.NoError(t, err)
	require.Empty(t, none)

	// Corrupt inline key, missing ConfigFile, corrupt DefaultFile, and corrupt SSH key fail cleanly.
	_, err = secrets.LoadIdentities(secrets.IdentityOptions{InlineKey: "not-an-age-key"})
	require.Error(t, err)

	_, err = secrets.LoadIdentities(secrets.IdentityOptions{ConfigFiles: []string{filepath.Join(home, "missing.txt")}})
	require.Error(t, err)

	corruptFile := filepath.Join(home, "corrupt.txt")
	require.NoError(t, os.WriteFile(corruptFile, []byte("garbage-key\n"), 0o600))
	_, err = secrets.LoadIdentities(secrets.IdentityOptions{DefaultFile: corruptFile})
	require.Error(t, err)

	corruptSSH := filepath.Join(home, "corrupt_ssh")
	require.NoError(t, os.WriteFile(corruptSSH, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nbad\n-----END OPENSSH PRIVATE KEY-----\n"), 0o600))
	_, err = secrets.LoadIdentities(secrets.IdentityOptions{SSHKeyFiles: []string{corruptSSH}})
	require.Error(t, err)
}

func TestReadSecretPlaintextAndErrors(t *testing.T) {
	dir := t.TempDir()
	plainPath := filepath.Join(dir, "plain_secret")
	require.NoError(t, os.WriteFile(plainPath, []byte("raw-value"), 0o600))

	got, err := secrets.ReadSecret(secrets.Resolved{Path: plainPath, Encrypted: false}, nil)
	require.NoError(t, err)
	require.Equal(t, []byte("raw-value"), got)

	_, err = secrets.ReadSecret(secrets.Resolved{Path: filepath.Join(dir, "missing"), Encrypted: false}, nil)
	require.Error(t, err)

	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	badEnc := filepath.Join(dir, "bad.age")
	require.NoError(t, os.WriteFile(badEnc, []byte("not-age-ciphertext"), 0o600))
	_, err = secrets.ReadSecret(secrets.Resolved{Path: badEnc, Encrypted: true}, []age.Identity{id})
	require.Error(t, err)
}

func TestRecipientsEncryptAndGenerateSecret(t *testing.T) {
	idGlobal, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	idTarget, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd := t.TempDir()
	globalPub := filepath.Join(cwd, "octocompose", "recipients", "ops", "key1.pub")
	targetPub := filepath.Join(cwd, "octocompose", "targets", "dev@incus", "recipients", "alice", "key1.pub")
	require.NoError(t, os.MkdirAll(filepath.Dir(globalPub), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Dir(targetPub), 0o750))
	require.NoError(t, os.WriteFile(globalPub, []byte(idGlobal.Recipient().String()+"\n"), 0o644))
	require.NoError(t, os.WriteFile(targetPub, []byte(idTarget.Recipient().String()+"\n"), 0o644))

	// dev@incus gets union of global + target recipients.
	devRecs, err := secrets.LoadRecipients(secrets.RecipientOptions{
		Cwd:    cwd,
		Target: "dev@incus",
	})
	require.NoError(t, err)
	require.Len(t, devRecs, 2)

	secPath := filepath.Join(cwd, "secrets", "app_key.age")
	require.NoError(t, secrets.WriteEncryptedSecret(secPath, []byte("top-secret"), devRecs))

	// Both ops and dev can decrypt dev@incus secret.
	resolved, err := secrets.Resolve(cwd, "dev@incus", "./secrets/app_key")
	require.NoError(t, err)
	p1, err := secrets.ReadSecret(resolved, []age.Identity{idGlobal})
	require.NoError(t, err)
	require.Equal(t, []byte("top-secret"), p1)
	p2, err := secrets.ReadSecret(resolved, []age.Identity{idTarget})
	require.NoError(t, err)
	require.Equal(t, []byte("top-secret"), p2)

	// prod@incus gets only global recipients (not dev).
	prodRecs, err := secrets.LoadRecipients(secrets.RecipientOptions{
		Cwd:    cwd,
		Target: "prod@incus",
	})
	require.NoError(t, err)
	require.Len(t, prodRecs, 1)

	// No recipients fails Encrypt with ErrNoRecipients.
	_, err = secrets.Encrypt([]byte("x"), nil)
	require.ErrorIs(t, err, secrets.ErrNoRecipients)

	// Secret generators produce exact lengths for urlsafe, hex, password.
	u, err := secrets.GenerateSecret("urlsafe:64")
	require.NoError(t, err)
	require.Len(t, u, 64)

	h, err := secrets.GenerateSecret("hex:32")
	require.NoError(t, err)
	require.Len(t, h, 32)

	pw, err := secrets.GenerateSecret("password:24")
	require.NoError(t, err)
	require.Len(t, pw, 24)

	_, err = secrets.GenerateSecret("bad:10")
	require.Error(t, err)
	_, err = secrets.GenerateSecret("hex:0")
	require.Error(t, err)
}
