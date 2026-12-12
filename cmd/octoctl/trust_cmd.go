package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/publish"
	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/trust"
)

func trustCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:     "trust",
		Category: "Deployment",
		Usage:    "Manage trusted SSH signers per chart repository",
		Commands: []*cli.Command{
			{
				Name:      "add",
				Usage:     "Pin SSH signing key(s) for a chart repository (github:<user>, .pub file, or key string)",
				ArgsUsage: "<repo> <source>",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:  "name",
						Usage: "Relative signer path under signers/<repo>/ (default derived from source)",
					},
					&cli.BoolFlag{
						Name:    "yes",
						Aliases: []string{"y"},
						Usage:   "Skip interactive fingerprint confirmation prompt",
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if cmd.NArg() != 2 {
						return fmt.Errorf("usage: octoctl octo trust add <repo> <source>")
					}
					repo := strings.Trim(cmd.Args().Get(0), "/")
					source := strings.TrimSpace(cmd.Args().Get(1))
					signersDir := trust.SignersDir(eng.Cwd, repo)

					user, ok := strings.CutPrefix(source, "github:")
					if ok {
						return trust.AddGitHub(ctx, eng.Out, eng.PromptLine, repo, user, signersDir, cmd.Bool("yes"))
					}

					signer, err := trust.AddSigner(signersDir, source, cmd.String("name"))
					if err != nil {
						return err
					}

					_, err = fmt.Fprintf(eng.Out, "added %s (%s) to %s\n", signer.Name, signer.Fingerprint, repo)
					return err
				},
			},
			{
				Name:      "remove",
				Usage:     "Remove a trusted signer key or user directory from a repository",
				ArgsUsage: "<repo> <signer>",
				Action: func(_ context.Context, cmd *cli.Command) error {
					if cmd.NArg() != 2 {
						return fmt.Errorf("usage: octoctl octo trust remove <repo> <signer>")
					}
					repo := strings.Trim(cmd.Args().Get(0), "/")
					signer := cmd.Args().Get(1)
					err := trust.RemoveSigner(trust.SignersDir(eng.Cwd, repo), signer)
					if err != nil {
						return err
					}

					_, err = fmt.Fprintf(eng.Out, "removed %s from %s\n", signer, repo)
					return err
				},
			},
			{
				Name:      "list",
				Usage:     "List trusted SSH signers",
				ArgsUsage: "[repo]",
				Action: func(_ context.Context, cmd *cli.Command) error {
					rootDir := filepath.Join(eng.Cwd, shared.DeploymentDir, shared.SignersDir)
					if cmd.NArg() > 0 {
						repo := strings.Trim(cmd.Args().Get(0), "/")
						signers, err := trust.LoadSigners(trust.SignersDir(eng.Cwd, repo))
						if err != nil {
							return err
						}
						for _, s := range signers {
							_, err = fmt.Fprintf(eng.Out, "%s\t%s\t%s\t%s\n", repo, s.Name, s.Fingerprint, trust.FormatSignerStatus(s))
							if err != nil {
								return err
							}
						}
						return nil
					}

					signers, err := trust.LoadSigners(rootDir)
					if err != nil {
						return err
					}
					for _, s := range signers {
						_, err = fmt.Fprintf(eng.Out, "%s\t%s\t%s\n", s.Name, s.Fingerprint, trust.FormatSignerStatus(s))
						if err != nil {
							return err
						}
					}
					return nil
				},
			},
		},
	}
}

func chartCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:     "chart",
		Category: "Chart authoring",
		Usage:    "Chart authoring and repository maintenance commands",
		Commands: []*cli.Command{
			chartInitCommand(eng),
			chartVersionCommand(eng),
			chartPackageCommand(eng),
			pushCommand(eng),
			mergeCommand(eng),
			{
				Name:      "revoke",
				Usage:     "Revoke an SSH signer key with a time-bounded cutoff (.pub.revoked)",
				ArgsUsage: "<signer-or-fingerprint>",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:  "until",
						Usage: "RFC 3339 cutoff datetime; key remains valid for historical commits <= until (default: UTC now)",
					},
					&cli.StringFlag{
						Name:  "reason",
						Usage: "Optional single-line revocation reason written to line 2 of .pub.revoked",
					},
					&cli.StringFlag{
						Name:  "dir",
						Usage: "Chart repository root directory (default: current directory)",
					},
					&cli.BoolFlag{
						Name:  "dry-run",
						Usage: "Run all checks and print impact summary without writing or committing",
					},
					&cli.BoolFlag{
						Name:  "no-commit",
						Usage: "Write .pub.revoked file(s) without staging or running git commit -S",
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if cmd.NArg() != 1 {
						return fmt.Errorf("usage: octoctl octo chart revoke [options] <signer-or-fingerprint>")
					}

					repoRoot := eng.Cwd
					dirFlag := strings.TrimSpace(cmd.String("dir"))
					if dirFlag != "" {
						repoRoot = shared.ResolvePath(eng.Cwd, dirFlag)
					}

					return publish.SignersRevoke(ctx, eng.Out, publish.RevokeOptions{
						RepoRoot: repoRoot,
						Target:   strings.TrimSpace(cmd.Args().Get(0)),
						UntilRaw: strings.TrimSpace(cmd.String("until")),
						Reason:   strings.TrimSpace(cmd.String("reason")),
						DryRun:   cmd.Bool("dry-run"),
						NoCommit: cmd.Bool("no-commit"),
					})
				},
			},
		},
	}
}
