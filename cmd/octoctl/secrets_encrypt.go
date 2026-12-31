package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/octocompose/octoctl/internal/shared"

	"filippo.io/age"
	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
	"github.com/octocompose/octoctl/internal/secrets"
)

func secretsEncryptCommand(eng *octo.Engine, leading globalFlags) *cli.Command {
	return &cli.Command{
		Name:      "encrypt",
		Usage:     "Migrate a plaintext secret file to .age in place (value preserved, plaintext removed after verified encryption)",
		ArgsUsage: "<name>",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "target",
				Aliases: []string{"t"},
				Usage:   "Target name and optional operator (<name>[@<op>]); scopes the migration to the target's secret file only",
			},
			&cli.StringFlag{
				Name:    "operator",
				Aliases: []string{"o"},
				Usage:   "Compose operator (incus, podman, docker)",
			},
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Encrypt and verify in memory without writing .age or removing the plaintext",
			},
			&cli.BoolFlag{
				Name:  "json",
				Usage: "Emit structured JSON summary",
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
			fullTarget, _, err := resolveForEngine(ctx, eng, targetArg, operatorArg, false)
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

			res, renderErr := render.Build(ctx, render.Options{
				Cwd:               eng.Cwd,
				Target:            fullTarget,
				GlobalConfigPath:  eng.GlobalConfigPath,
				DryRun:            true,
				RuntimeExtensions: eng.RuntimeExtensions,
			})
			if renderErr != nil {
				return renderErr
			}

			plainRel, declared, err := addressPlaintextSecret(eng.Cwd, scopeTarget, res.YAML, name)
			if err != nil {
				return err
			}

			baseIDs, err := secrets.LoadIdentities(secrets.DefaultIdentityOptions(merged.Age.Identities))
			if err != nil {
				return err
			}
			extraIDs, err := secrets.LoadIdentityFiles(cmd.StringSlice("identity"))
			if err != nil {
				return err
			}
			verifyIDs := make([]age.Identity, 0, len(baseIDs)+len(extraIDs))
			verifyIDs = append(verifyIDs, baseIDs...)
			verifyIDs = append(verifyIDs, extraIDs...)
			if len(extraIDs) > 0 && len(baseIDs) > 0 {
				verifyIDs = baseIDs
			}
			if len(verifyIDs) == 0 {
				return fmt.Errorf("%w: refusing to encrypt %s without a verify identity", secrets.ErrNoIdentities, name)
			}

			ageRel := plainRel + ".age"
			if !cmd.Bool("dry-run") {
				err = shared.VerifyDeployment(ctx, eng.Cwd)
				if err != nil {
					return err
				}
			}
			encRes, err := secrets.EncryptPlaintext(secrets.EncryptOptions{
				Cwd:              eng.Cwd,
				RelPath:          ageRel,
				PlaintextRelPath: plainRel,
				ConfigRecipients: merged.Age.Recipients,
				Identities:       verifyIDs,
				DryRun:           cmd.Bool("dry-run"),
			})
			if err != nil {
				return err
			}
			encRes.Declared = declared

			if !cmd.Bool("dry-run") {
				_, err = shared.CommitDeployment(ctx, eng.Cwd, "secrets: encrypt "+name, ageRel, plainRel)
				if err != nil {
					return err
				}
			}

			if cmd.Bool("json") {
				enc := json.NewEncoder(eng.Out)
				enc.SetIndent("", "  ")
				return enc.Encode(encRes)
			}

			verb := "encrypted"
			if encRes.DryRun {
				verb = "dry-run encrypted"
			}
			_, err = fmt.Fprintf(eng.Out, "%s %s -> %s (scope: %s, recipients: %d)\n", verb, plainRel, ageRel, encRes.Scope, encRes.RecipientCount)
			return err
		},
	}
}

// addressPlaintextSecret resolves the addressed plaintext file for name and
// refuses anything that is not a declared, existing plaintext secret.
func addressPlaintextSecret(cwd string, scopeTarget string, composeYAML []byte, name string) (string, bool, error) {
	kind, val, err := octo.SecretSource(composeYAML, name)
	if err != nil {
		return "", false, err
	}

	path := ""
	declared := true
	switch kind {
	case octo.SecretFileSource:
		path = val
	case octo.SecretEnvManaged:
		path = "octocompose/secrets/" + name
	case octo.SecretEnvUnmanaged:
		return "", false, fmt.Errorf("secret %q is an unmanaged environment: secret - provided by your shell, not a file", name)
	case octo.SecretExternalSource:
		return "", false, fmt.Errorf("secret %q is external: true - provided by the operator, not a file", name)
	case octo.SecretNoSource:
		return "", false, fmt.Errorf("secret %q declares neither file: nor environment: - nothing to encrypt", name)
	case octo.SecretNotDeclared:
		names, namesErr := octo.SecretNames(composeYAML)
		if namesErr != nil {
			return "", false, namesErr
		}
		return "", false, fmt.Errorf("secret %q is not declared in the rendered compose (declared: %s)", name, strings.Join(names, ", "))
	}

	resolved, err := secrets.ResolveStrict(cwd, scopeTarget, path)
	if errors.Is(err, secrets.ErrAmbiguousSecret) {
		return "", false, err
	}
	if errors.Is(err, secrets.ErrNotFound) {
		return "", false, fmt.Errorf("nothing to encrypt: %w", err)
	}
	if err != nil {
		return "", false, err
	}
	if resolved.Encrypted {
		rel, relErr := filepath.Rel(cwd, resolved.Path)
		if relErr != nil {
			return "", false, relErr
		}
		return "", false, fmt.Errorf("secret %q is already encrypted at %s", name, filepath.ToSlash(rel))
	}

	rel, err := filepath.Rel(cwd, resolved.Path)
	if err != nil {
		return "", false, err
	}
	return filepath.ToSlash(rel), declared, nil
}
