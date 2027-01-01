package octo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/octocompose/octo/progress"
	"golang.org/x/term"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/shared"
)

// Operator drives a single Compose engine; constructed with *Engine via operator.NewOperator.
type Operator interface {
	// Name returns the operator identifier ("incus", "podman", "docker").
	Name() string

	// Available reports whether the engine binary is installed and reachable.
	Available(ctx context.Context) bool

	// Exists reports whether project already exists on this engine (target may be "").
	Exists(ctx context.Context, project string, target string) (bool, error)

	// Init prompts via Engine I/O for engine-specific target vars and writes them under TargetDir(target).
	Init(ctx context.Context, target string) error

	// Renders reports whether cmd needs a fresh render; others use the last build.
	Renders(cmd string) bool

	// Complete writes the engine's own shell completion for Engine.Args, as
	// token:description lines.
	Complete(ctx context.Context, target string) error

	// Run parses Engine.Args, renders via Engine, and invokes the engine CLI.
	Run(ctx context.Context, target string) error

	// ContextName returns the operator's connection context for the target
	// (incus remote, docker context, podman connection),
	// honoring env overrides, or the operator default when unset.
	ContextName(ctx context.Context, target string) (string, error)
}

// Backup is an optional Operator capability for engines that support volume backups.
type Backup interface {
	// Create snapshots the target's data volumes.
	Create(ctx context.Context, target string, args ...string) error

	// Restore replaces the target's data volumes from a backup.
	Restore(ctx context.Context, target string, args ...string) error

	// List prints the target's available backups.
	List(ctx context.Context, target string, args ...string) error

	// Verify checks that a backup's restore points are intact.
	Verify(ctx context.Context, target string, args ...string) error

	// Delete removes a backup or prunes old backups.
	Delete(ctx context.Context, target string, args ...string) error
}

// Engine holds working directory, argv, I/O streams, and render state for an octoctl run.
type Engine struct {
	Cwd              string
	Args             []string
	In               io.Reader
	Out              io.Writer
	Err              io.Writer
	Progress         progress.Processor
	StreamProgress   bool
	ProgressParent   string
	GlobalConfigPath string
	CacheDir         string

	// RenderFunc is the injected render step; cmd wires render.Build in, so
	// the engine itself never imports the renderer. Nil means no render step.
	RenderFunc RenderFunc

	// RuntimeExtensions names the extensions this octoctl was built with;
	// charts gate on them through octoctl.extensions and @hasExtension.
	RuntimeExtensions []string

	// BuildDir is the directory the render step writes under; empty means the
	// live builds/<target> dir. Upgrade steps set it to a staging dir.
	BuildDir string

	// Manual marks the render as a manual run (octo upgrade --force), making the
	// "manual" when-predicate true. Clones start without it.
	Manual bool

	// StepContexts carries per-chart version context for renders through
	// this engine (octo upgrade steps), keyed by raw chart ref. Clones start
	// without them.
	StepContexts map[string]shared.StepContext

	// Files overrides the render: when set, the operator passes these compose
	// files instead of rendering or reading a build. Lifecycle steps set it.
	Files []string

	// contextResolver resolves the connection context for feature gating; the
	// caller sets it from the resolved operator before rendering.
	contextResolver func(ctx context.Context, target string) (string, error)

	// envSecrets holds decrypted environment: secrets as KEY=VAL entries,
	// filtered against the process environment by SetEnvSecrets.
	envSecrets []string

	// renderInfo holds the latest render's info messages for printing after a
	// successful deploy.
	renderInfo []string
}

// NewEngine constructs an Engine with default standard I/O streams.
func NewEngine(cwd string, args []string) *Engine {
	globalPath, _ := config.GlobalConfigPath()

	return &Engine{
		Cwd:              cwd,
		Args:             args,
		In:               os.Stdin,
		Out:              os.Stdout,
		Err:              os.Stderr,
		GlobalConfigPath: globalPath,
	}
}

// Clone returns an engine for another working directory and argv, carrying the
// process-wide settings of e and dropping the state of the run it came from.
func (e *Engine) Clone(cwd string, args []string) *Engine {
	return &Engine{
		Cwd:               cwd,
		Args:              args,
		In:                e.In,
		Out:               e.Out,
		Err:               e.Err,
		Progress:          e.Progress,
		StreamProgress:    e.StreamProgress,
		ProgressParent:    e.ProgressParent,
		GlobalConfigPath:  e.GlobalConfigPath,
		CacheDir:          e.CacheDir,
		RenderFunc:        e.RenderFunc,
		RuntimeExtensions: slices.Clone(e.RuntimeExtensions),
	}
}

// TargetDir returns octocompose/targets/<target> under e.Cwd (or "" if target is empty).
func (e *Engine) TargetDir(target string) string {
	if target == "" {
		return ""
	}

	return filepath.Join(e.Cwd, shared.DeploymentDir, shared.TargetsDir, target)
}

// SetEnvSecrets records decrypted environment: secrets as KEY=VAL entries for
// operator execs. A variable already present in the process environment keeps
// its value; a warning is written to e.Err.
func (e *Engine) SetEnvSecrets(envSecrets map[string]string) {
	e.envSecrets = nil
	if len(envSecrets) == 0 {
		return
	}

	present := make(map[string]bool)
	for _, kv := range os.Environ() {
		name, _, ok := strings.Cut(kv, "=")
		if ok {
			present[name] = true
		}
	}

	for _, name := range slices.Sorted(maps.Keys(envSecrets)) {
		if present[name] {
			_, _ = fmt.Fprintf(e.Err, "warning: %s is already set; keeping the environment value instead of the managed secret\n", name)
			continue
		}
		e.envSecrets = append(e.envSecrets, name+"="+envSecrets[name])
	}
}

// RenderFunc is the engine's injected render step; cmd wires render.Build in.
type RenderFunc func(ctx context.Context, opts RenderOptions) (RenderResult, error)

// RenderOptions carries what the render step reads from the engine.
type RenderOptions struct {
	Cwd              string
	Target           string
	GlobalConfigPath string
	CacheDir         string
	// ContextResolver returns the operator's connection context (incus remote,
	// docker context, etc.) for the target, used for feature gating. Nil means
	// no features are active.
	ContextResolver func(ctx context.Context, target string) (string, error)
	// BuildDir is the directory to write the build under; empty means live.
	BuildDir          string
	RuntimeExtensions []string
	// Manual and StepContexts carry the when-predicate context for this
	// render; see the Engine fields of the same name.
	Manual       bool
	StepContexts map[string]shared.StepContext
}

// RenderResult is what the render step hands back to the engine.
type RenderResult struct {
	// Project is the rendered Compose project name, for engine probes.
	Project     string
	ComposeFile string
	// Overlays are the feature overlay paths, sorted by feature name; they
	// follow ComposeFile in every engine invocation.
	Overlays   []string
	EnvSecrets map[string]string
	// BuildDir is the target dir the render wrote the build under.
	BuildDir string
	// Steps are the resolved lifecycle steps, in phase order then run order.
	Steps        []Step
	Warnings     []string
	Deprecations []string
	Info         []string
}

// Files lists the compose files to pass to the engine: the base file first, then
// the overlays.
func (r RenderResult) Files() []string {
	files := make([]string, 0, 1+len(r.Overlays))
	files = append(files, r.ComposeFile)
	files = append(files, r.Overlays...)

	return files
}

// Step is one resolved lifecycle step: the phase it belongs to, the address it
// is declared under, and the service that runs it.
type Step struct {
	Phase   string
	Address string
	Service string
}

// PhaseFile is the render's output for one phase, beside the project dir.
func (r RenderResult) PhaseFile(phase string) string {
	return filepath.Join(r.BuildDir, "octo_phases", phase+".yaml")
}

// StepResult is the outcome of one attempted lifecycle step.
type StepResult struct {
	Address string
	Ok      bool
	Exit    int // -1 when the step returned no exit code
	Output  string
}

// RunPhaseOptions is what one RunPhase call reads beyond the phase itself.
// The zero value streams steps as before: no capture, stop at the first
// failure.
type RunPhaseOptions struct {
	NoDeps    bool
	KeepGoing bool
	// Results receives one StepResult per attempted step, output included,
	// and is closed before RunPhase returns. Nil disables capture entirely.
	// The caller sizes it for the phase's steps so sends never block.
	Results chan<- StepResult
}

// RunPhase runs one lifecycle phase's steps in order. When opts.Results is
// non-nil each attempted step's outcome is captured, output included, and sent
// on it while still streaming to the engine's Out/Err; a nil channel leaves
// the stream untouched. The error is the first failure, %w-wrapped unless
// keepGoing, which returns a plain count so an aggregated run never propagates
// a step's exit code.
func (e *Engine) RunPhase(ctx context.Context, target string, op Operator, res RenderResult, phase string, opts RunPhaseOptions) error {
	if opts.Results != nil {
		defer close(opts.Results)
	}

	args, files, out, errW := e.Args, e.Files, e.Out, e.Err
	defer func() {
		e.Args = args
		e.Files = files
		e.Out = out
		e.Err = errW
	}()

	ran, failed := 0, 0
	for _, step := range res.Steps {
		if step.Phase != phase {
			continue
		}
		ran++

		e.Args = []string{"run", "--rm"}
		if opts.NoDeps {
			e.Args = append(e.Args, "--no-deps")
		}
		e.Args = append(e.Args, step.Service)
		e.Files = append(res.Files(), res.PhaseFile(phase))

		var buf bytes.Buffer
		if opts.Results != nil {
			e.Out = io.MultiWriter(out, &buf)
			e.Err = io.MultiWriter(errW, &buf)
		}

		err := op.Run(ctx, target)
		e.Out = out
		e.Err = errW

		if opts.Results != nil {
			exit := 0
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				exit = exitErr.ExitCode()
			} else if err != nil {
				exit = -1
			}
			opts.Results <- StepResult{Address: step.Address, Ok: err == nil, Exit: exit, Output: buf.String()}
		}
		if err == nil {
			continue
		}

		failed++
		if !opts.KeepGoing {
			return fmt.Errorf("%s step %s (%s in %s): %w", phase, step.Address, step.Service, res.PhaseFile(phase), err)
		}
	}

	if failed > 0 {
		return fmt.Errorf("%d of %d %s steps failed", failed, ran, phase)
	}

	return nil
}

// SetContextResolver registers the resolved operator's context resolver for feature gating.
func (e *Engine) SetContextResolver(f func(ctx context.Context, target string) (string, error)) {
	e.contextResolver = f
}

// Render runs the injected render step for target, records its decrypted
// environment: secrets for operator execs, and returns the build it produced.
func (e *Engine) Render(ctx context.Context, target string) (RenderResult, error) {
	if e.RenderFunc == nil {
		return RenderResult{}, ErrNoRenderStep
	}

	res, err := e.RenderFunc(ctx, RenderOptions{
		Cwd:               e.Cwd,
		Target:            target,
		GlobalConfigPath:  e.GlobalConfigPath,
		CacheDir:          e.CacheDir,
		ContextResolver:   e.contextResolver,
		BuildDir:          e.BuildDir,
		RuntimeExtensions: e.RuntimeExtensions,
		Manual:            e.Manual,
		StepContexts:      e.StepContexts,
	})
	if err != nil {
		return RenderResult{}, err
	}

	e.SetEnvSecrets(res.EnvSecrets)
	e.renderInfo = slices.Clone(res.Info)

	return res, nil
}

// RenderInfo returns the info messages recorded by the latest Render call.
func (e *Engine) RenderInfo() []string {
	return e.renderInfo
}

// ComposeFiles returns the files the command in Args runs with: a fresh render if
// renders accepts the command, otherwise the last build. Help, version and a
// directory without a project get none.
func (e *Engine) ComposeFiles(ctx context.Context, target string, renders func(cmd string) bool) ([]string, error) {
	if len(e.Files) > 0 {
		return e.Files, nil
	}

	cmd, help := FindCommand(e.Args, renders)
	if help || cmd == "help" || cmd == "version" {
		return nil, nil
	}

	render := e.Render
	if !renders(cmd) {
		_, err := config.Discover(e.Cwd, "")
		if errors.Is(err, config.ErrNotFound) {
			return nil, nil
		}
		render = e.EnsureRendered
	}
	res, err := render(ctx, target)
	if err != nil {
		return nil, err
	}

	return res.Files(), nil
}

// EnsureRendered returns the build on disk if present, or calls Render.
// A build read from disk carries no lifecycle steps: only a render resolves them.
func (e *Engine) EnsureRendered(ctx context.Context, target string) (RenderResult, error) {
	res, err := e.lastBuild(target)
	if err != nil {
		return RenderResult{}, err
	}
	if res.ComposeFile != "" {
		hasEnv, scanErr := HasEnvSecrets(res.ComposeFile)
		if scanErr != nil {
			return RenderResult{}, scanErr
		}
		// environment: secrets are decrypted per invocation, so they need a
		// fresh render instead of the build.
		if !hasEnv {
			return res, nil
		}
	}

	return e.Render(ctx, target)
}

// lastBuild returns the build on disk, or an empty result if there is none or
// more than one.
func (e *Engine) lastBuild(target string) (RenderResult, error) {
	if target == "" {
		return RenderResult{}, nil
	}
	targetDir := filepath.Join(e.Cwd, "builds", target)
	if e.BuildDir != "" {
		targetDir = e.BuildDir
	}
	entries, err := os.ReadDir(targetDir)
	if err != nil {
		return RenderResult{}, nil //nolint:nilerr // no build yet
	}

	var found string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		candidate := filepath.Join(targetDir, entry.Name(), "compose.yaml")
		info, statErr := os.Stat(candidate)
		if statErr == nil && !info.IsDir() {
			if found != "" {
				return RenderResult{}, nil
			}
			found = candidate
		}
	}
	if found == "" {
		return RenderResult{}, nil
	}

	files, err := buildFiles(found)
	if err != nil {
		return RenderResult{}, err
	}

	return RenderResult{
		Project:     filepath.Base(filepath.Dir(files[0])),
		ComposeFile: files[0],
		Overlays:    files[1:],
		BuildDir:    targetDir,
	}, nil
}

// buildFiles lists a build's compose files: the base compose file plus the
// feature overlays (compose.*.yaml) beside it, overlays sorted by name.
func buildFiles(composePath string) ([]string, error) {
	dir := filepath.Dir(composePath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("listing build dir %s: %w", dir, err)
	}

	var overlays []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || name == "compose.yaml" || !strings.HasPrefix(name, "compose.") || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		overlays = append(overlays, filepath.Join(dir, name))
	}
	slices.Sort(overlays)

	files := make([]string, 0, 1+len(overlays))
	files = append(files, composePath)
	files = append(files, overlays...)
	return files, nil
}

// FindCommand returns the engine command in args, and whether args ask for help
// instead of running it. A command accepted by renders is found behind any flag.
func FindCommand(args []string, renders func(cmd string) bool) (string, bool) {
	end := slices.Index(args, "--")
	if end != -1 {
		args = args[:end]
	}

	cmdIdx := -1
	afterFlag := false
	version := false
	for i, arg := range args {
		if arg == "-h" || arg == "--help" {
			if cmdIdx == -1 {
				return "", true
			}
			return args[cmdIdx], true
		}
		if arg == "-v" || arg == "--version" {
			// Engines ignore it when a command follows.
			version = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			afterFlag = !strings.Contains(arg, "=")
			continue
		}

		found := !afterFlag || (renders != nil && renders(arg))
		if found || cmdIdx == -1 {
			cmdIdx = i
		}
		if found {
			break
		}
		// After a flag this may be its value, so keep looking.
		afterFlag = false
	}
	if cmdIdx == -1 {
		if version {
			return "version", false
		}
		return "", true
	}

	for _, arg := range args[cmdIdx+1:] {
		if arg == "-h" || arg == "--help" {
			return args[cmdIdx], true
		}
		if !strings.HasPrefix(arg, "-") {
			// Help behind another word may be for a program in the container.
			break
		}
	}

	return args[cmdIdx], false
}

// Interactive reports whether e.In is a terminal. Non-file readers (test
// strings) count as interactive so tests can drive prompts; a pipe or /dev/null does not.
func (e *Engine) Interactive() bool {
	f, ok := e.In.(*os.File)
	if !ok {
		return true
	}
	return term.IsTerminal(int(f.Fd()))
}

// PromptSecret prompts for one line without echoing it when e.In is a terminal.
func (e *Engine) PromptSecret(label string) (string, error) {
	f, ok := e.In.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return e.PromptLine(label, "")
	}

	_, err := fmt.Fprintf(e.Out, "%s: ", label)
	if err != nil {
		return "", err
	}
	val, err := term.ReadPassword(int(f.Fd()))
	_, _ = fmt.Fprintln(e.Out)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", label, err)
	}

	return strings.TrimSpace(string(val)), nil
}

// PromptLine writes a prompt to e.Out and reads one trimmed line from e.In, falling back to defaultVal.
// When options are given (e.g. the branches of a CUE string disjunction), they are shown as (a|b|c).
func (e *Engine) PromptLine(label string, defaultVal string, options ...string) (string, error) {
	_, err := fmt.Fprintf(e.Out, "%s", label)
	if err != nil {
		return "", err
	}
	if len(options) > 0 {
		quoted := make([]string, len(options))
		for i, o := range options {
			quoted[i] = strconv.Quote(o)
		}
		_, err := fmt.Fprintf(e.Out, " (%s)", strings.Join(quoted, "|"))
		if err != nil {
			return "", err
		}
	}
	if defaultVal != "" {
		_, err := fmt.Fprintf(e.Out, " [%s]", defaultVal)
		if err != nil {
			return "", err
		}
	}
	_, err = fmt.Fprint(e.Out, ": ")
	if err != nil {
		return "", err
	}

	var buf []byte
	one := make([]byte, 1)
	for {
		n, err := e.In.Read(one)
		if n > 0 {
			if one[0] == '\n' {
				break
			}
			buf = append(buf, one[0])
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return "", err
		}
	}

	val := strings.TrimSpace(string(buf))
	if val == "" {
		return defaultVal, nil
	}

	return val, nil
}
