package shared_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/octocompose/octoctl/internal/shared"
)

func TestRewriteRepo(t *testing.T) {
	rules := map[string]string{
		"":                               "ignored",
		"github.com/octocompose/charts/": "git.internal/mirrors/octocompose-charts.git/",
		"github.com/octocompose":         "git.internal/org",
	}

	require.Equal(t, "", shared.RewriteRepo("", rules))
	require.Equal(t, "github.com/octocompose/charts", shared.RewriteRepo("github.com/octocompose/charts", nil))
	require.Equal(t, "git.internal/mirrors/octocompose-charts.git",
		shared.RewriteRepo("github.com/octocompose/charts", rules))
	require.Equal(t, "git.internal/mirrors/octocompose-charts.git/apps/penpot",
		shared.RewriteRepo("github.com/octocompose/charts/apps/penpot", rules))
	require.Equal(t, "git.internal/org/other",
		shared.RewriteRepo("github.com/octocompose/other", rules))
	require.Equal(t, "github.com/octocompose-extra/repo",
		shared.RewriteRepo("github.com/octocompose-extra/repo", rules))
}
