.PHONY: build test

build:
	CGO_ENABLED=0 go build -o beclip ./cmd/beclip

test:
	go vet ./...
	go test -race ./...
