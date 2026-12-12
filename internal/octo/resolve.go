package octo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/octocompose/octoctl/internal/shared"
)

const defaultProbeTimeout = 2 * time.Second

// ResolveOptions holds the boundary inputs for selecting target and operator.
type ResolveOptions struct {
	TargetArg    string
	OperatorArg  string
	ConfiguredOp string
	ProjectHint  string
	Projectless  bool
}

// ResolveExistingTarget resolves targetArg (and optional operatorArg) against existing
// octocompose/targets/<name>@<operator> directories without probing Compose engines.
func ResolveExistingTarget(cwd string, targetArg string, operatorArg string) (string, string, error) {
	name, explicitOp, err := ParseTargetArg(targetArg, operatorArg)
	if err != nil {
		return "", "", err
	}

	existingTargets, err := Targets(cwd)
	if err != nil {
		return "", "", err
	}

	if explicitOp != "" {
		candidate := name + "@" + explicitOp
		for _, t := range existingTargets {
			if t == candidate {
				return candidate, explicitOp, nil
			}
		}
		return "", "", fmt.Errorf("%w: %q under octocompose/targets/", ErrTargetNotFound, candidate)
	}

	matches := filterTargetPrefix(existingTargets, name+"@")
	switch len(matches) {
	case 0:
		return "", "", fmt.Errorf("%w: %q under octocompose/targets/", ErrTargetNotFound, name)
	case 1:
		_, opName, _ := strings.Cut(matches[0], "@")
		return matches[0], opName, nil
	default:
		return "", "", fmt.Errorf("%w for %q: %s", ErrAmbiguousTarget, name, strings.Join(matches, ", "))
	}
}

// Resolve selects the target "<name>@<operator>" and matching Operator using the 5-step algorithm.
func Resolve(ctx context.Context, cwd string, ops []Operator, opts ResolveOptions) (string, Operator, error) {
	name, explicitOp, err := ParseTargetArg(opts.TargetArg, opts.OperatorArg)
	if err != nil {
		return "", nil, err
	}

	existingTargets, err := Targets(cwd)
	if err != nil {
		return "", nil, err
	}

	// Step 1: explicit operator (--target <name>@<op>, --operator, or OCTOCOMPOSE_OPERATOR).
	if explicitOp != "" {
		op, err := findOperator(ops, explicitOp)
		if err != nil {
			return "", nil, err
		}
		return name + "@" + op.Name(), op, nil
	}

	// Guard: when TargetArg is omitted and no default@* exists while other targets do.
	if opts.TargetArg == "" {
		defaultMatches := filterTargetPrefix(existingTargets, "default@")
		if len(defaultMatches) == 0 && len(existingTargets) > 0 {
			if opts.Projectless {
				return pickFirstAvailableTarget(ctx, existingTargets, ops)
			}
			return "", nil, fmt.Errorf("%w: no default target found (candidates: %s)", ErrAmbiguousTarget, strings.Join(existingTargets, ", "))
		}
	}

	// Step 2: single directory match under octocompose/targets/<name>@*.
	matches := filterTargetPrefix(existingTargets, name+"@")
	if len(matches) == 1 {
		_, opName, _ := strings.Cut(matches[0], "@")
		op, err := findOperator(ops, opName)
		if err != nil {
			return "", nil, err
		}
		return matches[0], op, nil
	}
	if len(matches) > 1 {
		if opts.Projectless {
			return pickFirstAvailableTarget(ctx, matches, ops)
		}
		return "", nil, fmt.Errorf("%w for %q: %s", ErrAmbiguousTarget, name, strings.Join(matches, ", "))
	}

	// Step 3: configured operator from compose file or global config.
	if opts.ConfiguredOp != "" {
		op, err := findOperator(ops, opts.ConfiguredOp)
		if err != nil {
			return "", nil, err
		}
		return name + "@" + op.Name(), op, nil
	}

	// Steps 4 & 5: parallel Available + Exists probes, then fresh-stack ranking fallback.
	probeCtx, cancel := withProbeTimeout(ctx)
	defer cancel()

	avail := probeAvailable(probeCtx, ops)

	if !opts.Projectless && opts.ProjectHint != "" {
		var availOps []Operator
		for i, op := range ops {
			if avail[i] {
				availOps = append(availOps, op)
			}
		}

		matched := probeExists(probeCtx, availOps, opts.ProjectHint, name)
		if len(matched) == 1 {
			return name + "@" + matched[0].Name(), matched[0], nil
		}
		if len(matched) > 1 {
			names := make([]string, len(matched))
			for i, op := range matched {
				names[i] = op.Name()
			}
			return "", nil, fmt.Errorf("%w (%s): %s", ErrAmbiguousEngine, opts.ProjectHint, strings.Join(names, ", "))
		}
	}

	for i, op := range ops {
		if avail[i] {
			return name + "@" + op.Name(), op, nil
		}
	}

	return "", nil, ErrNoOperator
}

// ParseTargetArg resolves --target and --operator flag values into a target name and optional operator.
func ParseTargetArg(targetArg string, operatorArg string) (string, string, error) {
	if targetArg == "" {
		return "default", operatorArg, nil
	}

	name, op, hasAt := strings.Cut(targetArg, "@")
	if !hasAt {
		return name, operatorArg, nil
	}
	if name == "" || op == "" {
		return "", "", fmt.Errorf("invalid target %q: expected <name>@<operator>", targetArg)
	}
	if operatorArg != "" && operatorArg != op {
		return "", "", fmt.Errorf("%w: target specifies %q, operator flag specifies %q", ErrConflictingOperator, op, operatorArg)
	}

	return name, op, nil
}

// Targets returns the target directory names under octocompose/targets/,
// sorted, skipping entries without <name>@<operator>.
func Targets(cwd string) ([]string, error) {
	if cwd == "" {
		return nil, nil
	}

	dir := filepath.Join(cwd, shared.DeploymentDir, shared.TargetsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading targets dir %s: %w", dir, err)
	}

	var targets []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name, op, ok := strings.Cut(entry.Name(), "@")
		if !ok || name == "" || op == "" {
			continue
		}
		targets = append(targets, entry.Name())
	}
	sort.Strings(targets)

	return targets, nil
}

func filterTargetPrefix(targets []string, prefix string) []string {
	var out []string
	for _, t := range targets {
		if strings.HasPrefix(t, prefix) {
			out = append(out, t)
		}
	}

	return out
}

func findOperator(ops []Operator, name string) (Operator, error) {
	for _, op := range ops {
		if op.Name() == name {
			return op, nil
		}
	}

	return nil, fmt.Errorf("%w: %s", ErrUnknownOperator, name)
}

func pickFirstAvailableTarget(ctx context.Context, targets []string, ops []Operator) (string, Operator, error) {
	probeCtx, cancel := withProbeTimeout(ctx)
	defer cancel()

	avail := probeAvailable(probeCtx, ops)
	availByName := make(map[string]Operator, len(ops))
	for i, op := range ops {
		if avail[i] {
			availByName[op.Name()] = op
		}
	}

	for _, target := range targets {
		_, opName, _ := strings.Cut(target, "@")
		op, ok := availByName[opName]
		if ok {
			return target, op, nil
		}
	}

	return "", nil, ErrNoOperator
}

func withProbeTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	_, hasDeadline := ctx.Deadline()
	if hasDeadline {
		return ctx, func() {}
	}

	return context.WithTimeout(ctx, defaultProbeTimeout)
}

func probeAvailable(ctx context.Context, ops []Operator) []bool {
	results := make([]bool, len(ops))
	var wg sync.WaitGroup
	for i, op := range ops {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = op.Available(ctx)
		}()
	}
	wg.Wait()

	return results
}

func probeExists(ctx context.Context, ops []Operator, project string, targetName string) []Operator {
	hits := make([]bool, len(ops))
	var wg sync.WaitGroup
	for i, op := range ops {
		wg.Add(1)
		go func() {
			defer wg.Done()
			target := ""
			if targetName != "" {
				target = targetName + "@" + op.Name()
			}
			exists, err := op.Exists(ctx, project, target)
			if err == nil && exists {
				hits[i] = true
			}
		}()
	}
	wg.Wait()

	var matched []Operator
	for i, op := range ops {
		if hits[i] {
			matched = append(matched, op)
		}
	}

	return matched
}
