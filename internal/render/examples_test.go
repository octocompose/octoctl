package render_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/render"
)

func writeExampleFile(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte("port: 8080\n"), 0o600))
}

func TestChartExamples(t *testing.T) {
	t.Run("stray flat yaml files are ignored", func(t *testing.T) {
		dir := t.TempDir()
		writeExampleFile(t, filepath.Join(dir, "examples", "default.yaml"))

		examples, err := render.ChartExamples(dir)
		require.NoError(t, err)
		assert.Empty(t, examples)
	})

	t.Run("nested values", func(t *testing.T) {
		dir := t.TempDir()
		writeExampleFile(t, filepath.Join(dir, "examples", "default", "values.yaml"))

		examples, err := render.ChartExamples(dir)
		require.NoError(t, err)
		require.Len(t, examples, 1)
		assert.Equal(t, "default", examples[0].Name)
		assert.Equal(t, render.ExampleValues, examples[0].Kind)
	})

	t.Run("nested deployment", func(t *testing.T) {
		dir := t.TempDir()
		writeExampleFile(t, filepath.Join(dir, "examples", "advanced", "compose.yaml"))

		examples, err := render.ChartExamples(dir)
		require.NoError(t, err)
		require.Len(t, examples, 1)
		assert.Equal(t, "advanced", examples[0].Name)
		assert.Equal(t, render.ExampleDeployment, examples[0].Kind)
	})

	t.Run("both kinds in one chart, sorted by name", func(t *testing.T) {
		dir := t.TempDir()
		writeExampleFile(t, filepath.Join(dir, "examples", "zeta", "compose.yaml"))
		writeExampleFile(t, filepath.Join(dir, "examples", "alpha", "values.yaml"))
		writeExampleFile(t, filepath.Join(dir, "examples", "mid", "compose.yaml"))

		examples, err := render.ChartExamples(dir)
		require.NoError(t, err)
		require.Len(t, examples, 3)
		assert.Equal(t, "alpha", examples[0].Name)
		assert.Equal(t, render.ExampleValues, examples[0].Kind)
		assert.Equal(t, "mid", examples[1].Name)
		assert.Equal(t, render.ExampleDeployment, examples[1].Kind)
		assert.Equal(t, "zeta", examples[2].Name)
		assert.Equal(t, render.ExampleDeployment, examples[2].Kind)
	})

	t.Run("flat file next to same-named directory is ignored", func(t *testing.T) {
		dir := t.TempDir()
		writeExampleFile(t, filepath.Join(dir, "examples", "default.yaml"))
		writeExampleFile(t, filepath.Join(dir, "examples", "default", "compose.yaml"))

		examples, err := render.ChartExamples(dir)
		require.NoError(t, err)
		require.Len(t, examples, 1)
		assert.Equal(t, "default", examples[0].Name)
		assert.Equal(t, render.ExampleDeployment, examples[0].Kind)
	})

	t.Run("both files in one directory is an error", func(t *testing.T) {
		dir := t.TempDir()
		writeExampleFile(t, filepath.Join(dir, "examples", "default", "values.yaml"))
		writeExampleFile(t, filepath.Join(dir, "examples", "default", "compose.yaml"))

		_, err := render.ChartExamples(dir)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "both values.yaml and compose.yaml")
	})

	t.Run("examples dir absent", func(t *testing.T) {
		examples, err := render.ChartExamples(t.TempDir())
		require.NoError(t, err)
		assert.Empty(t, examples)
	})

	t.Run("examples dir empty", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "examples"), 0o750))

		examples, err := render.ChartExamples(dir)
		require.NoError(t, err)
		assert.Empty(t, examples)
	})

	t.Run("nested dir with neither file is an error", func(t *testing.T) {
		dir := t.TempDir()
		writeExampleFile(t, filepath.Join(dir, "examples", "typo", "value.yaml"))

		_, err := render.ChartExamples(dir)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "neither values.yaml nor compose.yaml")
	})

	t.Run("extra sibling files are ignored", func(t *testing.T) {
		dir := t.TempDir()
		writeExampleFile(t, filepath.Join(dir, "examples", "default", "values.yaml"))
		writeExampleFile(t, filepath.Join(dir, "examples", "default", "README.md"))
		writeExampleFile(t, filepath.Join(dir, "examples", "NOTES.txt"))

		examples, err := render.ChartExamples(dir)
		require.NoError(t, err)
		require.Len(t, examples, 1)
		assert.Equal(t, "default", examples[0].Name)
	})
}
