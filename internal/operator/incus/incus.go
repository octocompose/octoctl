package incus

import (
	"context"
	"os"
	"os/exec"
	"strings"

	"github.com/octocompose/octoctl/internal/octo"
)

const binName = "incus-compose"

var classOverrides = map[string]octo.Class{
	"healthd":      octo.ClassDirect,
	"dns":          octo.ClassDirect,
	"self-update":  octo.ClassDirect,
	"backup":       octo.ClassRuntime,
	"restore":      octo.ClassRuntime,
	"list":         octo.ClassRuntime,
	"port-forward": octo.ClassRuntime,
	"incus":        octo.ClassRuntime,
}

// Operator drives incus-compose.
type Operator struct {
	eng *octo.Engine
}

// New constructs an incus-compose operator bound to eng.
func New(eng *octo.Engine) *Operator {
	return &Operator{eng: eng}
}

// Name returns "incus".
func (o *Operator) Name() string {
	return "incus"
}

// Available reports whether incus-compose is installed and its daemon is reachable.
func (o *Operator) Available(ctx context.Context) bool {
	_, err := exec.LookPath(binName)
	if err != nil {
		return false
	}

	_, err = octo.ExecOutput(ctx, o.eng.Cwd, nil, binName, "ls", "-q")
	return err == nil
}

// Exists reports whether project already exists on incus-compose.
func (o *Operator) Exists(ctx context.Context, project string, target string) (bool, error) {
	extraEnv, err := o.targetEnv(target)
	if err != nil {
		return false, err
	}

	out, err := octo.ExecOutput(ctx, o.eng.Cwd, extraEnv, binName, "ls", "--all", "--format", "json")
	if err != nil {
		return false, err
	}

	return octo.ProjectExistsInJSON(out, project)
}

// Init prompts for the Incus remote and persists it under TargetDir(target).
func (o *Operator) Init(_ context.Context, target string) error {
	remote, err := o.eng.PromptLine("Incus remote", "local")
	if err != nil {
		return err
	}
	if remote == "" || remote == "local" {
		return nil
	}

	return octo.WriteVar(o.eng.TargetDir(target), "remote", remote)
}

// Run classifies eng.Args, renders if needed, and invokes incus-compose.
func (o *Operator) Run(ctx context.Context, target string) error {
	_, class := octo.ClassifyArgs(o.eng.Args, classOverrides)

	composeFiles := o.eng.Files
	var err error
	if len(composeFiles) == 0 {
		switch class {
		case octo.ClassDeploy, octo.ClassRender:
			var res octo.RenderResult
			res, err = o.eng.Render(ctx, target)
			composeFiles = res.Files()
		case octo.ClassRuntime:
			var res octo.RenderResult
			res, err = o.eng.EnsureRendered(ctx, target)
			composeFiles = res.Files()
		case octo.ClassDirect, octo.ClassHelp, octo.ClassVersion:
		}
		if err != nil {
			return err
		}
	}

	extraEnv, err := o.targetEnv(target)
	if err != nil {
		return err
	}

	argv := make([]string, 0, len(o.eng.Args)+2*len(composeFiles)+4)
	for _, f := range composeFiles {
		argv = append(argv, "-f", f)
	}
	// incus-compose resolves ${VAR} interpolation and environment: secret
	// sources from the project environment only with --os-env; octoctl hands
	// decrypted secrets to the engine through the process environment.
	if len(composeFiles) > 0 && !osEnvFlag(o.eng.Args) {
		argv = append(argv, "--os-env")
	}
	stream := o.eng.StreamProgress && o.eng.Progress != nil && octo.SupportsJSONProgress(o.eng.Args)
	if stream {
		argv = append(argv, "--progress=json")
	}
	// incus-compose only exposes version as a subcommand and rejects --version/-v.
	if class == octo.ClassVersion && len(o.eng.Args) == 1 && (o.eng.Args[0] == "--version" || o.eng.Args[0] == "-v") {
		argv = append(argv, "version")
	} else {
		argv = append(argv, o.eng.Args...)
	}

	if stream {
		return o.eng.ExecWithStderr(ctx, o.eng.Cwd, extraEnv, octo.StreamJSONProgress(o.eng.Progress, o.eng.ProgressParent), binName, argv...)
	}

	return o.eng.Exec(ctx, o.eng.Cwd, extraEnv, binName, argv...)
}

// osEnvFlag reports whether args already carry incus-compose's --os-env/-E
// flag, so an explicit user choice is never duplicated or overridden.
func osEnvFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--os-env" || arg == "-E" || strings.HasPrefix(arg, "--os-env=") {
			return true
		}
	}

	return false
}

func (o *Operator) targetEnv(target string) ([]string, error) {
	remote, err := o.ContextName(context.Background(), target)
	if err != nil || remote == "" {
		return nil, err
	}
	if v, envSet := os.LookupEnv("INCUS_REMOTE"); envSet && v != "" {
		return nil, nil
	}
	return []string{"INCUS_REMOTE=" + remote}, nil
}

// ContextName returns the incus remote for the target, honoring INCUS_REMOTE and defaulting to "local".
func (o *Operator) ContextName(_ context.Context, target string) (string, error) {
	if envRemote, _ := os.LookupEnv("INCUS_REMOTE"); envRemote != "" {
		return envRemote, nil
	}
	remote, err := octo.ReadVar(o.eng.TargetDir(target), "remote")
	if err != nil {
		return "", err
	}
	if remote == "" {
		return "local", nil
	}

	return remote, nil
}
