package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/octo"
)

// testReport is the --json shape: one entry per attempted test step.
type testReport struct {
	Steps []testStepJSON `json:"steps"`
}

type testStepJSON struct {
	Name   string `json:"name"`
	Ok     bool   `json:"ok"`
	Exit   int    `json:"exit"`
	Output string `json:"output"`
}

// testCommand runs the deployment's test phase against the running stack and
// reports every step, exiting 1 when any failed and 2 when the project is not
// up.
func testCommand(eng *octo.Engine, leading globalFlags) *cli.Command {
	return &cli.Command{
		Name:     "test",
		Category: "Deployment",
		Usage:    "Run the deployment's test steps against the running stack",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "target",
				Aliases: []string{"t"},
				Usage:   "Target name and optional operator (<name>[@<op>])",
			},
			&cli.StringFlag{
				Name:    "operator",
				Aliases: []string{"o"},
				Usage:   "Compose operator (incus, podman, docker)",
			},
			&cli.BoolFlag{
				Name:  "json",
				Usage: "Emit the step results as JSON for CI",
			},
			&cli.BoolFlag{
				Name:  "verbose",
				Usage: "Stream every step's output as it runs",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			targetArg, operatorArg, err := mergeOctoFlags(leading, cmd)
			if err != nil {
				return err
			}

			target, op, err := resolveForEngine(ctx, eng, targetArg, operatorArg, false)
			if err != nil {
				return err
			}

			eng.SetContextResolver(op.ContextName)

			err = verifyBeforeEngine(ctx, eng, op, true)
			if err != nil {
				return err
			}

			res, err := eng.Render(ctx, target)
			if err != nil {
				return err
			}

			testSteps := 0
			for _, s := range res.Steps {
				if s.Phase == "test" {
					testSteps++
				}
			}
			if testSteps == 0 {
				_, err = fmt.Fprintln(eng.Out, "no test steps declared")
				return err
			}

			up, err := op.Exists(ctx, res.Project, target)
			if err != nil {
				return err
			}
			if !up {
				return cli.Exit(fmt.Sprintf("project %s is not up on %s; start it with `octoctl up -d`", res.Project, target), 2)
			}

			// Quiet runs capture each step's output into its result instead of
			// streaming it; the report below prints what failed.
			out, errW := eng.Out, eng.Err
			if !cmd.Bool("verbose") {
				eng.Out = io.Discard
				eng.Err = io.Discard
			}

			results := make(chan octo.StepResult, len(res.Steps))
			runErr := eng.RunPhase(ctx, target, op, res, "test", octo.RunPhaseOptions{
				NoDeps: true, KeepGoing: true, Results: results,
			})
			eng.Out = out
			eng.Err = errW

			var outcomes []octo.StepResult
			for r := range results {
				outcomes = append(outcomes, r)
			}

			if cmd.Bool("json") {
				steps := make([]testStepJSON, 0, len(outcomes))
				for _, r := range outcomes {
					steps = append(steps, testStepJSON{Name: r.Address, Ok: r.Ok, Exit: r.Exit, Output: r.Output})
				}
				enc := json.NewEncoder(eng.Out)
				enc.SetIndent("", "  ")
				err = enc.Encode(testReport{Steps: steps})
				if err != nil {
					return err
				}
				return runErr
			}

			var report strings.Builder
			for _, r := range outcomes {
				if r.Ok {
					_, _ = fmt.Fprintf(&report, "ok %s\n", r.Address)
					continue
				}
				_, _ = fmt.Fprintf(&report, "not ok %s (exit %d)\n", r.Address, r.Exit)
				report.WriteString(r.Output)
				if !strings.HasSuffix(r.Output, "\n") {
					report.WriteString("\n")
				}
			}
			_, err = fmt.Fprint(eng.Out, report.String())
			if err != nil {
				return err
			}

			return runErr
		},
	}
}
