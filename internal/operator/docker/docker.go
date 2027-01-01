package docker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/octocompose/octoctl/internal/octo"
)

const binName = "docker"

// Operator drives docker compose.
type Operator struct {
	eng *octo.Engine
}

// New constructs a docker compose operator bound to eng.
func New(eng *octo.Engine) *Operator {
	return &Operator{eng: eng}
}

// Name returns "docker".
func (o *Operator) Name() string {
	return "docker"
}

// Available reports whether docker, its compose plugin, and its daemon are reachable.
func (o *Operator) Available(ctx context.Context) bool {
	_, err := exec.LookPath(binName)
	if err != nil {
		return false
	}

	_, err = octo.ExecOutput(ctx, o.eng.Cwd, nil, binName, "compose", "version")
	if err != nil {
		return false
	}

	_, err = octo.ExecOutput(ctx, o.eng.Cwd, nil, binName, "info")
	return err == nil
}

// Exists reports whether project already exists on docker compose.
func (o *Operator) Exists(ctx context.Context, project string, target string) (bool, error) {
	extraEnv, _, err := o.targetEnv(target)
	if err != nil {
		return false, err
	}

	out, err := octo.ExecOutput(ctx, o.eng.Cwd, extraEnv, binName, "compose", "ls", "--all", "--format", "json")
	if err != nil {
		return false, err
	}

	return octo.ProjectExistsInJSON(out, project)
}

// Init prompts for the Docker context and persists it under TargetDir(target).
func (o *Operator) Init(_ context.Context, target string) error {
	ctxName, err := o.eng.PromptLine("Docker context", "default")
	if err != nil {
		return err
	}
	if ctxName == "" || ctxName == "default" {
		return nil
	}

	return octo.WriteVar(o.eng.TargetDir(target), "context", ctxName)
}

// Renders reports whether cmd needs a fresh render.
func (o *Operator) Renders(cmd string) bool {
	return slices.Contains([]string{"up", "build", "create", "pull", "push", "run", "watch", "images", "config"}, cmd)
}

// Complete writes the engine's own shell completion for eng.Args.
func (o *Operator) Complete(ctx context.Context, target string) error {
	extraEnv, _, err := o.targetEnv(target)
	if err != nil {
		return err
	}

	return o.eng.CompleteCobra(ctx, target, extraEnv, binName, "__complete", "compose")
}

// Run renders if needed, enforces remote guards, and invokes docker compose.
func (o *Operator) Run(ctx context.Context, target string) error {
	composeFiles, err := o.eng.ComposeFiles(ctx, target, o.Renders)
	if err != nil {
		return err
	}

	extraEnv, remote, err := o.targetEnv(target)
	if err != nil {
		return err
	}

	for _, f := range composeFiles {
		if !remote {
			break
		}
		hasLocal, checkErr := octo.HasLocalFiles(f)
		if checkErr != nil {
			return checkErr
		}
		if hasLocal {
			return fmt.Errorf("%w: remote docker context cannot mount local files from %s", octo.ErrRemoteLocalFiles, f)
		}
	}

	argv := make([]string, 0, len(o.eng.Args)+2*len(composeFiles)+4)
	argv = append(argv, "compose")
	for _, f := range composeFiles {
		argv = append(argv, "-f", f)
	}
	stream := o.eng.StreamProgress && o.eng.Progress != nil && octo.SupportsJSONProgress(o.eng.Args)
	if stream {
		argv = append(argv, "--progress=json")
	}
	argv = append(argv, o.eng.Args...)

	if stream {
		return o.eng.ExecWithStderr(ctx, o.eng.Cwd, extraEnv, octo.StreamJSONProgress(o.eng.Progress, o.eng.ProgressParent), binName, argv...)
	}

	return o.eng.Exec(ctx, o.eng.Cwd, extraEnv, binName, argv...)
}

func (o *Operator) targetEnv(target string) ([]string, bool, error) {
	ctxName, err := o.ContextName(context.Background(), target)
	if err != nil {
		return nil, false, err
	}
	host, _ := os.LookupEnv("DOCKER_HOST")
	envCtx, _ := os.LookupEnv("DOCKER_CONTEXT")
	if strings.TrimSpace(envCtx) != "" || strings.TrimSpace(host) != "" {
		remote := (strings.TrimSpace(envCtx) != "" && strings.TrimSpace(envCtx) != "default") ||
			(strings.TrimSpace(host) != "" && !strings.HasPrefix(strings.TrimSpace(host), "unix://"))
		return nil, remote, nil
	}
	if ctxName == "" {
		return nil, false, nil
	}
	return []string{"DOCKER_CONTEXT=" + ctxName}, ctxName != "default", nil
}

// ContextName returns the docker context for the target, honoring DOCKER_CONTEXT/DOCKER_HOST.
func (o *Operator) ContextName(_ context.Context, target string) (string, error) {
	envCtx, _ := os.LookupEnv("DOCKER_CONTEXT")
	if strings.TrimSpace(envCtx) != "" {
		return strings.TrimSpace(envCtx), nil
	}
	host, _ := os.LookupEnv("DOCKER_HOST")
	if strings.TrimSpace(host) != "" {
		return strings.TrimSpace(host), nil
	}
	return octo.ReadVar(o.eng.TargetDir(target), "context")
}
