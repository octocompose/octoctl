package demo

import "example.com/team/charts/packages/library/postgres/v15:postgres"

services: {
	db: postgres.#Service
	web: {
		image:   *"docker.io/library/nginx:2.0.0-beta.1-r2" | string
		restart: *"always" | string
		networks: ["demo"]
		ports: ["\(values.port):80"]
		environment: PUBLIC_URI: values.public_uri
		depends_on: db: condition: "service_healthy"
	}
}

networks: demo: {}
