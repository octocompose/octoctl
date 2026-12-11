package secrets_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"filippo.io/age/plugin"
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
		rootSecret := filepath.Join(cwd, "octocompose", "secrets", "db_password.age")
		targetSecret := filepath.Join(cwd, "octocompose", "targets", "prod@incus", "secrets", "db_password.age")

		require.NoError(t, os.MkdirAll(filepath.Dir(rootSecret), 0o750))
		require.NoError(t, os.MkdirAll(filepath.Dir(targetSecret), 0o750))
		require.NoError(t, os.WriteFile(rootSecret, []byte("root"), 0o600))
		require.NoError(t, os.WriteFile(targetSecret, []byte("prod"), 0o600))

		res, err := secrets.Resolve(cwd, "prod@incus", "./octocompose/secrets/db_password")
		require.NoError(t, err)
		require.Equal(t, targetSecret, res.Path)
		require.True(t, res.Encrypted)

		// Another target falls back to root octocompose/secrets/.
		resDev, err := secrets.Resolve(cwd, "dev@incus", "./octocompose/secrets/db_password")
		require.NoError(t, err)
		require.Equal(t, rootSecret, resDev.Path)
		require.True(t, resDev.Encrypted)
	})

	t.Run("auto-detects plaintext when only plaintext exists", func(t *testing.T) {
		cwd := t.TempDir()
		plain := filepath.Join(cwd, "octocompose", "secrets", "api_key")
		require.NoError(t, os.MkdirAll(filepath.Dir(plain), 0o750))
		require.NoError(t, os.WriteFile(plain, []byte("plain-secret"), 0o600))

		res, err := secrets.Resolve(cwd, "default@incus", "./octocompose/secrets/api_key")
		require.NoError(t, err)
		require.Equal(t, plain, res.Path)
		require.False(t, res.Encrypted)
	})

	t.Run("explicit .age path resolves directly even if plaintext also exists", func(t *testing.T) {
		cwd := t.TempDir()
		plain := filepath.Join(cwd, "octocompose", "secrets", "token")
		enc := plain + ".age"
		require.NoError(t, os.MkdirAll(filepath.Dir(plain), 0o750))
		require.NoError(t, os.WriteFile(plain, []byte("plain"), 0o600))
		require.NoError(t, os.WriteFile(enc, []byte("enc"), 0o600))

		res, err := secrets.Resolve(cwd, "default@incus", "./octocompose/secrets/token.age")
		require.NoError(t, err)
		require.Equal(t, enc, res.Path)
		require.True(t, res.Encrypted)
	})

	t.Run("rejects ambiguous plaintext and .age files", func(t *testing.T) {
		cwd := t.TempDir()
		plain := filepath.Join(cwd, "octocompose", "secrets", "password")
		enc := plain + ".age"
		require.NoError(t, os.MkdirAll(filepath.Dir(plain), 0o750))
		require.NoError(t, os.WriteFile(plain, []byte("plain"), 0o600))
		require.NoError(t, os.WriteFile(enc, []byte("enc"), 0o600))

		_, err := secrets.Resolve(cwd, "default@incus", "./octocompose/secrets/password")
		require.ErrorIs(t, err, secrets.ErrAmbiguousSecret)
	})

	t.Run("returns ErrNotFound when secret is missing", func(t *testing.T) {
		_, err := secrets.Resolve(t.TempDir(), "default@incus", "./octocompose/secrets/missing")
		require.ErrorIs(t, err, secrets.ErrNotFound)
	})

	t.Run("rejects empty path with ErrNotFound", func(t *testing.T) {
		_, err := secrets.Resolve(t.TempDir(), "default@incus", "")
		require.ErrorIs(t, err, secrets.ErrNotFound)
	})

	t.Run("target-level ambiguity fails instead of falling back to root", func(t *testing.T) {
		cwd := t.TempDir()
		rootEnc := filepath.Join(cwd, "octocompose", "secrets", "pw.age")
		targetPlain := filepath.Join(cwd, "octocompose", "targets", "prod@incus", "secrets", "pw")
		targetEnc := targetPlain + ".age"

		require.NoError(t, os.MkdirAll(filepath.Dir(rootEnc), 0o750))
		require.NoError(t, os.MkdirAll(filepath.Dir(targetPlain), 0o750))
		require.NoError(t, os.WriteFile(rootEnc, []byte("root"), 0o600))
		require.NoError(t, os.WriteFile(targetPlain, []byte("plain"), 0o600))
		require.NoError(t, os.WriteFile(targetEnc, []byte("enc"), 0o600))

		_, err := secrets.Resolve(cwd, "prod@incus", "./octocompose/secrets/pw")
		require.ErrorIs(t, err, secrets.ErrAmbiguousSecret)
	})

	t.Run("resolves nested subdirectories under per-target secrets", func(t *testing.T) {
		cwd := t.TempDir()
		nested := filepath.Join(cwd, "octocompose", "targets", "prod@incus", "secrets", "tls", "key.pem.age")
		require.NoError(t, os.MkdirAll(filepath.Dir(nested), 0o750))
		require.NoError(t, os.WriteFile(nested, []byte("enc"), 0o600))

		res, err := secrets.Resolve(cwd, "prod@incus", "./octocompose/secrets/tls/key.pem")
		require.NoError(t, err)
		require.Equal(t, nested, res.Path)
		require.True(t, res.Encrypted)
	})

	t.Run("resolves absolute paths and paths outside octocompose/secrets/", func(t *testing.T) {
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
		require.NoError(t, os.MkdirAll(filepath.Join(cwd, "octocompose", "secrets", "not_a_file"), 0o750))

		_, err := secrets.Resolve(cwd, "", "./octocompose/secrets/not_a_file")
		require.ErrorIs(t, err, secrets.ErrNotFound)
	})
}

func TestAgeDecryptAndIdentities(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	cwd := t.TempDir()
	secretPath := filepath.Join(cwd, "octocompose", "secrets", "db_pass.age")
	require.NoError(t, os.MkdirAll(filepath.Dir(secretPath), 0o750))
	ciphertext := encryptFor(t, []byte("super-secret-value\n"), id.Recipient())
	require.NoError(t, os.WriteFile(secretPath, ciphertext, 0o600))

	resolved, err := secrets.Resolve(cwd, "default@incus", "./octocompose/secrets/db_pass")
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

	// Missing explicit KeyFile fails; missing optional DefaultDir is ignored.
	_, err = secrets.LoadIdentities(secrets.IdentityOptions{
		KeyFile: filepath.Join(cwd, "missing.txt"),
	})
	require.Error(t, err)

	emptyIDs, err := secrets.LoadIdentities(secrets.IdentityOptions{
		DefaultDir: filepath.Join(cwd, "missing-identities"),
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
	require.Equal(t, filepath.Join(xdg, "octocompose", "identities"), opts.DefaultDir)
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

	// DefaultDir loads identities recursively and skips .pub and hidden files.
	defDir := filepath.Join(xdg, "octocompose", "identities")
	require.NoError(t, os.MkdirAll(filepath.Join(defDir, "nested"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(defDir, "nested", "key2.key"), []byte(id2.String()+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(defDir, "nested", "key2.pub"), []byte(id2.Recipient().String()+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(defDir, ".ignore"), []byte("not-a-key\n"), 0o600))
	dirIDs, err := secrets.LoadIdentities(secrets.IdentityOptions{DefaultDir: defDir})
	require.NoError(t, err)
	require.Len(t, dirIDs, 1)

	// Empty identity file yields zero identities without error.
	emptyFile := filepath.Join(t.TempDir(), "empty.txt")
	require.NoError(t, os.WriteFile(emptyFile, []byte("   \n"), 0o600))
	none, err := secrets.LoadIdentities(secrets.IdentityOptions{KeyFile: emptyFile})
	require.NoError(t, err)
	require.Empty(t, none)

	// Corrupt inline key, missing ConfigFile, corrupt DefaultDir entry, and corrupt SSH key fail cleanly.
	_, err = secrets.LoadIdentities(secrets.IdentityOptions{InlineKey: "not-an-age-key"})
	require.Error(t, err)

	_, err = secrets.LoadIdentities(secrets.IdentityOptions{ConfigFiles: []string{filepath.Join(home, "missing.txt")}})
	require.Error(t, err)

	corruptDir := filepath.Join(home, "corrupt-identities")
	require.NoError(t, os.MkdirAll(corruptDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(corruptDir, "bad.key"), []byte("garbage-key\n"), 0o600))
	_, err = secrets.LoadIdentities(secrets.IdentityOptions{DefaultDir: corruptDir})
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

	secPath := filepath.Join(cwd, "octocompose", "secrets", "app_key.age")
	require.NoError(t, secrets.WriteEncryptedSecret(secPath, []byte("top-secret"), secrets.Recipients(devRecs)))

	// Both ops and dev can decrypt dev@incus secret.
	resolved, err := secrets.Resolve(cwd, "dev@incus", "./octocompose/secrets/app_key")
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

	// GenerateIdentity creates identities/<name>.key and recipients/<name>.pub and round-trips.
	cfgHome := t.TempDir()
	rec, idPath, recPath, err := secrets.GenerateIdentity(cfgHome, "default", false)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(cfgHome, "octocompose", "identities", "default.key"), idPath)
	require.Equal(t, filepath.Join(cfgHome, "octocompose", "recipients", "default.pub"), recPath)
	require.FileExists(t, idPath)
	require.FileExists(t, recPath)
	require.NotNil(t, rec)

	// With classic it generates a legacy X25519 recipient instead of a hybrid one.
	classicHome := t.TempDir()
	_, classicIDPath, classicRecPath, err := secrets.GenerateIdentity(classicHome, "legacy", true)
	require.NoError(t, err)
	classicPub, err := os.ReadFile(classicRecPath)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(strings.TrimSpace(string(classicPub)), "age1"))
	require.False(t, strings.Contains(string(classicPub), "age1pq1"), "expected a classic age1 recipient")
	require.FileExists(t, classicIDPath)

	// An existing identity is never overwritten, and invalid names are rejected.
	_, _, _, err = secrets.GenerateIdentity(cfgHome, "default", false) //nolint:dogsled // only the error matters
	require.ErrorContains(t, err, "identity default already exists")
	for _, name := range []string{"", ".", "..", "a/b", `a\b`, "/abs"} {
		_, _, _, err = secrets.GenerateIdentity(cfgHome, name, false) //nolint:dogsled // only the error matters
		require.ErrorContains(t, err, "invalid identity name", "name %q", name)
	}

	// A leftover recipient file without its identity blocks regeneration instead
	// of stacking a second key line into it.
	orphanHome := t.TempDir()
	orphanRecDir := filepath.Join(orphanHome, "octocompose", "recipients")
	require.NoError(t, os.MkdirAll(orphanRecDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(orphanRecDir, "orphan.pub"), []byte("age1stub-never-parsed\n"), 0o644))
	_, _, _, err = secrets.GenerateIdentity(orphanHome, "orphan", false) //nolint:dogsled // only the error matters
	require.ErrorContains(t, err, "recipient orphan already exists")

	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", "")
	recOpts := secrets.DefaultRecipientOptions(t.TempDir(), "default@incus", nil)
	require.Equal(t, filepath.Join(cfgHome, "octocompose", "recipients"), recOpts.DefaultDir)
	loadedRecs, err := secrets.LoadRecipients(recOpts)
	require.NoError(t, err)
	require.Len(t, loadedRecs, 1)

	loadedIDs, err := secrets.LoadIdentities(secrets.IdentityOptions{DefaultDir: filepath.Join(cfgHome, "octocompose", "identities")})
	require.NoError(t, err)
	require.Len(t, loadedIDs, 1)

	ctDefault, err := secrets.Encrypt([]byte("default-dir-secret"), secrets.Recipients(loadedRecs))
	require.NoError(t, err)
	plainDefault, err := secrets.Decrypt(ctDefault, loadedIDs)
	require.NoError(t, err)
	require.Equal(t, []byte("default-dir-secret"), plainDefault)
}

func TestPluginRecipientAndIdentityParsing(t *testing.T) {
	yubiRecStr := plugin.EncodeRecipient("yubikey", []byte("test-yubikey-recipient-data"))
	yubiIDStr := plugin.EncodeIdentity("yubikey", []byte("test-yubikey-identity-data"))
	nativeID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	recDir := t.TempDir()
	recContent := "# header comment\n" + yubiRecStr + " # yubikey-1\n" + nativeID.Recipient().String() + " # native\n"
	require.NoError(t, os.WriteFile(filepath.Join(recDir, "yubikey-1.pub"), []byte(recContent), 0o644))

	recs, err := secrets.LoadRecipients(secrets.RecipientOptions{DefaultDir: recDir})
	require.NoError(t, err)
	require.Len(t, recs, 2)
	pr, ok := recs[0].Recipient.(*plugin.Recipient)
	require.True(t, ok)
	require.Equal(t, "yubikey", pr.Name())
	require.Equal(t, yubiRecStr, pr.String())
	require.Equal(t, "yubikey-1.pub", recs[0].Name)
	require.False(t, recs[0].InRepo)

	// Plugin identity stubs (AGE-PLUGIN-...) must be rejected in recipients/.
	badRecDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(badRecDir, "stub.pub"), []byte(yubiIDStr+"\n"), 0o644))
	_, err = secrets.LoadRecipients(secrets.RecipientOptions{DefaultDir: badRecDir})
	require.Error(t, err)
	require.Contains(t, err.Error(), "not a public recipient")

	idDir := t.TempDir()
	idContent := "# yubikey stub\n" + yubiIDStr + " # slot 1\n" + nativeID.String() + " # native\n"
	require.NoError(t, os.WriteFile(filepath.Join(idDir, "yubikey-1.txt"), []byte(idContent), 0o600))

	ids, err := secrets.LoadIdentities(secrets.IdentityOptions{DefaultDir: idDir})
	require.NoError(t, err)
	require.Len(t, ids, 2)
	pi, ok := ids[0].(*plugin.Identity)
	require.True(t, ok)
	require.Equal(t, "yubikey", pi.Name())
}
