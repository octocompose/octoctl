package compose

name: cue-app

@if(prod)
services: web: ports: ["443:80"]
@
if(!prod)
services: web: ports: ["8080:80"]
@
services: web: {
	image: "docker.io/library/nginx:1.27"
}
