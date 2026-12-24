package upgrade

import (
	"fmt"
	"slices"

	"golang.org/x/mod/semver"

	"github.com/octocompose/octoctl/internal/shared"
)

// PlanUpgrade computes the ordered stepped upgrade path from current to goal, crossing majors via the latest release of each series.
func PlanUpgrade(current shared.Version, available []shared.Version, goal shared.Version) ([]shared.Version, error) {
	if current.Semver == "" || current.Revision < 1 {
		return nil, fmt.Errorf("%w: current version %q must include <semver>/r<N>", shared.ErrInvalidVersion, current.String())
	}

	sorted := slices.Clone(available)
	slices.SortFunc(sorted, shared.CompareVersion)

	allowPrerelease := semver.Prerelease(current.Semver) != ""
	var target shared.Version
	if goal.Semver != "" {
		if semver.Prerelease(goal.Semver) != "" {
			allowPrerelease = true
		}
		if goal.Revision > 0 {
			if !slices.Contains(sorted, goal) {
				return nil, fmt.Errorf("%w: target version %s not available", shared.ErrNotFound, goal.String())
			}
			target = goal
		} else {
			resolved, ok := shared.LatestRevision(sorted, goal.Semver)
			if !ok {
				return nil, fmt.Errorf("%w: target version %s not available", shared.ErrNotFound, goal.Semver)
			}
			target = resolved
		}
		if shared.CompareVersion(target, current) < 0 {
			return nil, fmt.Errorf("%w: target %s is older than current %s", shared.ErrInvalidVersion, target.String(), current.String())
		}
	}

	var candidates []shared.Version
	for _, v := range sorted {
		if shared.CompareVersion(v, current) <= 0 {
			continue
		}
		if target.Semver != "" && shared.CompareVersion(v, target) > 0 {
			continue
		}
		if !allowPrerelease && semver.Prerelease(v.Semver) != "" {
			continue
		}
		candidates = append(candidates, v)
	}

	if len(candidates) == 0 {
		return nil, nil
	}

	final := candidates[len(candidates)-1]
	finalMajor := final.Major()

	// Pick the latest version of each major series strictly below finalMajor, then final.
	var steps []shared.Version
	var prevMajor string
	for i, v := range candidates {
		maj := v.Major()
		if maj == finalMajor {
			break
		}
		isLastInMajor := i+1 == len(candidates) || candidates[i+1].Major() != maj
		if isLastInMajor && maj != prevMajor {
			steps = append(steps, v)
			prevMajor = maj
		}
	}
	steps = append(steps, final)

	return steps, nil
}
