package main

import (
	"context"
	"fmt"
	"strings"
	"time"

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
		Usage:    "Manage the deployment's own SSH signer keys",
		Commands: []*cli.Command{
			{
				Name:      "list",
				Usage:     "List the deployment's own signer keys at HEAD",
				ArgsUsage: " ",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					keys, err := trust.ListSigners(ctx, eng.Cwd)
					if err != nil {
						return err
					}
					for _, k := range keys {
						status := "active"
						if k.Revoked(time.Now()) {
							status = "revoked until " + k.Expiry.UTC().Format(time.RFC3339)
						}
						_, err = fmt.Fprintf(eng.Out, "%s/%s/v%d\t%s\t%s\t%s\n", k.Role, k.UUID, k.Version, k.Fingerprint, k.Comment, status)
						if err != nil {
							return err
						}
					}
					return nil
				},
			},
			{
				Name:      "add",
				Usage:     "Add a deployment signer key (public key file, key line, or github:<user>)",
				ArgsUsage: "<source>",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:  "role",
						Usage: "Key role: signer or maintainer (default signer)",
						Value: "signer",
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if cmd.NArg() != 1 {
						return fmt.Errorf("usage: octoctl octo trust add [--role signer|maintainer] <source>")
					}
					lines, err := trust.ResolveSource(ctx, eng.Cwd, cmd.Args().Get(0))
					if err != nil {
						return err
					}
					added, err := trust.AddSigners(ctx, eng.Cwd, lines, strings.TrimSpace(cmd.String("role")))
					if err != nil {
						return err
					}
					for _, k := range added {
						_, err = fmt.Fprintf(eng.Out, "added %s/%s %s %s\n", k.Role, k.UUID, k.Fingerprint, k.Comment)
						if err != nil {
							return err
						}
					}
					return nil
				},
			},
			{
				Name:      "remove",
				Usage:     "Revoke a deployment signer key with a time-bounded cutoff (expiry file)",
				ArgsUsage: "<fingerprint-or-uuid>",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:  "until",
						Usage: "RFC 3339 cutoff datetime; key remains valid for historical commits <= until (default: UTC now)",
					},
					&cli.StringFlag{
						Name:  "reason",
						Usage: "Optional single-line revocation reason written to line 2 of expiry",
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if cmd.NArg() != 1 {
						return fmt.Errorf("usage: octoctl octo trust remove [--until <rfc3339>] [--reason <text>] <fingerprint-or-uuid>")
					}
					until := time.Now().UTC()
					raw := strings.TrimSpace(cmd.String("until"))
					if raw != "" {
						parsed, err := time.Parse(time.RFC3339, raw)
						if err != nil {
							return fmt.Errorf("parsing --until %q: %w", raw, err)
						}
						until = parsed
					}
					revoked, err := trust.RevokeSigner(ctx, eng.Cwd, strings.TrimSpace(cmd.Args().Get(0)), until, strings.TrimSpace(cmd.String("reason")))
					if err != nil {
						return err
					}
					_, err = fmt.Fprintf(eng.Out, "revoked %s/%s %s until %s\n", revoked.Role, revoked.UUID, revoked.Fingerprint, until.UTC().Format(time.RFC3339))
					return err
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
			chartCopyCommand(eng),
			chartPackageCommand(eng),
			pushCommand(eng),
			mergeCommand(eng),
			{
				Name:      "revoke",
				Usage:     "Revoke an SSH signer key with a time-bounded cutoff (expiry file)",
				ArgsUsage: "<signer-or-fingerprint>",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:  "until",
						Usage: "RFC 3339 cutoff datetime; key remains valid for historical commits <= until (default: UTC now)",
					},
					&cli.StringFlag{
						Name:  "reason",
						Usage: "Optional single-line revocation reason written to line 2 of expiry",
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
						Usage: "Write expiry file(s) without staging or running git commit -S",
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
