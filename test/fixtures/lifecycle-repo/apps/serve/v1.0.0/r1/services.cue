package serve

services: app: {
	image:   "docker.io/library/busybox:1.36"
	command: ["sh", "-c", "echo ok > /tmp/index.html && httpd -f -p 8080 -h /tmp"]
	restart: "always"
}
