.PHONY: help build test check image

help:
	@printf '%s\n' 'make help   Show available targets' \
		'make build  Build the local binary' \
		'make test   Run Go tests' \
		'make check  Check formatting, vet, and tests' \
		'make image  Build the local scratch image'

build:
	CGO_ENABLED=0 go build -trimpath -o bin/icloudAlbums2Immich .

test:
	go test ./...

check:
	@test -z "$$(gofmt -l main.go internal)"
	go vet ./...
	go test -race ./...

image:
	docker build -t icloudalbums2immich:dev .
