# Jeeves task runner.

# Show the list of recipes
default:
    @just --list

# Build the jeeves binary into tmp/
[group('build')]
build:
    mkdir -p tmp
    CGO_ENABLED=0 go build -o tmp/jeeves ./cmd/jeeves

# Remove build artifacts
[group('build')]
clean:
    rm -rf tmp/

# Run the suite with subprocess test hooks
[group('check')]
test *args="./...":
    CGO_ENABLED=0 go test -tags testhooks {{ args }}

# Run package tests with production behavior
[group('check')]
test-unit *args="./...":
    CGO_ENABLED=0 go test {{ args }}

# Run linting checks, also on what only test builds have
[group('check')]
lint:
    golangci-lint run
    golangci-lint run --build-tags testhooks

# Format all code (pass --fail-on-change to check only)
[group('check')]
fmt *args:
    treefmt {{ args }}

# Check formatting, lint, and tests before committing
[group('check')]
check: (fmt "--ci") lint test-unit test

# Run jeeves from source (just run fix --dry-run)
[group('dev')]
run *args:
    go run ./cmd/jeeves {{ args }}
