package migrate

services: app: {
	image:   "docker.io/library/busybox:1.36"
	command: ["sh", "-c", "cat /new/marker /new/minor-marker && sleep infinity"]
	// old stays mounted read-only: down --volumes only removes volumes a
	// service mounts, so without this mount teardown leaks the old volume
	// into the next run's project.
	volumes: ["new:/new", "old:/old:ro"]
}

// Both volumes stay declared: a pre-upgrade phase file merges with this
// compose file, and the db-migrate step mounts old:/old - compose rejects a
// service volume the project never declares.
volumes: {
	old: {}
	new: {}
}
