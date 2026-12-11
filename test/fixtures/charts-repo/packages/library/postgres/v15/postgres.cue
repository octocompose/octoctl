package postgres

#Service: {
	image:   *"docker.io/library/postgres:15.8" | string
	restart: *"always" | string
	healthcheck: {
		test:     *["CMD-SHELL", "pg_isready -U $${POSTGRES_USER:-postgres}"] | [...string]
		interval: *"5s" | string
		timeout:  *"5s" | string
		retries:  *5 | int
	}
}
