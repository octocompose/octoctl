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

// Class groups Compose commands by the render mode they need.
type Class string

const (
	// ClassDeploy always re-renders compose.yaml before invoking the engine (up).
	ClassDeploy Class = "deploy"
	// ClassRender always re-renders compose.yaml before invoking the engine.
	ClassRender Class = "render"
	// ClassRuntime uses an existing rendered compose.yaml or renders if missing.
	ClassRuntime Class = "runtime"
	// ClassDirect invokes the engine without a project or compose file.
	ClassDirect Class = "direct"
	// ClassHelp prints octoctl help before forwarding to the engine.
	ClassHelp Class = "help"
	// ClassVersion prints octoctl version before forwarding to the engine.
	ClassVersion Class = "version"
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

// EnsureRendered returns the build on disk if present, or calls Render.
// A build read from disk carries no lifecycle steps: only a render resolves them.
func (e *Engine) EnsureRendered(ctx context.Context, target string) (RenderResult, error) {
	if target != "" {
		targetDir := filepath.Join(e.Cwd, "builds", target)
		if e.BuildDir != "" {
			targetDir = e.BuildDir
		}
		entries, err := os.ReadDir(targetDir)
		if err == nil {
			var found string
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				candidate := filepath.Join(targetDir, entry.Name(), "compose.yaml")
				info, statErr := os.Stat(candidate)
				if statErr == nil && !info.IsDir() {
					if found != "" {
						found = ""
						break
					}
					found = candidate
				}
			}
			if found != "" {
				hasEnv, scanErr := HasEnvSecrets(found)
				if scanErr != nil {
					return RenderResult{}, scanErr
				}
				if !hasEnv {
					files, fileErr := buildFiles(found)
					if fileErr != nil {
						return RenderResult{}, fileErr
					}

					return RenderResult{
						Project:     filepath.Base(filepath.Dir(files[0])),
						ComposeFile: files[0],
						Overlays:    files[1:],
						BuildDir:    targetDir,
					}, nil
				}
				// environment: secrets are decrypted per invocation, so fall
				// through to a fresh render instead of reusing the build.
			}
		}
	}

	return e.Render(ctx, target)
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

// ClassifyArgs identifies the Compose subcommand and lifecycle Class while preserving all flags verbatim.
func ClassifyArgs(args []string, overrides map[string]Class) (string, Class) {
	if len(args) == 0 {
		return "", ClassHelp
	}

	limit := len(args)
	for i, arg := range args {
		if arg == "--" {
			limit = i
			break
		}
	}

	cmdIdx := -1
	cmdClass := ClassRuntime
	firstPositional := -1
	for i := 0; i < limit; i++ {
		arg := args[i]
		if arg == "-h" || arg == "--help" {
			if firstPositional == -1 {
				return "help", ClassHelp
			}
			continue
		}
		if arg == "-v" || arg == "--version" {
			if firstPositional == -1 {
				return "version", ClassVersion
			}
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}

		if firstPositional == -1 {
			firstPositional = i
		}
		class, ok := knownClass(arg, overrides)
		if ok {
			cmdIdx = i
			cmdClass = class
			break
		}
	}

	if cmdIdx == -1 {
		if firstPositional == -1 {
			return "", ClassHelp
		}
		cmdIdx = firstPositional
	}

	cmd := args[cmdIdx]
	for _, arg := range args[cmdIdx+1 : limit] {
		if arg == "-h" || arg == "--help" {
			return cmd, ClassDirect
		}
	}

	return cmd, cmdClass
}

// knownClasses maps the Compose subcommands octoctl classifies to their Class;
// completion enumerates the same map, so the two cannot drift.
var knownClasses = map[string]Class{
	"help":    ClassHelp,
	"version": ClassVersion,
	"ls":      ClassDirect,
	"up":      ClassDeploy,
	"build":   ClassRender,
	"create":  ClassRender,
	"pull":    ClassRender,
	"push":    ClassRender,
	"run":     ClassRender,
	"watch":   ClassRender,
	"images":  ClassRender,
	"config":  ClassRender,
	"down":    ClassRuntime,
	"stop":    ClassRuntime,
	"start":   ClassRuntime,
	"restart": ClassRuntime,
	"kill":    ClassRuntime,
	"rm":      ClassRuntime,
	"pause":   ClassRuntime,
	"unpause": ClassRuntime,
	"ps":      ClassRuntime,
	"logs":    ClassRuntime,
	"exec":    ClassRuntime,
	"top":     ClassRuntime,
	"port":    ClassRuntime,
	"cp":      ClassRuntime,
	"events":  ClassRuntime,
	"wait":    ClassRuntime,
	"attach":  ClassRuntime,
	"stats":   ClassRuntime,
}

// EngineCommands returns the Compose subcommands octoctl classifies, sorted by name.
func EngineCommands() []string {
	return slices.Sorted(maps.Keys(knownClasses))
}

func knownClass(cmd string, overrides map[string]Class) (Class, bool) {
	class, ok := overrides[cmd]
	if ok {
		return class, true
	}

	class, ok = knownClasses[cmd]
	return class, ok
}

// Interactive reports whether e.In is a terminal. Non-file readers (test
// strings) count as interactive so tests can drive prompts; piped os.Stdin does not.
func (e *Engine) Interactive() bool {
	f, ok := e.In.(*os.File)
	if !ok {
		return true
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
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
