.PHONY: build test test-integration lint run compose-up compose-down discover

build:
	go build -o bin/ftp-search ./cmd/ftp-search

test:
	go test ./...

# Needs a PostgreSQL with pg_trgm; the tests create and drop their own schema.
test-integration:
	@test -n "$(TEST_DATABASE_URL)" || (echo "set TEST_DATABASE_URL, e.g. postgres://ftp:ftp@localhost:5432/ftpsearch?sslmode=disable" && exit 1)
	TEST_DATABASE_URL="$(TEST_DATABASE_URL)" go test -race ./...

lint:
	go vet ./...

run:
	go run ./cmd/ftp-search serve

compose-up:
	docker compose up --build

compose-down:
	docker compose down

# Example: make discover CIDR=192.0.2.0/24
discover:
	go run ./cmd/ftp-search discover $(CIDR)
