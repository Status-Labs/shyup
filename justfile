# List recipes
default:
    @just --list

# Start the local Postgres
db-up:
    docker compose up -d --wait postgres

# Run the server (http://localhost:4000)
dev: db-up
    go run ./cmd/shyup serve

# Run the CLI, e.g. `just shyup token create ben`
shyup *args:
    go run ./cmd/shyup {{args}}

# Tests, against the local Postgres. Never cached: Go can't see that they depend on the server's code
test: db-up
    go test -count=1 ./...

# Everything CI runs
check: test
    test -z "$(gofmt -l cmd internal test)"
    go vet ./...

export DATABASE_URL := env("DATABASE_URL", "postgres://shyup:shyup@127.0.0.1:5434/shyup?sslmode=disable")
