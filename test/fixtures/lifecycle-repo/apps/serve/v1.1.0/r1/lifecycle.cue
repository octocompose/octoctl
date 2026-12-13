package serve

// Wants a working http server on every version this chart ships.
lifecycle: {
	steps: probe: {
		image:   "docker.io/library/busybox:1.36"
		volumes: []
		command: ["wget", "-q", "-O", "/dev/null", "http://app:8080/"]
	}
	run: "post-upgrade": ["probe"]
}
