package initx

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAppendChartEntryKeepsIndentation(t *testing.T) {
	entry := chartEntryYAML("example.com/o/r/b", []string{"db"}, []string{"        port: 1", "", "        # x: 2"})
	tail := "name: d\nservices: {}\n"

	for name, tc := range map[string]struct{ in, want string }{
		"two spaces": {
			"x-octocompose:\n  charts:\n  - chart: a\n    values:\n      text: |\n        a\n\n        b\n  # note\n  skip: []\n",
			"x-octocompose:\n  charts:\n  - chart: a\n    values:\n      text: |\n        a\n\n        b\n  - chart: example.com/o/r/b\n    extensions:\n      - db\n    values:\n      port: 1\n\n      # x: 2\n  # note\n  skip: []\n",
		},
		"four spaces": {
			"x-octocompose:\n  charts:\n    - chart: a\n\n",
			"x-octocompose:\n  charts:\n    - chart: a\n    - chart: example.com/o/r/b\n      extensions:\n        - db\n      values:\n        port: 1\n\n        # x: 2\n\n",
		},
		"deeper": {
			"x-octocompose:\n    charts:\n        - chart: a\n",
			"x-octocompose:\n    charts:\n        - chart: a\n        - chart: example.com/o/r/b\n          extensions:\n            - db\n          values:\n            port: 1\n\n            # x: 2\n",
		},
		"empty list": {
			"x-octocompose:\n  charts:\n",
			"x-octocompose:\n  charts:\n    - chart: example.com/o/r/b\n      extensions:\n        - db\n      values:\n        port: 1\n\n        # x: 2\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := appendChartEntry([]byte(tc.in+tail), "example.com/o/r/b", entry)
			require.NoError(t, err)
			require.Equal(t, tc.want+tail, string(got))
		})
	}

	_, err := appendChartEntry([]byte("x-octocompose: {charts: [{chart: a}]}\n"), "b", entry)
	require.ErrorContains(t, err, "own line")
	_, err = appendChartEntry([]byte(tail), "b", entry)
	require.ErrorContains(t, err, "no x-octocompose.charts list")
}
