package shared

import (
	"bytes"
	"fmt"
	"strings"
)

// UnifiedDiff renders oldData/newData as a unified diff between oldName and newName ("" when identical).
func UnifiedDiff(oldName string, newName string, oldData []byte, newData []byte) string {
	if bytes.Equal(oldData, newData) {
		return ""
	}

	oldLines := splitLines(oldData)
	newLines := splitLines(newData)

	m := len(oldLines)
	n := len(newLines)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if oldLines[i] == newLines[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	var buf strings.Builder
	fmt.Fprintf(&buf, "--- %s\n+++ %s\n", oldName, newName)

	i, j := 0, 0
	for i < m || j < n {
		switch {
		case i < m && j < n && oldLines[i] == newLines[j]:
			buf.WriteString(" ")
			buf.WriteString(oldLines[i])
			buf.WriteByte('\n')
			i++
			j++
		case j < n && (i == m || dp[i][j+1] >= dp[i+1][j]):
			buf.WriteString("+")
			buf.WriteString(newLines[j])
			buf.WriteByte('\n')
			j++
		default:
			buf.WriteString("-")
			buf.WriteString(oldLines[i])
			buf.WriteByte('\n')
			i++
		}
	}

	return buf.String()
}

func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	s := strings.TrimSuffix(string(data), "\n")
	if s == "" {
		return nil
	}

	return strings.Split(s, "\n")
}
