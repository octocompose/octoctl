package initx

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIsExplicitEmpty(t *testing.T) {
	require.True(t, isExplicitEmpty(`""`))
	require.True(t, isExplicitEmpty("''"))
	require.False(t, isExplicitEmpty(""))
	require.False(t, isExplicitEmpty("prod-"))
	require.False(t, isExplicitEmpty(`"`))
}
