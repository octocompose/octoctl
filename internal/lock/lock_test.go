package lock_test

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/lock"
)

func deadline(t *testing.T, d time.Duration) context.Context {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)

	return ctx
}

func TestReadersShareAndWritersExclude(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.lock")

	first, err := lock.Shared(deadline(t, 5*time.Second), path)
	require.NoError(t, err)

	second, err := lock.Shared(deadline(t, 5*time.Second), path)
	require.NoError(t, err)

	_, err = lock.Exclusive(deadline(t, 5*time.Second), path)
	require.ErrorIs(t, err, lock.ErrSharedHeld)

	require.NoError(t, first.Release())
	require.NoError(t, second.Release())

	writer, err := lock.Exclusive(deadline(t, 5*time.Second), path)
	require.NoError(t, err)

	reader, err := lock.Shared(deadline(t, 5*time.Second), path)
	require.NoError(t, err, "a reader nests inside this process's writer")

	require.NoError(t, reader.Release())
	require.NoError(t, writer.Release())
}

func TestNestedHandlesHoldTheFileLockUntilTheLastRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested.lock")

	outer, err := lock.Exclusive(deadline(t, 5*time.Second), path)
	require.NoError(t, err)

	inner, err := lock.Exclusive(deadline(t, 5*time.Second), path)
	require.NoError(t, err, "the process already holds it, so nesting cannot wait on itself")
	require.Equal(t, path, inner.Path())

	require.NoError(t, outer.Release())

	// The file lock outlives the outer handle, so another process still waits.
	holder := filepath.Join(t.TempDir(), "other.lock")
	other, err := lock.Exclusive(deadline(t, 5*time.Second), holder)
	require.NoError(t, err)
	require.NoError(t, other.Release())

	require.NoError(t, inner.Release())
	require.NoError(t, inner.Release(), "releasing twice is a no-op")

	again, err := lock.Exclusive(deadline(t, 5*time.Second), path)
	require.NoError(t, err)
	require.NoError(t, again.Release())

	_, err = os.Stat(path)
	require.NoError(t, err, "the lock file stays behind on purpose")
}

// TestLockHolderHelper is the child process for the cross-process tests.
func TestLockHolderHelper(t *testing.T) {
	mode := os.Getenv("OCTO_LOCK_HELPER_MODE")
	if mode == "" {
		t.Skip("helper process only")
	}

	if mode == "hold" {
		held, err := lock.Exclusive(context.Background(), os.Getenv("OCTO_LOCK_HELPER_PATH"))
		require.NoError(t, err)

		_, err = os.Stdout.WriteString("locked\n")
		require.NoError(t, err)

		time.Sleep(60 * time.Second)
		require.NoError(t, held.Release())

		return
	}

	time.Sleep(60 * time.Second)
}

func startHolder(t *testing.T, path string) *exec.Cmd {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=TestLockHolderHelper")
	cmd.Env = append(os.Environ(), "OCTO_LOCK_HELPER_MODE=hold", "OCTO_LOCK_HELPER_PATH="+path)

	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)

	err = cmd.Start()
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})

	scanner := bufio.NewScanner(stdout)
	require.True(t, scanner.Scan(), "lock holder did not report holding the lock")
	require.Equal(t, "locked", strings.TrimSpace(scanner.Text()))

	return cmd
}

func TestAnotherProcessWaitsUntilTheDeadline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "contended.lock")

	startHolder(t, path)

	ctx := deadline(t, 250*time.Millisecond)
	start := time.Now()
	_, err := lock.Exclusive(ctx, path)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Contains(t, err.Error(), path)
	require.GreaterOrEqual(t, time.Since(start), 250*time.Millisecond)

	reader, err := lock.Shared(ctx, path)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Nil(t, reader)
}

func TestWaitIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wait.lock")

	startHolder(t, path)

	done := make(chan error, 1)
	go func() {
		_, err := lock.Wait(path)
		done <- err
	}()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(lock.DefaultWait + 5*time.Second):
		t.Fatal("Wait did not honor DefaultWait")
	}
}

func TestKilledHolderReleasesTheLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "killed.lock")

	cmd := startHolder(t, path)

	_, err := lock.Exclusive(deadline(t, 250*time.Millisecond), path)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	require.NoError(t, cmd.Process.Kill())
	_, _ = cmd.Process.Wait()

	held, err := lock.Exclusive(deadline(t, 5*time.Second), path)
	require.NoError(t, err)
	require.NoError(t, held.Release())
}

func TestChildProcessDoesNotInheritTheLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inherited.lock")

	held, err := lock.Exclusive(deadline(t, 5*time.Second), path)
	require.NoError(t, err)

	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=TestLockHolderHelper")
	child.Env = append(os.Environ(), "OCTO_LOCK_HELPER_MODE=sleep")

	err = child.Start()
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = child.Process.Kill()
		_, _ = child.Process.Wait()
	})

	require.NoError(t, held.Release())

	again, err := lock.Exclusive(deadline(t, time.Second), path)
	require.NoError(t, err, "a live child must not keep the parent's lock alive")
	require.NoError(t, again.Release())
}
