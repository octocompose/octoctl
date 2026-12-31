package trust_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/testutil"
	"github.com/octocompose/octoctl/internal/trust"
)

func TestResolveSigningPublicKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	privPath, pubLine := testutil.GenSSHKeyPair(t, home, "id")
	require.NoError(t, os.WriteFile(privPath+".pub", []byte(pubLine+"\n"), 0o600))

	for _, key := range []string{privPath, privPath + ".pub", "~/" + filepath.Base(privPath), "key::" + pubLine} {
		got, err := trust.ResolveSigningPublicKey(key)
		require.NoError(t, err, key)
		require.Equal(t, pubLine, got)
	}

	for _, key := range []string{"", filepath.Join(home, "missing")} {
		_, err := trust.ResolveSigningPublicKey(key)
		require.Error(t, err)
	}
}
