package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/git"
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
							_, err = fmt.Fprintf(eng.Out, "%s\t%s\t%s\t%s\n", repo, s.Name, s.Fingerprint, formatSignerStatus(s))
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
						_, err = fmt.Fprintf(eng.Out, "%s\t%s\t%s\n", s.Name, s.Fingerprint, formatSignerStatus(s))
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
								return fmt.Errorf("usage: octoctl octo chart signers revoke [options] <signer-or-fingerprint>")
							}

							repoRoot := eng.Cwd
							if dirFlag := strings.TrimSpace(cmd.String("dir")); dirFlag != "" {
								repoRoot = resolvePath(eng.Cwd, dirFlag)
							}

							return runChartSignersRevoke(ctx, eng.Out, revokeArgs{
								repoRoot: repoRoot,
								target:   strings.TrimSpace(cmd.Args().Get(0)),
								untilRaw: strings.TrimSpace(cmd.String("until")),
								reason:   strings.TrimSpace(cmd.String("reason")),
								dryRun:   cmd.Bool("dry-run"),
								noCommit: cmd.Bool("no-commit"),
							})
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

func formatSignerStatus(s trust.Signer) string {
	if s.Revoked() {
		return "revoked until " + s.RevokedAt.UTC().Format(time.RFC3339)
	}

	return "active"
}

type revokeArgs struct {
	repoRoot string
	target   string
	untilRaw string
	reason   string
	dryRun   bool
	noCommit bool
}

func runChartSignersRevoke(ctx context.Context, out io.Writer, args revokeArgs) error {
	// args.repoRoot may be the git root of a vendor repo; the module root
	// (holding cue.mod/ and signers/) can sit under octo/ or .octo/.
	modRoot := findChartRepoRoot(args.repoRoot)
	if modRoot == "" {
		modRoot = args.repoRoot
	}
	gitRoot := modRoot
	if top, topErr := gitShowToplevel(ctx, modRoot); topErr == nil {
		gitRoot = top
	}
	modPrefix := ""
	if rel, relErr := filepath.Rel(gitRoot, modRoot); relErr == nil {
		modPrefix = filepath.ToSlash(rel)
		if modPrefix == "." {
			modPrefix = ""
		}
	}
	signersGitPath := git.PrefixPath(modPrefix, "signers")

	signersDir := filepath.Join(modRoot, "signers")
	signers, err := trust.LoadSigners(signersDir)
	if err != nil {
		return err
	}
	if len(signers) == 0 {
		return fmt.Errorf("%w in %s", trust.ErrNoSigners, signersDir)
	}

	targetFP, err := resolveSignerFingerprint(signers, args.target)
	if err != nil {
		return err
	}

	var matched []trust.Signer
	activeRemaining := 0
	for _, s := range signers {
		if s.Fingerprint == targetFP {
			matched = append(matched, s)
			continue
		}
		if !s.Revoked() {
			activeRemaining++
		}
	}
	existingUntil := matched[0].RevokedAt

	now := time.Now().UTC().Truncate(time.Second)
	until := now
	if args.untilRaw != "" {
		parsed, parseErr := time.Parse(time.RFC3339, args.untilRaw)
		if parseErr != nil {
			return fmt.Errorf("%w: invalid --until timestamp %q: %w", trust.ErrInvalidRevocation, args.untilRaw, parseErr)
		}
		until = parsed.UTC().Truncate(time.Second)
	}
	if until.After(now) {
		return fmt.Errorf("%w: --until %s is in the future (now is %s)",
			trust.ErrInvalidRevocation, until.Format(time.RFC3339), now.Format(time.RFC3339))
	}

	if !existingUntil.IsZero() && until.After(existingUntil) {
		firstRevokeTime, revErr := trust.FirstRevokeCommitTime(ctx, gitRoot, "HEAD", targetFP, modPrefix)
		if revErr != nil {
			return revErr
		}
		if until.After(firstRevokeTime) {
			return fmt.Errorf("%w: --until %s exceeds original revocation commit time %s",
				trust.ErrInvalidRevocation, until.Format(time.RFC3339), firstRevokeTime.Format(time.RFC3339))
		}
	}

	if activeRemaining == 0 {
		return fmt.Errorf("%w: revoking %s would leave no active signers", trust.ErrNoSigners, targetFP)
	}

	if !args.noCommit {
		localFP, keyErr := verifyLocalSigningKeyTrusted(ctx, modRoot)
		if keyErr != nil {
			return keyErr
		}
		if localFP == targetFP {
			return fmt.Errorf("%w: cannot revoke your own signing key %s", trust.ErrRevokedSigner, targetFP)
		}
	}

	_, _, err = trust.VerifyRepoAt(ctx, gitRoot, "HEAD", modPrefix)
	if err != nil {
		return fmt.Errorf("preflight trust chain check failed: %w", err)
	}

	signersOut, err := runGitCLI(ctx, gitRoot, "rev-list", "--first-parent", "HEAD", "--", signersGitPath)
	if err != nil {
		return fmt.Errorf("walking signers history: %w", err)
	}

	var latestHandoffSHA string
	var latestHandoffTime time.Time
	for _, sha := range strings.Split(strings.TrimSpace(string(signersOut)), "\n") {
		if sha == "" {
			continue
		}
		inspected, inspectErr := trust.InspectCommitSignature(ctx, gitRoot, sha)
		if inspectErr != nil {
			return fmt.Errorf("inspecting signers handoff %s: %w", sha, inspectErr)
		}
		if inspected.Fingerprint != targetFP {
			continue
		}
		if latestHandoffSHA == "" || inspected.CommitterTime.After(latestHandoffTime) {
			latestHandoffSHA = sha
			latestHandoffTime = inspected.CommitterTime
		}
	}
	if latestHandoffSHA != "" && until.Before(latestHandoffTime) {
		return fmt.Errorf("%w: --until %s is earlier than signers/ handoff commit %s (%s); minimum safe --until is %s",
			trust.ErrInvalidRevocation,
			until.Format(time.RFC3339),
			latestHandoffSHA,
			latestHandoffTime.Format(time.RFC3339),
			latestHandoffTime.Format(time.RFC3339),
		)
	}

	allCommitsOut, err := runGitCLI(ctx, gitRoot, "rev-list", "--first-parent", "HEAD")
	if err != nil {
		return fmt.Errorf("listing commits: %w", err)
	}

	validCount := 0
	var invalidatedSHAs []string
	invalidatedReleases := map[string]struct{}{}
	for _, sha := range strings.Split(strings.TrimSpace(string(allCommitsOut)), "\n") {
		if sha == "" {
			continue
		}
		inspected, inspectErr := trust.InspectCommitSignature(ctx, gitRoot, sha)
		if inspectErr != nil || inspected.Fingerprint != targetFP {
			continue
		}
		if !inspected.CommitterTime.After(until) {
			validCount++
			continue
		}

		invalidatedSHAs = append(invalidatedSHAs, sha)
		diffOut, diffErr := runGitCLI(ctx, gitRoot, "diff-tree", "--no-commit-id", "--name-only", "-r", "--root", sha)
		if diffErr != nil {
			return fmt.Errorf("listing files in %s: %w", sha, diffErr)
		}
		for _, p := range strings.Split(strings.TrimSpace(string(diffOut)), "\n") {
			if rel := extractReleaseDir(p, modPrefix); rel != "" {
				invalidatedReleases[rel] = struct{}{}
			}
		}
	}

	releaseList := make([]string, 0, len(invalidatedReleases))
	for rel := range invalidatedReleases {
		releaseList = append(releaseList, rel)
	}
	slices.Sort(releaseList)

	names := make([]string, 0, len(matched))
	for _, s := range matched {
		names = append(names, s.Name)
	}
	_, err = fmt.Fprintf(out, "Revoking %s (%s) until %s\n", strings.Join(names, ", "), targetFP, until.Format(time.RFC3339))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "  historical commits valid (<= until): %d\n", validCount)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "  commits invalidated (> until): %d\n", len(invalidatedSHAs))
	if err != nil {
		return err
	}
	for _, sha := range invalidatedSHAs {
		_, err = fmt.Fprintf(out, "    commit %s\n", sha)
		if err != nil {
			return err
		}
	}
	for _, rel := range releaseList {
		_, err = fmt.Fprintf(out, "    release %s\n", rel)
		if err != nil {
			return err
		}
	}

	if args.dryRun {
		return nil
	}

	stagePaths := make([]string, 0, len(matched))
	for _, s := range matched {
		err = trust.WriteRevocation(signersDir, s.Name, until, args.reason)
		if err != nil {
			return err
		}
		stagePaths = append(stagePaths, git.PrefixPath(modPrefix, "signers/"+s.Name+".revoked"))
	}

	if args.noCommit {
		return nil
	}

	addArgs := append([]string{"add", "--"}, stagePaths...)
	_, err = runGitCLI(ctx, gitRoot, addArgs...)
	if err != nil {
		return fmt.Errorf("staging revocation files: %w", err)
	}

	msg := fmt.Sprintf("chore(signers): revoke %s until %s", matched[0].Name, until.Format(time.RFC3339))
	_, err = runGitCLI(ctx, gitRoot, "commit", "-S", "-m", msg)
	if err != nil {
		return fmt.Errorf("creating signed revocation commit: %w", err)
	}

	_, err = fmt.Fprintf(out, "committed %s\n", msg)
	return err
}

func resolveSignerFingerprint(signers []trust.Signer, target string) (string, error) {
	if strings.HasPrefix(target, "SHA256:") {
		for _, s := range signers {
			if s.Fingerprint == target {
				return s.Fingerprint, nil
			}
		}
		return "", fmt.Errorf("signer fingerprint %s not found in signers/", target)
	}

	withPub := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(target)), "signers/")
	if !strings.HasSuffix(withPub, ".pub") {
		withPub += ".pub"
	}

	for _, s := range signers {
		if s.Name == withPub {
			return s.Fingerprint, nil
		}
	}

	return "", fmt.Errorf("signer %q not found in signers/", target)
}

// extractReleaseDir returns the <…>/vX/rN release dir containing path, or "".
// modPrefix is the repo's module-root prefix: "" for monorepos (apps/…),
// "octo"/".octo" for vendor repos (octo/vX/rN/…).
func extractReleaseDir(path string, modPrefix string) string {
	parts := strings.Split(filepath.ToSlash(path), "/")
	if modPrefix == "" {
		if len(parts) < 4 || parts[0] != "apps" {
			return ""
		}
		_, err := git.ParseVersion(parts[2] + "/" + parts[3])
		if err != nil {
			return ""
		}
		return strings.Join(parts[:4], "/")
	}
	if len(parts) < 3 || parts[0] != modPrefix {
		return ""
	}
	_, err := git.ParseVersion(parts[1] + "/" + parts[2])
	if err != nil {
		return ""
	}
	return strings.Join(parts[:3], "/")
}
