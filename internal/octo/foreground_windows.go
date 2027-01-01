package octo

// inForeground is always true: a console sends Ctrl-C to every process on it.
func inForeground() bool {
	return true
}
