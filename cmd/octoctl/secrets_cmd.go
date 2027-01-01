package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/octocompose/octoctl/internal/shared"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/config"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/secrets"
)

func secretsCommand(eng *octo.Engine, leading globalFlags) *cli.Command {
	return &cli.Command{
		Name:     "secrets",
		Category: "Deployment",
		Usage:    "Manage age-encrypted deployment secrets",
		Commands: []*cli.Command{
			secretsEditCommand(eng, leading),
			secretsEncryptCommand(eng, leading),
			{
				Name:      "rekey",
				Usage:     "Re-encrypt .age secrets for current recipients",
				ArgsUsage: "[path...]",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:    "target",
						Aliases: []string{"t"},
						Usage:   "Restrict rekeying to one target's secrets directory (<name>[@<op>])",
					},
					&cli.StringFlag{
						Name:    "operator",
						Aliases: []string{"o"},
						Usage:   "Compose operator qualifier when --target omits @<op>",
					},
					&cli.BoolFlag{
						Name:  "root-only",
						Usage: "Restrict rekeying to root octocompose/secrets/ only",
					},
					&cli.StringSliceFlag{
						Name:    "identity",
						Aliases: []string{"i"},
						Usage:   "Additional identity file(s) for decryption (repeatable)",
					},
					&cli.BoolFlag{
						Name:  "dry-run",
						Usage: "Decrypt and re-encrypt in memory without modifying files on disk",
					},
					&cli.BoolFlag{
						Name:  "verify",
						Usage: "Verify each re-encrypted secret decrypts with current identities before writing",
					},
					&cli.BoolFlag{
						Name:  "json",
						Usage: "Emit structured JSON summary",
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					targetArg, operatorArg, err := mergeOctoFlags(leading, cmd)
					if err != nil {
						return err
					}

					targetExplicit := leading.targetExplicit || cmd.IsSet("target")
					rootOnly := cmd.Bool("root-only")
					paths := cmd.Args().Slice()

					if targetExplicit && rootOnly {
						return fmt.Errorf("--target and --root-only are mutually exclusive")
					}
					if len(paths) > 0 && (targetExplicit || rootOnly) {
						return fmt.Errorf("explicit paths cannot be combined with --target or --root-only")
					}

					// Explicit --root-only or positional paths override an ambient OCTOCOMPOSE_TARGET.
					var resolvedTarget string
					var opName string
					if !rootOnly && len(paths) == 0 && targetArg != "" {
						resolvedTarget, opName, err = octo.ResolveExistingTarget(eng.Cwd, targetArg, operatorArg)
						if err != nil {
							return err
						}
					} else if operatorArg != "" {
						opName = operatorArg
					}

					globalCfg, err := config.LoadGlobal(eng.GlobalConfigPath)
					if err != nil {
						return err
					}
					deployCfg, err := config.LoadDeploymentOctoctl(eng.Cwd, opName)
					if err != nil {
						return err
					}
					merged := config.MergeOctoctl(globalCfg, deployCfg)

					if !cmd.Bool("dry-run") {
						err = shared.VerifyDeployment(ctx, eng.Cwd)
						if err != nil {
							return err
						}
					}

					res, err := secrets.Rekey(secrets.RekeyOptions{
						Cwd:              eng.Cwd,
						Target:           resolvedTarget,
						RootOnly:         rootOnly,
						Paths:            paths,
						IdentityOptions:  secrets.DefaultIdentityOptions(merged.Age.Identities),
						ExtraIdentities:  cmd.StringSlice("identity"),
						ConfigRecipients: merged.Age.Recipients,
						DryRun:           cmd.Bool("dry-run"),
						Verify:           cmd.Bool("verify"),
					})
					if err != nil {
						return err
					}

					if !res.DryRun {
						written := make([]string, 0, len(res.Files))
						for _, f := range res.Files {
							written = append(written, f.Path)
						}
						_, err = shared.CommitDeployment(ctx, eng.Cwd, "secrets: rekey", written...)
						if err != nil {
							return err
						}
					}

					if cmd.Bool("json") {
						enc := json.NewEncoder(eng.Out)
						enc.SetIndent("", "  ")
						return enc.Encode(res)
					}

					if len(res.Files) == 0 {
						_, err = fmt.Fprintln(eng.Out, "no .age secrets found")
						return err
					}

					prefix := "rekeyed"
					if res.DryRun {
						prefix = "dry-run"
					}
					for _, f := range res.Files {
						_, err = fmt.Fprintf(eng.Out, "%s %s (scope: %s, recipients: %d)\n", prefix, f.Path, f.Scope, f.RecipientCount)
						if err != nil {
							return err
						}
					}

					return nil
				},
			},
			{
				Name:      "generate-identity",
				Usage:     "Generate an age identity and pin its public recipient to the deployment",
				ArgsUsage: "[identity]",
				Flags: []cli.Flag{
					&cli.BoolFlag{
						Name:  "classic",
						Usage: "Generate a classic X25519 identity (for deployments with classic recipients such as YubiKeys)",
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					name := strings.TrimSpace(cmd.Args().Get(0))
					if name == "" {
						var err error
						name, err = eng.PromptLine("Identity", "default")
						if err != nil {
							return err
						}
						name = strings.TrimSpace(name)
					}

					rec, idPath, recPath, err := secrets.GenerateIdentity("", name, cmd.Bool("classic"))
					if err != nil {
						return err
					}

					_, err = fmt.Fprintf(eng.Out, "created age identity in %s (mode 0600, keep private)\n", idPath)
					if err != nil {
						return err
					}
					_, err = fmt.Fprintf(eng.Out, "saved public recipient in %s\n", recPath)
					if err != nil {
						return err
					}

					_, discErr := config.Discover(eng.Cwd, "")
					if discErr == nil {
						err = shared.VerifyDeployment(ctx, eng.Cwd)
						if err != nil {
							return err
						}
						rel, pinErr := secrets.PinRecipient(eng.Cwd, secrets.LoadedRecipient{
							Recipient: rec,
							Name:      name + ".pub",
							Raw:       fmt.Sprint(rec),
							Source:    recPath,
						})
						if pinErr != nil {
							return pinErr
						}
						_, err = fmt.Fprintf(eng.Out, "pinned recipient to %s\n", rel)
						if err != nil {
							return err
						}
						_, err = shared.CommitDeployment(ctx, eng.Cwd, "secrets: pin recipient "+name, rel)
						if err != nil {
							return err
						}

						// A load failure here is not fatal: the pin already happened.
						warnLoaded, warnErr := secrets.LoadRecipients(secrets.DefaultRecipientOptions(eng.Cwd, "", nil))
						if warnErr == nil {
							mixErr := secrets.CheckRecipientMix(warnLoaded)
							if mixErr != nil {
								_, err = fmt.Fprintf(eng.Out, "note: %v\n", mixErr)
							}
						}
					}

					return err
				},
			},
		},
	}
}
