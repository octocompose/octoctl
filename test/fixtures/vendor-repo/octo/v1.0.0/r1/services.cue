package app

services: app: {
	image: *"docker.io/library/nginx:1.27" | string
	restart: *"always" | string
	ports: ["\(values.port):80"]
}
