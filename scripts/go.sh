#!/bin/sh
# Run Go inside Docker (Go is not installed on the host). Usage: scripts/go.sh test ./...
# The image is the pinned build image of the Dockerfile (golang:1.27.5-bookworm,
# matching go.mod's toolchain line); scripts/update-pins.sh refreshes the digest.
exec docker run --rm -v "$PWD":/src -v allister-gomod:/go/pkg/mod -v allister-gocache:/root/.cache/go-build -w /src -e CGO_ENABLED=0 golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f go "$@"
