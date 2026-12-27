package migrate

// Fires on the v1.0.0 -> v1.1.0 transition (same major, different minor).
// Writes a marker the v2.0.0 migration step carries forward, proving the
// minor-upgrade gate evaluated true during this step.
lifecycle: {
	steps: "minor-note": {
		image:   "docker.io/library/busybox:1.36"
		command: ["sh", "-c", "echo fired > /old/minor-marker"]
		volumes: ["old:/old"]
		when: ["minor-upgrade"]
	}
	run: "pre-upgrade": ["minor-note"]
}
