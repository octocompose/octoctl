package git

import (
	"fmt"
	"slices"

	"golang.org/x/mod/semver"
)

// PlanUpgrade computes the ordered stepped upgrade path from current through available versions up to goal.
// Steps hit the latest release of each intermediate major series before crossing to the next major.
func PlanUpgrade(current Version, available []Version, goal Version) ([]Version, error) {
	if current.Semver == "" || current.Revision < 1 {
		return nil, fmt.Errorf("%w: current version %q must include <semver>/r<N>", ErrInvalidVersion, current.String())
	}

	sorted := slices.Clone(available)
	slices.SortFunc(sorted, CompareVersion)

	allowPrerelease := semver.Prerelease(current.Semver) != ""
	var target Version
	if goal.Semver != "" {
		if semver.Prerelease(goal.Semver) != "" {
			allowPrerelease = true
		}
		if goal.Revision > 0 {
			if !slices.Contains(sorted, goal) {
				return nil, fmt.Errorf("%w: target version %s not available", ErrNotFound, goal.String())
			}
			target = goal
		} else {
			resolved, ok := LatestRevision(sorted, goal.Semver)
			if !ok {
				return nil, fmt.Errorf("%w: target version %s not available", ErrNotFound, goal.Semver)
			}
			target = resolved
		}
		if CompareVersion(target, current) < 0 {
			return nil, fmt.Errorf("%w: target %s is older than current %s", ErrInvalidVersion, target.String(), current.String())
		}
	}

	var candidates []Version
	for _, v := range sorted {
		if CompareVersion(v, current) <= 0 {
			continue
		}
		if target.Semver != "" && CompareVersion(v, target) > 0 {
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
	var steps []Version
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
