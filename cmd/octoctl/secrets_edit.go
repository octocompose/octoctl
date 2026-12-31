package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/octocompose/octoctl/internal/shared"

	"filippo.io/age"
	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/secrets"
)

type editMode int

const (
	editModePipe editMode = iota
	editModeEditor
)

// editArgs carries everything editSecret needs; the action settles flags,
// render, and addressing, so the callee never touches the engine or CLI.
type editArgs struct {
	cwd              string
	scopeTarget      string // explicit target for addressing; "" means root scope
	name             string
	relPath          string // cwd-relative addressed .age path
	declared         bool
	existing         *secrets.Resolved
	create           bool
	verify           bool
	dryRun           bool
	jsonOut          bool
	editor           string
	configRecipients []string
	identityOptions  secrets.IdentityOptions
	extraIdentities  []string
}

var secretNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func secretsEditCommand(eng *octo.Engine, leading globalFlags) *cli.Command {
	return &cli.Command{
		Name:      "edit",
		Usage:     "Set a secret from a pipe or an editor, written back as .age in place",
		ArgsUsage: "<name>",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "target",
				Aliases: []string{"t"},
				Usage:   "Target name and optional operator (<name>[@<op>]); scopes the edit to the target's secret file only",
			},
			&cli.StringFlag{
				Name:    "operator",
				Aliases: []string{"o"},
				Usage:   "Compose operator (incus, podman, docker)",
			},
			&cli.BoolFlag{
				Name:  "create",
				Usage: "Create the secret file if it does not exist (refuses when one exists)",
			},
			&cli.BoolFlag{
				Name:  "verify",
				Usage: "Verify the fresh ciphertext decrypts with current identities before writing",
			},
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Encrypt in memory without modifying files on disk",
			},
			&cli.BoolFlag{
				Name:  "json",
				Usage: "Emit structured JSON summary",
			},
			&cli.StringFlag{
				Name:  "editor",
				Usage: "Editor command for terminal mode (overrides VISUAL/EDITOR; split on whitespace, use a wrapper for quoted forms)",
			},
			&cli.StringSliceFlag{
				Name:    "identity",
				Aliases: []string{"i"},
				Usage:   "Additional identity file(s) for decryption (repeatable)",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			name := strings.TrimSpace(cmd.Args().Get(0))
			err := validateSecretName(name)
			if err != nil {
				return err
			}

			targetArg, operatorArg, err := mergeOctoFlags(leading, cmd)
			if err != nil {
				return err
			}
			fullTarget, op, err := resolveForEngine(ctx, eng, targetArg, operatorArg, false)
			if err != nil {
				return err
			}

			scopeTarget := ""
			if targetArg != "" {
				scopeTarget = fullTarget
			}

			_, opName, _ := strings.Cut(fullTarget, "@")
			globalCfg, err := config.LoadGlobal(eng.GlobalConfigPath)
			if err != nil {
				return err
			}
			deployCfg, err := config.LoadDeploymentOctoctl(eng.Cwd, opName)
			if err != nil {
				return err
			}
			merged := config.MergeOctoctl(globalCfg, deployCfg)

			create := cmd.Bool("create")
			res, renderErr := render.Build(ctx, render.Options{
				Cwd:               eng.Cwd,
				Target:            fullTarget,
				GlobalConfigPath:  eng.GlobalConfigPath,
				ContextResolver:   op.ContextName,
				DryRun:            true,
				RuntimeExtensions: eng.RuntimeExtensions,
			})
			var composeYAML []byte
			if renderErr != nil {
				if !create {
					return renderErr
				}
				_, warnErr := fmt.Fprintf(eng.Err, "warning: render failed (%v); falling back to the octocompose/secrets/%s convention\n", renderErr, name)
				if warnErr != nil {
					return warnErr
				}
			} else {
				composeYAML = res.YAML
			}

			relPath, declared, existing, err := addressEditSecret(eng.Cwd, scopeTarget, composeYAML, name, create)
			if err != nil {
				return err
			}

			mode := editModePipe
			if stdinIsTerminal(eng.In) {
				mode = editModeEditor
			}
			editorFlag := strings.TrimSpace(cmd.String("editor"))
			if editorFlag != "" && mode != editModeEditor {
				return fmt.Errorf("--editor requires a terminal stdin; piped input overwrites instead")
			}

			if !cmd.Bool("dry-run") {
				err = shared.VerifyDeployment(ctx, eng.Cwd)
				if err != nil {
					return err
				}
			}

			err = editSecret(ctx, eng.In, eng.Out, eng.Err, mode, editArgs{
				cwd:              eng.Cwd,
				scopeTarget:      scopeTarget,
				name:             name,
				relPath:          relPath,
				declared:         declared,
				existing:         existing,
				create:           create,
				verify:           cmd.Bool("verify"),
				dryRun:           cmd.Bool("dry-run"),
				jsonOut:          cmd.Bool("json"),
				editor:           editorFlag,
				configRecipients: merged.Age.Recipients,
				identityOptions:  secrets.DefaultIdentityOptions(merged.Age.Identities),
				extraIdentities:  cmd.StringSlice("identity"),
			})
			if err != nil {
				return err
			}
			if !cmd.Bool("dry-run") {
				_, err = shared.CommitDeployment(ctx, eng.Cwd, "secrets: edit "+name, relPath)
			}
			return err
		},
	}
}

func validateSecretName(name string) error {
	if name == "" {
		return fmt.Errorf("secret name is required")
	}
	if !secretNameRe.MatchString(name) || name == "." || name == ".." ||
		strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".age") {
		return fmt.Errorf("invalid secret name %q: use a Compose secret key ([A-Za-z0-9._-]+, no leading dot, no .age suffix); use -t to scope a target", name)
	}
	return nil
}

func stdinIsTerminal(in io.Reader) bool {
	f, ok := in.(*os.File)
	if !ok {
		return false
	}
	return term.IsTerminal(int(f.Fd()))
}

// stripOneTrailingNewline removes exactly one trailing "\n" and a "\r" before it.
func stripOneTrailingNewline(data []byte) []byte {
	if bytes.HasSuffix(data, []byte("\n")) {
		data = data[:len(data)-1]
		data = bytes.TrimSuffix(data, []byte("\r"))
	}
	return data
}

// addressEditSecret decides the cwd-relative .age path for name from the
// rendered declaration, enforcing the addressing rules and --create refusal.
func addressEditSecret(cwd string, scopeTarget string, composeYAML []byte, name string, create bool) (string, bool, *secrets.Resolved, error) {
	if composeYAML != nil {
		kind, val, err := octo.SecretSource(composeYAML, name)
		if err != nil {
			return "", false, nil, err
		}
		switch kind {
		case octo.SecretFileSource:
			return addressSecretFile(cwd, scopeTarget, val, name, true, create)
		case octo.SecretEnvManaged:
			return addressSecretFile(cwd, scopeTarget, "octocompose/secrets/"+name, name, true, create)
		case octo.SecretEnvUnmanaged:
			return "", false, nil, fmt.Errorf("secret %q is an unmanaged environment: secret - provided by your shell, not a file", name)
		case octo.SecretExternalSource:
			return "", false, nil, fmt.Errorf("secret %q is external: true - provided by the operator, not a file", name)
		case octo.SecretNoSource:
			return "", false, nil, fmt.Errorf("secret %q declares neither file: nor environment: - nothing to edit", name)
		case octo.SecretNotDeclared:
			if !create {
				names, namesErr := octo.SecretNames(composeYAML)
				if namesErr != nil {
					return "", false, nil, namesErr
				}
				return "", false, nil, fmt.Errorf("secret %q is not declared in the rendered compose (declared: %s); use --create to write octocompose/secrets/%s.age", name, strings.Join(names, ", "), name)
			}
		}
	}

	return addressSecretFile(cwd, scopeTarget, "octocompose/secrets/"+name, name, false, create)
}

func addressSecretFile(cwd string, scopeTarget string, secretPath string, name string, declared bool, create bool) (string, bool, *secrets.Resolved, error) {
	agePath := secretPath
	if !strings.HasSuffix(agePath, ".age") {
		agePath += ".age"
	}

	resolved, err := secrets.ResolveStrict(cwd, scopeTarget, secretPath)
	if err == nil {
		if !resolved.Encrypted {
			return "", false, nil, fmt.Errorf("secret %q resolves to the plaintext file %s; octoctl manages .age only", name, resolved.Path)
		}
		if create {
			return "", false, nil, fmt.Errorf("%w: %s", secrets.ErrSecretExists, resolved.Path)
		}
		rel, relErr := filepath.Rel(cwd, resolved.Path)
		if relErr != nil {
			return "", false, nil, relErr
		}
		return filepath.ToSlash(rel), declared, &resolved, nil
	}
	if errors.Is(err, secrets.ErrAmbiguousSecret) {
		if create {
			return "", false, nil, fmt.Errorf("%w: %s", secrets.ErrSecretExists, agePath)
		}
		return "", false, nil, err
	}
	if !errors.Is(err, secrets.ErrNotFound) {
		return "", false, nil, err
	}

	if !create {
		return "", false, nil, fmt.Errorf("%w; use --create to write it", err)
	}

	createPath := agePath
	if scopeTarget != "" {
		inner, ok := strings.CutPrefix(filepath.ToSlash(filepath.Clean(agePath)), "octocompose/secrets/")
		if ok && inner != "" {
			createPath = path.Join("octocompose", "targets", scopeTarget, "secrets", inner)
		}
	}

	return filepath.ToSlash(filepath.Clean(createPath)), declared, nil, nil
}

func editSecret(ctx context.Context, in io.Reader, out, errOut io.Writer, mode editMode, args editArgs) error {
	var value []byte
	var prefill []byte
	unchanged := false

	var verifyIDs []age.Identity
	if mode == editModeEditor || args.verify {
		baseIDs, err := secrets.LoadIdentities(args.identityOptions)
		if err != nil {
			return err
		}
		extraIDs, err := secrets.LoadIdentityFiles(args.extraIdentities)
		if err != nil {
			return err
		}
		all := make([]age.Identity, 0, len(baseIDs)+len(extraIDs))
		all = append(all, baseIDs...)
		all = append(all, extraIDs...)
		verifyIDs = all
		if len(extraIDs) > 0 && len(baseIDs) > 0 {
			verifyIDs = baseIDs
		}

		if mode == editModeEditor && args.existing != nil {
			plain, readErr := secrets.ReadSecret(*args.existing, all)
			if readErr != nil {
				_, _ = fmt.Fprintf(errOut, "warning: cannot read current value of %s (%v); starting with an empty buffer\n", args.relPath, readErr)
			} else {
				prefill = plain
			}
		}
	}

	if mode == editModePipe {
		data, err := io.ReadAll(in)
		if err != nil {
			return fmt.Errorf("reading stdin: %w", err)
		}
		value = stripOneTrailingNewline(data)
		if len(value) == 0 {
			return fmt.Errorf("%w: pipe the value: printf %%s 'value' | octoctl octo secrets edit %s", secrets.ErrEmptySecret, args.name)
		}
	} else {
		edited, err := runEditorSession(ctx, in, out, errOut, args, prefill)
		if err != nil {
			clear(prefill)
			return err
		}
		if len(edited) == 0 {
			clear(prefill)
			return fmt.Errorf("%w: editor produced an empty value for %s", secrets.ErrEmptySecret, args.name)
		}
		if args.existing != nil && bytes.Equal(prefill, edited) {
			unchanged = true
		}
		clear(prefill)
		value = edited
	}

	if unchanged {
		_, label := secrets.SecretScope(args.relPath)
		return emitEditResult(out, secrets.EditResult{
			Path:      args.relPath,
			Scope:     label,
			Unchanged: true,
			Declared:  args.declared,
			DryRun:    args.dryRun,
		}, args.jsonOut)
	}

	var verify []age.Identity
	if args.verify {
		verify = verifyIDs
	}

	res, err := secrets.Edit(secrets.EditOptions{
		Cwd:              args.cwd,
		RelPath:          args.relPath,
		ConfigRecipients: args.configRecipients,
		VerifyIdentities: verify,
		DryRun:           args.dryRun,
	}, value)
	if err != nil {
		return err
	}
	res.Declared = args.declared

	return emitEditResult(out, res, args.jsonOut)
}

func emitEditResult(out io.Writer, res secrets.EditResult, jsonOut bool) error {
	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	if res.Unchanged {
		_, err := fmt.Fprintf(out, "unchanged %s\n", res.Path)
		return err
	}
	verb := "wrote"
	if res.Created {
		verb = "created"
	}
	if res.DryRun {
		verb = "dry-run " + verb
	}
	_, err := fmt.Fprintf(out, "%s %s (scope: %s, recipients: %d)\n", verb, res.Path, res.Scope, res.RecipientCount)
	return err
}

// runEditorSession opens the editor on a 0600 temp file outside the repo and
// returns the edited value with exactly one trailing newline stripped.
func runEditorSession(ctx context.Context, in io.Reader, out, errOut io.Writer, args editArgs, prefill []byte) ([]byte, error) {
	editor := args.editor
	if editor == "" {
		editor = os.Getenv("VISUAL")
	}
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	parts := strings.Fields(editor)
	if len(parts) == 0 {
		return nil, fmt.Errorf("no editor configured: pass --editor or set VISUAL or EDITOR (editors that fork need --wait, e.g. code --wait)")
	}

	tmpDir, err := os.MkdirTemp("", "octoctl-secret-*")
	if err != nil {
		return nil, fmt.Errorf("creating editor temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	content := prefill
	if len(content) == 0 || content[len(content)-1] != '\n' {
		content = append(slices.Clone(prefill), '\n')
	}
	tmpFile := filepath.Join(tmpDir, "value")
	err = os.WriteFile(tmpFile, content, 0o600)
	if err != nil {
		return nil, fmt.Errorf("writing editor temp file: %w", err)
	}

	cmd := exec.CommandContext(ctx, parts[0], append(parts[1:], tmpFile)...) //nolint:gosec // user-configured editor
	cmd.Dir = tmpDir                                                         // keep editor swap/backup files out of the deployment
	cmd.Stdin = in
	cmd.Stdout = out
	cmd.Stderr = errOut
	err = cmd.Run()
	if err != nil {
		return nil, fmt.Errorf("editor %q exited: %w", editor, err)
	}

	edited, err := os.ReadFile(tmpFile)
	if err != nil {
		return nil, fmt.Errorf("reading edited value: %w", err)
	}
	return stripOneTrailingNewline(edited), nil
}
