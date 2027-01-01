package octo_test

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/octo"
)

// TestSignalHelper is a helper process of the signal tests: as "octoctl" it
// runs itself as "engine", which counts the interrupts it receives.
func TestSignalHelper(t *testing.T) {
	switch os.Getenv("OCTO_SIGNAL_HELPER") {
	case "octoctl":
		eng := octo.NewEngine(".", nil)
		require.NoError(t, eng.Exec(t.Context(), ".", []string{"OCTO_SIGNAL_HELPER=engine"}, os.Args[0], "-test.run=^TestSignalHelper$"))
	case "engine":
		interrupts := make(chan os.Signal, 10)
		signal.Notify(interrupts, os.Interrupt)
		_, _ = fmt.Fprintln(os.Stdout, "ready")
		<-interrupts
		time.Sleep(300 * time.Millisecond)
		_, _ = fmt.Fprintf(os.Stdout, "interrupts=%d.\n", 1+len(interrupts))
	default:
		t.Skip("helper process of the signal tests")
	}
}

func readUntil(t *testing.T, f *os.File, marker string) string {
	t.Helper()

	var out strings.Builder
	buf := make([]byte, 1024)
	for !strings.Contains(out.String(), marker) {
		n, err := f.Read(buf)
		require.NoError(t, err, out.String())
		out.Write(buf[:n])
	}

	return out.String()
}

func TestInterruptReachesTheEngineOnce(t *testing.T) {
	helper := func(in, out *os.File, attr *syscall.SysProcAttr) *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSignalHelper$") //nolint:gosec // this test binary
		cmd.Env = append(os.Environ(), "OCTO_SIGNAL_HELPER=octoctl")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, out
		cmd.SysProcAttr = attr
		require.NoError(t, cmd.Start())
		t.Cleanup(func() { _ = cmd.Wait() })

		return cmd
	}

	t.Run("terminal", func(t *testing.T) {
		ptmx, tty := openPTY(t)
		helper(tty, tty, &syscall.SysProcAttr{Setsid: true, Setctty: true})
		readUntil(t, ptmx, "ready")
		_, err := ptmx.WriteString("\x03")
		require.NoError(t, err)
		require.Contains(t, readUntil(t, ptmx, "."), "interrupts=1.")
	})

	t.Run("process", func(t *testing.T) {
		r, w, err := os.Pipe()
		require.NoError(t, err)
		t.Cleanup(func() { _ = r.Close() })
		cmd := helper(nil, w, &syscall.SysProcAttr{Setsid: true})
		require.NoError(t, w.Close())
		readUntil(t, r, "ready")
		require.NoError(t, cmd.Process.Signal(syscall.SIGINT))
		require.Contains(t, readUntil(t, r, "."), "interrupts=1.")
	})
}
