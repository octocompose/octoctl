package upgrade_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/shared"
	"github.com/octocompose/octoctl/internal/upgrade"
)

func TestPlanUpgrade(t *testing.T) {
	parse := func(raws ...string) []shared.Version {
		var out []shared.Version
		for _, raw := range raws {
			v, err := shared.ParseVersion(raw)
			require.NoError(t, err)
			out = append(out, v)
		}

		return out
	}
	available := parse("v3.0.0/r1", "v1.0.0/r1", "v1.2.0/r2", "v1.2.0/r1", "v2.1.0/r1", "v2.0.0/r1", "v3.1.0-rc.1/r1")

	for name, tc := range map[string]struct {
		current, goal string
		want          []string
		wantErr       error
	}{
		"latest of each major":     {current: "v1.0.0/r1", want: []string{"v1.2.0/r2", "v2.1.0/r1", "v3.0.0/r1"}},
		"goal without a revision":  {current: "v1.0.0/r1", goal: "v1.2.0", want: []string{"v1.2.0/r2"}},
		"goal inside a major":      {current: "v1.2.0/r2", goal: "v2.0.0/r1", want: []string{"v2.0.0/r1"}},
		"pre-release goal":         {current: "v3.0.0/r1", goal: "v3.1.0-rc.1", want: []string{"v3.1.0-rc.1/r1"}},
		"already at the latest":    {current: "v3.0.0/r1"},
		"goal older than current":  {current: "v2.0.0/r1", goal: "v1.2.0/r1", wantErr: shared.ErrInvalidVersion},
		"goal that does not exist": {current: "v1.0.0/r1", goal: "v9.0.0", wantErr: shared.ErrNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			var goal shared.Version
			if tc.goal != "" {
				goal = parse(tc.goal)[0]
			}
			steps, err := upgrade.PlanUpgrade(parse(tc.current)[0], available, goal)
			require.ErrorIs(t, err, tc.wantErr)
			var got []string
			for _, step := range steps {
				got = append(got, step.String())
			}
			require.Equal(t, tc.want, got)
		})
	}
}
