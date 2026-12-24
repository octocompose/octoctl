package shared

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseVersionArgSuffixesShorthand(t *testing.T) {
	tests := []struct {
		raw      string
		semver   string
		revision int
	}{
		{"v2", "v2.0.0", 0},
		{"v2.20", "v2.20.0", 0},
		{"v2.20/r3", "v2.20.0", 3},
		{"v2.20.1", "v2.20.1", 0},
		{"v2.20.0-beta.1", "v2.20.0-beta.1", 0},
		{"v2.20.0-beta.1/r2", "v2.20.0-beta.1", 2},
	}
	for _, tc := range tests {
		ver, err := ParseVersionArg(tc.raw)
		require.NoError(t, err, tc.raw)
		assert.Equal(t, tc.semver, ver.Semver, tc.raw)
		assert.Equal(t, tc.revision, ver.Revision, tc.raw)
	}
}

func TestParseVersionArgRejectsInvalid(t *testing.T) {
	for _, raw := range []string{"", "garbage", "2.20", "v2.20-beta.1", "v1.2.3+build", "v2.20/r0", "v2.20.1.2"} {
		_, err := ParseVersionArg(raw)
		assert.Error(t, err, raw)
	}
}

// ParseVersion stays strict: on-disk state must not gain shorthand dirs.
func TestParseVersionRejectsShorthand(t *testing.T) {
	for _, raw := range []string{"v2", "v2.20", "v2.20/r1"} {
		_, err := ParseVersion(raw)
		assert.Error(t, err, raw)
	}
}
