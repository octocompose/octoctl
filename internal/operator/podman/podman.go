package podman

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/octocompose/octoctl/internal/octo"
)

const binName = "podman"

// Operator drives podman compose.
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

	_, err = octo.ExecOutput(ctx, o.eng.Cwd, nil, binName, "compose", "version")
	return err == nil
}

// Exists reports whether project already exists on podman compose. The compose
// provider has no `ls`, so probe the project label on containers directly.
func (o *Operator) Exists(ctx context.Context, project string, target string) (bool, error) {
	extraEnv, _, err := o.targetEnv(target)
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

	extraEnv, remote, err := o.targetEnv(target)
	if err != nil {
		return err
	}

	err = o.eng.Before(ctx, class, target, command)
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
			return fmt.Errorf("%w: remote podman connection cannot mount local files from %s", octo.ErrRemoteLocalFiles, f)
		}
	}

	argv := make([]string, 0, len(o.eng.Args)+2*len(composeFiles)+3)
	argv = append(argv, "compose")
	for _, f := range composeFiles {
		argv = append(argv, "-f", f)
	}
	argv = append(argv, o.eng.Args...)

	runErr := o.eng.Exec(ctx, o.eng.Cwd, extraEnv, binName, argv...)
	return o.eng.After(ctx, class, target, command, runErr)
}

func (o *Operator) targetEnv(target string) ([]string, bool, error) {
	conn, err := o.ContextName(context.Background(), target)
	if err != nil {
		return nil, false, err
	}
	host, _ := os.LookupEnv("CONTAINER_HOST")
	envConn, _ := os.LookupEnv("CONTAINER_CONNECTION")
	if strings.TrimSpace(envConn) != "" || strings.TrimSpace(host) != "" {
		remote := (strings.TrimSpace(envConn) != "" && strings.TrimSpace(envConn) != "local") ||
			(strings.TrimSpace(host) != "" && !strings.HasPrefix(strings.TrimSpace(host), "unix://"))
		return nil, remote, nil
	}
	if conn == "" {
		return nil, false, nil
	}
	return []string{"CONTAINER_CONNECTION=" + conn}, conn != "local", nil
}

// ContextName returns the podman connection for the target, honoring CONTAINER_CONNECTION/CONTAINER_HOST.
func (o *Operator) ContextName(_ context.Context, target string) (string, error) {
	if envConn, _ := os.LookupEnv("CONTAINER_CONNECTION"); strings.TrimSpace(envConn) != "" {
		return strings.TrimSpace(envConn), nil
	}
	if host, _ := os.LookupEnv("CONTAINER_HOST"); strings.TrimSpace(host) != "" {
		return strings.TrimSpace(host), nil
	}
	return octo.ReadVar(o.eng.TargetDir(target), "connection")
}
