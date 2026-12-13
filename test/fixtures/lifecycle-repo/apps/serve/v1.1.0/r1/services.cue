package serve

// Boots the same image without an http server: the post-upgrade probe below is
// the only thing that notices, which is the point of the fixture.
services: app: {
	image:   "docker.io/library/busybox:1.36"
	command: ["sleep", "infinity"]
	restart: "always"
}
