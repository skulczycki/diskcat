BINARY := diskcat

.PHONY: all build test fmt fmt-check vet check clean install help

all: build

## build: compile the diskcat binary (pure Go, cgo disabled)
build:
	CGO_ENABLED=0 go build -o $(BINARY) .

## test: run the test suite
test:
	go test ./...

## fmt: format all Go sources in place
fmt:
	gofmt -w .

## fmt-check: fail if any Go source is not gofmt-clean
fmt-check:
	@files=$$(gofmt -l .); \
	if [ -n "$$files" ]; then echo "gofmt needed:"; echo "$$files"; exit 1; fi

## vet: run go vet
vet:
	go vet ./...

## check: fmt-check, vet, test and build
check: fmt-check vet test build

## clean: remove build artifacts
clean:
	rm -f $(BINARY)

## install: install diskcat into GOBIN
install:
	CGO_ENABLED=0 go install .

## help: list the available targets
help:
	@grep -hE '^## ' $(MAKEFILE_LIST) | sed 's/^## //'
