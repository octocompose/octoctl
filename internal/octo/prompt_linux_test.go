package octo_test

import (
	"bytes"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/octocompose/octoctl/internal/octo"
)

func openPTY(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ptmx.Close() })
	require.NoError(t, unix.IoctlSetPointerInt(int(ptmx.Fd()), unix.TIOCSPTLCK, 0))
	n, err := unix.IoctlGetInt(int(ptmx.Fd()), unix.TIOCGPTN)
	require.NoError(t, err)
	tty, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tty.Close() })

	return ptmx, tty
}

func TestPromptSecretDoesNotEcho(t *testing.T) {
	ptmx, tty := openPTY(t)
	eng := octo.NewEngine(t.TempDir(), nil)
	eng.In = tty
	eng.Out = tty

	type answer struct {
		val string
		err error
	}
	done := make(chan answer, 1)
	go func() {
		val, err := eng.PromptSecret("Enter password")
		done <- answer{val, err}
	}()

	require.Eventually(t, func() bool {
		attrs, err := unix.IoctlGetTermios(int(tty.Fd()), unix.TCGETS)
		return err == nil && attrs.Lflag&unix.ECHO == 0
	}, 2*time.Second, 5*time.Millisecond, "echo stays on while the secret is typed")
	_, err := ptmx.WriteString("hunter2\n")
	require.NoError(t, err)
	got := <-done
	require.NoError(t, got.err)
	require.Equal(t, "hunter2", got.val)

	buf := make([]byte, 4096)
	n, err := ptmx.Read(buf)
	require.NoError(t, err)
	require.Contains(t, string(buf[:n]), "Enter password")
	require.False(t, bytes.Contains(buf[:n], []byte("hunter2")))
}
