#!/bin/sh
# Regenerates gen/ from proto/. Runs inside the Go container: make proto
set -eu
go install github.com/bufbuild/buf/cmd/buf@v1.76.0
go install google.golang.org/protobuf/cmd/protoc-gen-go connectrpc.com/connect/cmd/protoc-gen-connect-go
buf lint
buf generate
