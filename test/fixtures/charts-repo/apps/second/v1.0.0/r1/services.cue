package second

services: "\(values.prefix)web": {
	image: *"docker.io/library/nginx:1.27.1" | string
	environment: PORT: "\(values.port)"
}
