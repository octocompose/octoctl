package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/octo"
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

					if user, ok := strings.CutPrefix(source, "github:"); ok {
						return trustAddGitHub(ctx, eng, repo, user, signersDir, cmd.Bool("yes"))
					}

					var rawKey []byte
					var err error
					relName := cmd.String("name")
					if _, statErr := os.Stat(source); statErr == nil {
						rawKey, err = os.ReadFile(source)
						if err != nil {
							return fmt.Errorf("reading key file %s: %w", source, err)
						}
						if relName == "" {
							relName = filepath.Base(source)
						}
					} else {
						rawKey = []byte(source)
						if relName == "" {
							relName = "key.pub"
						}
					}

					signer, err := trust.ParseSigner(relName, rawKey)
					if err != nil {
						return err
					}
					err = trust.WriteSigner(signersDir, relName, signer.Raw)
					if err != nil {
						return err
					}

					_, err = fmt.Fprintf(eng.Out, "added %s (%s) to %s\n", relName, signer.Fingerprint, repo)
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
					rootDir := filepath.Join(eng.Cwd, "octocompose", "signers")
					if cmd.NArg() > 0 {
						repo := strings.Trim(cmd.Args().Get(0), "/")
						signers, err := trust.LoadSigners(trust.SignersDir(eng.Cwd, repo))
						if err != nil {
							return err
						}
						for _, s := range signers {
							_, err = fmt.Fprintf(eng.Out, "%s\t%s\t%s\n", repo, s.Name, s.Fingerprint)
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
						_, err = fmt.Fprintf(eng.Out, "%s\t%s\n", s.Name, s.Fingerprint)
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
			pushCommand(eng),
			mergeCommand(eng),
			{
				Name:  "signers",
				Usage: "Manage a chart repository's root signers/ directory",
				Commands: []*cli.Command{
					{
						Name:  "sync",
						Usage: "Sync root signers/ directory from GitHub push collaborators' SSH signing keys",
						Flags: []cli.Flag{
							&cli.StringFlag{
								Name:     "github",
								Usage:    "GitHub repository in owner/repo format",
								Required: true,
							},
							&cli.StringFlag{
								Name:  "dir",
								Usage: "Chart repository root directory (default: current directory)",
							},
						},
						Action: func(ctx context.Context, cmd *cli.Command) error {
							repoRoot := cmd.String("dir")
							if repoRoot == "" {
								repoRoot = eng.Cwd
							}
							ownerRepo := cmd.String("github")
							apiBase, _ := os.LookupEnv("OCTOCOMPOSE_GITHUB_API")
							token, _ := os.LookupEnv("GITHUB_TOKEN")

							users, err := trust.FetchGitHubPushCollaborators(ctx, apiBase, ownerRepo, token)
							if err != nil {
								return err
							}

							var synced []trust.Signer
							for _, user := range users {
								keys, keyErr := trust.FetchGitHubSigningKeys(ctx, apiBase, user, token)
								if keyErr != nil {
									return keyErr
								}
								for _, k := range keys {
									name := fmt.Sprintf("%s/key-%d.pub", user, k.ID)
									s, parseErr := trust.ParseSigner(name, []byte(k.Key))
									if parseErr != nil {
										return parseErr
									}
									synced = append(synced, s)
								}
							}

							signersDir := filepath.Join(repoRoot, "signers")
							err = trust.ReplaceSigners(signersDir, synced)
							if err != nil {
								return err
							}

							_, err = fmt.Fprintf(eng.Out, "synced %d signing key(s) into %s\n", len(synced), signersDir)
							return err
						},
					},
				},
			},
		},
	}
}

func trustAddGitHub(
	ctx context.Context,
	eng *octo.Engine,
	repo string,
	username string,
	signersDir string,
	assumeYes bool,
) error {
	apiBase, _ := os.LookupEnv("OCTOCOMPOSE_GITHUB_API")
	token, _ := os.LookupEnv("GITHUB_TOKEN")

	keys, err := trust.FetchGitHubSigningKeys(ctx, apiBase, username, token)
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return fmt.Errorf("github:%s has no SSH signing keys", username)
	}

	parsed := make([]trust.Signer, 0, len(keys))
	for _, k := range keys {
		rel := fmt.Sprintf("%s/key-%d.pub", username, k.ID)
		s, parseErr := trust.ParseSigner(rel, []byte(k.Key))
		if parseErr != nil {
			return parseErr
		}
		parsed = append(parsed, s)
		_, err = fmt.Fprintf(eng.Out, "  %s  %s (%s)\n", s.Name, s.Fingerprint, k.Title)
		if err != nil {
			return err
		}
	}

	if !assumeYes {
		ans, err := eng.PromptLine(fmt.Sprintf("Trust %d key(s) from github:%s for %s? (y/N)", len(parsed), username, repo), "N")
		if err != nil {
			return err
		}
		if !strings.EqualFold(ans, "y") && !strings.EqualFold(ans, "yes") {
			return fmt.Errorf("aborted by user")
		}
	}

	for _, s := range parsed {
		err = trust.WriteSigner(signersDir, s.Name, s.Raw)
		if err != nil {
			return err
		}
	}

	_, err = fmt.Fprintf(eng.Out, "pinned %d key(s) for %s under %s\n", len(parsed), repo, signersDir)
	return err
}
