package migrate

// Mimics a major-version data migration: copies all state from the old
// volume to the new one. Gated on major-upgrade so it fires only on the
// v1 -> v2 transition. Carries forward both the version marker and the
// minor-marker written by v1.1.0's minor-upgrade step.
lifecycle: {
	steps: "db-migrate": {
		image:   "docker.io/library/busybox:1.36"
		command: ["cp", "/old/marker", "/old/minor-marker", "/new/"]
		volumes: ["old:/old", "new:/new"]
		when: ["major-upgrade"]
	}
	run: "pre-upgrade": ["db-migrate"]
}
