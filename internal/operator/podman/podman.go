package podman

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/octocompose/octoctl/internal/octo"
)

const (
	binName           = "podman"
	standaloneCompose = "podman-compose"
)

// Operator drives podman compose (falling back to standalone podman-compose when unavailable).
type Operator struct {
	eng *octo.Engine
}

// New constructs a podman compose operator bound to eng.
func New(eng *octo.Engine) *Operator {
	return &Operator{eng: eng}
}

// Name returns "podman".
func (o *Operator) Name() string {
	return "podman"
}

// Available reports whether podman is installed, reachable, and has compose support.
func (o *Operator) Available(ctx context.Context) bool {
	_, err := exec.LookPath(binName)
	if err != nil {
		return false
	}

	_, err = octo.ExecOutput(ctx, o.eng.Cwd, nil, binName, "info")
	if err != nil {
		return false
	}

	_, _, ok := o.composeBin(ctx)
	return ok
}

// Exists reports whether project already exists on podman compose.
func (o *Operator) Exists(ctx context.Context, project string, target string) (bool, error) {
	extraEnv, _, err := o.targetEnv(target)
	if err != nil {
		return false, err
	}

	bin, prefix, ok := o.composeBin(ctx)
	if !ok {
		return false, octo.ErrNoOperator
	}

	argv := make([]string, 0, len(prefix)+4)
	argv = append(argv, prefix...)
	argv = append(argv, "ls", "--all", "--format", "json")

	out, err := octo.ExecOutput(ctx, o.eng.Cwd, extraEnv, bin, argv...)
	if err != nil {
		return false, err
	}

	return octo.ProjectExistsInJSON(out, project)
}

// Init prompts for the Podman connection and persists it under TargetDir(target).
func (o *Operator) Init(_ context.Context, target string) error {
	conn, err := o.eng.PromptLine("Podman connection", "local")
	if err != nil {
		return err
	}
	if conn == "" || conn == "local" {
		return nil
	}

	return octo.WriteVar(o.eng.TargetDir(target), "connection", conn)
}

// Run classifies eng.Args, renders if needed, enforces remote guards, and invokes podman compose.
func (o *Operator) Run(ctx context.Context, target string) error {
	command, class := octo.ClassifyArgs(o.eng.Args, nil)

	var composeFile string
	var err error
	switch class {
	case octo.ClassDeploy, octo.ClassRender:
		composeFile, err = o.eng.Render(ctx, target)
	case octo.ClassRuntime:
		composeFile, err = o.eng.EnsureRendered(ctx, target)
	case octo.ClassDirect, octo.ClassHelp, octo.ClassVersion:
	}
	if err != nil {
		return err
	}

	extraEnv, remote, err := o.targetEnv(target)
	if err != nil {
		return err
	}

	err = o.eng.Before(ctx, class, target, command)
	if err != nil {
		return err
	}

	if remote && composeFile != "" {
		hasLocal, checkErr := octo.HasLocalFiles(composeFile)
		if checkErr != nil {
			return checkErr
		}
		if hasLocal {
			return fmt.Errorf("%w: remote podman connection cannot mount local files from %s", octo.ErrRemoteLocalFiles, composeFile)
		}
	}

	bin, prefix, ok := o.composeBin(ctx)
	if !ok {
		return octo.ErrNoOperator
	}

	argv := make([]string, 0, len(prefix)+len(o.eng.Args)+2)
	argv = append(argv, prefix...)
	if composeFile != "" {
		argv = append(argv, "-f", composeFile)
	}
	argv = append(argv, o.eng.Args...)

	runErr := o.eng.Exec(ctx, o.eng.Cwd, extraEnv, bin, argv...)
	return o.eng.After(ctx, class, target, command, runErr)
}

func (o *Operator) composeBin(ctx context.Context) (string, []string, bool) {
	_, err := octo.ExecOutput(ctx, o.eng.Cwd, nil, binName, "compose", "version")
	if err == nil {
		return binName, []string{"compose"}, true
	}

	_, err = exec.LookPath(standaloneCompose)
	if err == nil {
		return standaloneCompose, nil, true
	}

	return "", nil, false
}

func (o *Operator) targetEnv(target string) ([]string, bool, error) {
	hostEnv, _ := os.LookupEnv("CONTAINER_HOST")
	connEnv, _ := os.LookupEnv("CONTAINER_CONNECTION")
	host := strings.TrimSpace(hostEnv)
	envConn := strings.TrimSpace(connEnv)

	if host != "" || envConn != "" {
		remote := (envConn != "" && envConn != "local") || (host != "" && !strings.HasPrefix(host, "unix://"))
		return nil, remote, nil
	}

	conn, err := octo.ReadVar(o.eng.TargetDir(target), "connection")
	if err != nil || conn == "" {
		return nil, false, err
	}

	return []string{"CONTAINER_CONNECTION=" + conn}, conn != "local", nil
}
