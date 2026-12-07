package main

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"

	"github.com/Masterminds/semver/v3"
	"github.com/creativeprojects/go-selfupdate"
	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/octo"
)

const selfUpdateSlug = "octocompose/octoctl"

// selfUpdateWritable reports whether the running executable can be replaced in place.
// Checks directory writability since the running binary itself cannot be opened O_WRONLY.
func selfUpdateWritable() bool {
	exe, err := selfupdate.ExecutablePath()
	if err != nil {
		return false
	}

	return dirWritable(filepath.Dir(exe))
}

func selfUpdateCommand(eng *octo.Engine) *cli.Command {
	return &cli.Command{
		Name:  "self-update",
		Usage: "Self update octoctl",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:    "draft",
				Usage:   "Also consider draft releases when checking for updates",
				Sources: cli.EnvVars("OCTOCOMPOSE_SELF_UPDATE_DRAFT"),
			},
			&cli.BoolFlag{
				Name:    "pre-release",
				Usage:   "Also consider pre-releases when checking for updates",
				Sources: cli.EnvVars("OCTOCOMPOSE_SELF_UPDATE_PRE_RELEASE"),
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			// No Filters: they replace the OS/arch suffix match rather than narrowing it.
			updater, err := selfupdate.NewUpdater(selfupdate.Config{
				Draft:      cmd.Bool("draft"),
				Prerelease: cmd.Bool("pre-release"),
			})
			if err != nil {
				return fmt.Errorf("creating updater: %w", err)
			}

			latest, found, err := updater.DetectLatest(ctx, selfupdate.ParseSlug(selfUpdateSlug))
			if err != nil {
				return fmt.Errorf("detecting latest release: %w", err)
			}
			if !found {
				return fmt.Errorf("no release found for %s/%s in %s", runtime.GOOS, runtime.GOARCH, selfUpdateSlug)
			}

			if isUpToDate(version, latest.Version()) {
				_, err = fmt.Fprintf(eng.Out, "already at newest version (%s)\n", version)
				return err
			}

			exe, err := selfupdate.ExecutablePath()
			if err != nil {
				return fmt.Errorf("locating executable path: %w", err)
			}

			err = updater.UpdateTo(ctx, latest, exe)
			if err != nil {
				return fmt.Errorf("updating binary %s: %w", exe, err)
			}

			_, err = fmt.Fprintf(eng.Out, "updated octoctl to %s\n", latest.Version())
			return err
		},
	}
}

// isUpToDate reports whether current is valid semver and at least as new as latestVersion.
func isUpToDate(current string, latestVersion string) bool {
	cur, err := semver.NewVersion(current)
	if err != nil {
		return false
	}
	latest, err := semver.NewVersion(latestVersion)
	if err != nil {
		return false
	}

	return latest.Compare(cur) <= 0
}
