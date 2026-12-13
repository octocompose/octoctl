package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
)

const (
	gettingStartedDocPath = "../../docs/root/getting-started.md"
	envE2EHeavy           = "OCTOCTL_TEST_E2E_HEAVY"
)

type docBlock struct {
	tag  string
	lang string
	body string
}

// parseDocTestBlocks extracts fenced code blocks immediately preceded by an
// HTML comment of the form "<!-- doctest:<tag> -->".
func parseDocTestBlocks(markdown []byte) []docBlock {
	var blocks []docBlock
	var pendingTag string
	var inFence bool
	var cur docBlock
	var body strings.Builder

	scanner := bufio.NewScanner(bytes.NewReader(markdown))
	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)

		if inFence {
			if strings.HasPrefix(trimmed, "```") {
				cur.body = body.String()
				blocks = append(blocks, cur)
				inFence = false
				cur = docBlock{}
				body.Reset()
				continue
			}
			body.WriteString(line)
			body.WriteByte('\n')
			continue
		}

		if strings.HasPrefix(trimmed, "<!--") && strings.HasSuffix(trimmed, "-->") {
			inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(trimmed, "<!--"), "-->"))
			tag, ok := strings.CutPrefix(inner, "doctest:")
			if ok {
				pendingTag = strings.TrimSpace(tag)
			}
			continue
		}

		if trimmed == "" {
			continue
		}

		if strings.HasPrefix(trimmed, "```") {
			if pendingTag != "" {
				inFence = true
				cur = docBlock{
					tag:  pendingTag,
					lang: strings.TrimSpace(strings.TrimPrefix(trimmed, "```")),
				}
				pendingTag = ""
			}
			continue
		}

		pendingTag = ""
	}

	return blocks
}

// extractBashCommands splits a fenced bash snippet into argv slices, dropping
// blank lines and comments and splitting "&&" chains.
func extractBashCommands(body string) [][]string {
	var cmds [][]string
	scanner := bufio.NewScanner(strings.NewReader(body))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Strip trailing inline comments preceded by whitespace.
		idx := strings.Index(line, " #")
		if idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		for _, part := range strings.Split(line, "&&") {
			fields := strings.Fields(strings.TrimSpace(part))
			if len(fields) > 0 {
				cmds = append(cmds, fields)
			}
		}
	}

	return cmds
}

func loadGettingStartedBlocks(t *testing.T) []docBlock {
	t.Helper()

	data, err := os.ReadFile(gettingStartedDocPath)
	require.NoError(t, err)

	blocks := parseDocTestBlocks(data)
	require.NotEmpty(t, blocks, "expected doctest-marked blocks in %s", gettingStartedDocPath)
	return blocks
}

func blocksByTag(blocks []docBlock, tag string) []docBlock {
	var out []docBlock
	for _, b := range blocks {
		if b.tag == tag {
			out = append(out, b)
		}
	}
	return out
}

func commandsForTag(blocks []docBlock, tag string) [][]string {
	var cmds [][]string
	for _, b := range blocksByTag(blocks, tag) {
		cmds = append(cmds, extractBashCommands(b.body)...)
	}
	return cmds
}

func writeDocFiles(t *testing.T, dir string, blocks []docBlock) {
	t.Helper()

	for _, b := range blocks {
		rel, ok := strings.CutPrefix(b.tag, "file ")
		if !ok {
			continue
		}
		dest := filepath.Join(dir, filepath.FromSlash(strings.TrimSpace(rel)))
		err := os.MkdirAll(filepath.Dir(dest), 0o750)
		require.NoError(t, err)
		err = os.WriteFile(dest, []byte(b.body), 0o600)
		require.NoError(t, err)
	}
}

// writeLocalChartsGlobalConfig writes a temporary global octoctl config that
// rewrites github.com/octocompose/charts to the sibling ../charts repo when
// present, allowing offline verification of the chart walkthrough.
func writeLocalChartsGlobalConfig(t *testing.T) string {
	t.Helper()

	chartsRepo, err := filepath.Abs("../../../charts")
	if err != nil {
		return ""
	}
	_, statErr := os.Stat(filepath.Join(chartsRepo, ".git"))
	if statErr != nil {
		return ""
	}

	// A checkout with no commits cannot be cloned, which is how this sibling
	// repository looks mid-setup.
	if !git.HasCommit(context.Background(), chartsRepo, "HEAD") {
		return ""
	}

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	content := fmt.Sprintf("octoctl:\n  repos:\n    rewrite:\n      github.com/octocompose/charts: %s\n", filepath.ToSlash(chartsRepo))
	err = os.WriteFile(cfgPath, []byte(content), 0o600)
	require.NoError(t, err)
	return cfgPath
}

type docRunner struct {
	t                *testing.T
	cwd              string
	globalConfigPath string
	stdin            string
	skipEngineUp     bool
}

func (r *docRunner) execCommands(ctx context.Context, cmds [][]string) (lastOut string) {
	r.t.Helper()

	for _, argv := range cmds {
		require.NotEmpty(r.t, argv)

		switch argv[0] {
		case "cd":
			require.Len(r.t, argv, 2, "unexpected cd command: %v", argv)
			r.cwd = filepath.Join(r.cwd, filepath.FromSlash(argv[1]))
		case "octoctl":
			args := normalizeDocArgs(argv[1:])
			if r.skipEngineUp && len(args) > 0 && args[0] == "up" {
				r.t.Logf("skipping %v (set %s=1 to run full chart up)", argv, envE2EHeavy)
				continue
			}

			var out, errBuf bytes.Buffer
			eng := octo.NewEngine(r.cwd, args)
			eng.GlobalConfigPath = r.globalConfigPath
			eng.Out = &out
			eng.Err = &errBuf
			if len(args) >= 2 && args[0] == "octo" && args[1] == "init" {
				eng.In = strings.NewReader(r.stdin)
			}

			err := run(ctx, eng)
			if err != nil && errBuf.Len() > 0 {
				r.t.Logf("stderr for %v:\n%s", argv, errBuf.String())
			}
			require.NoError(r.t, err, "doc command failed: %v", argv)
			lastOut = out.String()
		default:
			r.t.Fatalf("unsupported command in doctest block: %v", argv)
		}
	}

	return lastOut
}

// normalizeDocArgs keeps doc commands non-blocking in automated runs (e.g.
// stripping -f from "logs -f" so the command exits after printing logs).
func normalizeDocArgs(args []string) []string {
	if len(args) == 0 || args[0] != "logs" {
		return args
	}

	out := make([]string, 0, len(args))
	for _, a := range args {
		if a == "-f" || a == "--follow" {
			continue
		}
		out = append(out, a)
	}
	return out
}

// TestDocGettingStartedOffline verifies that getting-started.md has valid
// doctest blocks and that its offline commands (standalone config validate/show
// and chart init + config validate against the sibling charts repo) succeed.
func TestDocGettingStartedOffline(t *testing.T) {
	blocks := loadGettingStartedBlocks(t)

	versionCmds := commandsForTag(blocks, "version")
	standaloneCmds := commandsForTag(blocks, "standalone")
	chartCmds := commandsForTag(blocks, "chart")

	require.NotEmpty(t, versionCmds, "expected version block")
	require.NotEmpty(t, standaloneCmds, "expected standalone block")
	require.NotEmpty(t, chartCmds, "expected chart block")

	t.Run("standalone config validate and show", func(t *testing.T) {
		t.Setenv("OCTOCOMPOSE_OPERATOR", "docker")

		dir := filepath.Join(t.TempDir(), "octoctl-doc-"+randHex(4))
		err := os.MkdirAll(dir, 0o750)
		require.NoError(t, err)
		writeDocFiles(t, dir, blocks)

		var offlineCmds [][]string
		for _, cmd := range standaloneCmds {
			if len(cmd) >= 2 && cmd[0] == "octoctl" && cmd[1] == "octo" {
				offlineCmds = append(offlineCmds, cmd)
			}
		}
		require.NotEmpty(t, offlineCmds)

		runner := &docRunner{t: t, cwd: dir}
		out := runner.execCommands(context.Background(), offlineCmds)
		assert.Contains(t, out, "docker.io/library/alpine:3.20")
	})

	t.Run("chart init and validate", func(t *testing.T) {
		globalCfg := writeLocalChartsGlobalConfig(t)
		if globalCfg == "" {
			t.Skip("sibling ../charts repository not present, or has no commits")
		}

		id, err := age.GenerateHybridIdentity()
		require.NoError(t, err)

		t.Setenv("OCTOCOMPOSE_OPERATOR", "docker")
		t.Setenv("OCTOCOMPOSE_CACHE_DIR", t.TempDir())
		t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", id.Recipient().String())
		t.Setenv("OCTOCOMPOSE_AGE_KEY", id.String())

		dir := t.TempDir()
		project := "octoctl-doc-penpot-" + randHex(4)
		// Prompts: trust signers, format, project name, docker context, prefix,
		// public_uri, then admin_console, mcp, exporter and smtp.enabled (default no).
		stdin := strings.Join([]string{
			"y",
			"yaml",
			project,
			"",
			"",
			"https://penpot.example.com",
			"",
			"",
			"",
			"",
		}, "\n") + "\n"

		runner := &docRunner{
			t:                t,
			cwd:              dir,
			globalConfigPath: globalCfg,
			stdin:            stdin,
			skipEngineUp:     true,
		}
		runner.execCommands(context.Background(), chartCmds)
		assert.FileExists(t, filepath.Join(dir, "my-penpot", "compose.yaml"))
		assert.FileExists(t, filepath.Join(dir, "my-penpot", "octocompose", "secrets", "penpot_secret_key.age"))
	})
}

// TestE2EDocGettingStarted extracts commands from docs/root/getting-started.md
// and runs them against every available Compose operator.
func TestE2EDocGettingStarted(t *testing.T) {
	skipE2E(t)

	blocks := loadGettingStartedBlocks(t)
	ops := e2eOperators(t)

	for _, op := range ops {
		t.Run(op.Name(), func(t *testing.T) {
			if op.Name() == "podman" {
				ensurePodmanSocket(t)
			}

			t.Setenv("OCTOCOMPOSE_OPERATOR", op.Name())

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()

			t.Run("version", func(t *testing.T) {
				runner := &docRunner{t: t, cwd: t.TempDir()}
				out := runner.execCommands(ctx, commandsForTag(blocks, "version"))
				assert.Contains(t, out, "octoctl")
			})

			t.Run("standalone", func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "octoctl-doc-"+randHex(4))
				err := os.MkdirAll(dir, 0o750)
				require.NoError(t, err)
				writeDocFiles(t, dir, blocks)

				t.Cleanup(func() {
					eng := octo.NewEngine(dir, []string{"down"})
					eng.GlobalConfigPath = ""
					_ = run(context.Background(), eng)
				})

				runner := &docRunner{t: t, cwd: dir}
				runner.execCommands(ctx, commandsForTag(blocks, "standalone"))
			})

			t.Run("chart", func(t *testing.T) {
				id, err := age.GenerateHybridIdentity()
				require.NoError(t, err)

				t.Setenv("OCTOCOMPOSE_CACHE_DIR", t.TempDir())
				t.Setenv("OCTOCOMPOSE_AGE_RECIPIENTS", id.Recipient().String())
				t.Setenv("OCTOCOMPOSE_AGE_KEY", id.String())

				globalCfg := writeLocalChartsGlobalConfig(t)
				dir := t.TempDir()
				project := "octoctl-doc-penpot-" + randHex(4)
				stdin := strings.Join([]string{
					"y",
					"yaml",
					project,
					"",
					"",
					"https://penpot.example.com",
					"",
					"",
					"",
					"",
				}, "\n") + "\n"

				runHeavy := os.Getenv(envE2EHeavy) != ""
				if runHeavy {
					t.Cleanup(func() {
						eng := octo.NewEngine(filepath.Join(dir, "my-penpot"), []string{"down"})
						eng.GlobalConfigPath = globalCfg
						_ = run(context.Background(), eng)
					})
				}

				runner := &docRunner{
					t:                t,
					cwd:              dir,
					globalConfigPath: globalCfg,
					stdin:            stdin,
					skipEngineUp:     !runHeavy,
				}
				runner.execCommands(ctx, commandsForTag(blocks, "chart"))
			})
		})
	}
}
