package nerdctl

import (
	"bytes"
	"context"
	"os"
	"os/exec"

	"github.com/octocompose/octoctl/internal/octo"
)

const binName = "nerdctl"

// Operator drives nerdctl compose.
type Operator struct {
	eng *octo.Engine
}

// New constructs a nerdctl compose operator bound to eng.
func New(eng *octo.Engine) *Operator {
	return &Operator{eng: eng}
}

// Name returns "nerdctl".
func (o *Operator) Name() string {
	return "nerdctl"
}

// Available reports whether nerdctl is installed and reachable.
func (o *Operator) Available(ctx context.Context) bool {
	_, err := exec.LookPath(binName)
	if err != nil {
		return false
	}

	_, err = octo.ExecOutput(ctx, o.eng.Cwd, nil, binName, "info")
	return err == nil
}

// Exists reports whether project already exists on nerdctl compose.
func (o *Operator) Exists(ctx context.Context, project string, target string) (bool, error) {
	extraEnv, err := o.targetEnv(target)
	if err != nil {
		return false, err
	}

	out, err := octo.ExecOutput(ctx, o.eng.Cwd, extraEnv, binName,
		"ps", "-a", "--filter", "label=com.docker.compose.project="+project, "--format", "json")
	if err != nil {
		return false, err
	}

	trimmed := bytes.TrimSpace(out)
	return len(trimmed) > 2 && string(trimmed) != "[]", nil
}

// Init prompts for the nerdctl namespace and persists it under TargetDir(target).
func (o *Operator) Init(_ context.Context, target string) error {
	ns, err := o.eng.PromptLine("nerdctl namespace", "default")
	if err != nil {
		return err
	}
	if ns == "" || ns == "default" {
		return nil
	}

	return octo.WriteVar(o.eng.TargetDir(target), "namespace", ns)
}

// Run classifies eng.Args, renders if needed, fires lifecycle hooks, and invokes nerdctl compose.
func (o *Operator) Run(ctx context.Context, target string) error {
	command, class := octo.ClassifyArgs(o.eng.Args, nil)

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

	err = o.eng.Before(ctx, class, target, command)
	if err != nil {
		return err
	}

	argv := make([]string, 0, len(o.eng.Args)+2*len(composeFiles)+3)
	// nerdctl compose has no --version flag; bare nerdctl --version works.
	if class == octo.ClassVersion && len(o.eng.Args) == 1 && (o.eng.Args[0] == "--version" || o.eng.Args[0] == "-v") {
		argv = append(argv, o.eng.Args...)
	} else {
		argv = append(argv, "compose")
		for _, f := range composeFiles {
			argv = append(argv, "-f", f)
		}
		argv = append(argv, o.eng.Args...)
	}

	runErr := o.eng.Exec(ctx, o.eng.Cwd, extraEnv, binName, argv...)
	return o.eng.After(ctx, class, target, command, runErr)
}

func (o *Operator) targetEnv(target string) ([]string, error) {
	ns, err := o.ContextName(context.Background(), target)
	if err != nil || ns == "" {
		return nil, err
	}
	if v, envSet := os.LookupEnv("NERDCTL_NAMESPACE"); envSet && v != "" {
		return nil, nil
	}
	if v, envSet := os.LookupEnv("CONTAINERD_NAMESPACE"); envSet && v != "" {
		return nil, nil
	}
	return []string{"NERDCTL_NAMESPACE=" + ns}, nil
}

// ContextName returns the nerdctl namespace for the target, honoring NERDCTL_NAMESPACE/CONTAINERD_NAMESPACE.
func (o *Operator) ContextName(_ context.Context, target string) (string, error) {
	if envNS, _ := os.LookupEnv("NERDCTL_NAMESPACE"); envNS != "" {
		return envNS, nil
	}
	if envContainerdNS, _ := os.LookupEnv("CONTAINERD_NAMESPACE"); envContainerdNS != "" {
		return envContainerdNS, nil
	}
	return octo.ReadVar(o.eng.TargetDir(target), "namespace")
}
