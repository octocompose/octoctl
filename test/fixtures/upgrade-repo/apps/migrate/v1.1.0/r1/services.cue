package migrate

services: app: {
	image:   "docker.io/library/busybox:1.36"
	command: ["sh", "-c", "echo v1.1.0 > /old/marker && sleep infinity"]
	volumes: ["old:/old"]
}

volumes: old: {}
