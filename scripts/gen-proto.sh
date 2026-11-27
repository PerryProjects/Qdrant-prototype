#!/usr/bin/env bash
# Regenerates the Go gRPC code from proto/embedder/v1/embedder.proto into internal/infra/embedding/embedderpb.
# The generated files are committed, so this is only needed after changing the .proto file.
# (The Rust side regenerates its code in embedder/build.rs.)
#
# Requires on PATH: protoc, protoc-gen-go, protoc-gen-go-grpc
#   go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
#   go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
# protoc: your package manager, or the binary shipped in the Rust crate `protoc-bin-vendored`
#   (found under ~/.cargo/registry/src/*/protoc-bin-vendored-*/bin/ after a cargo build of embedder/).
set -euo pipefail
cd "$(dirname "$0")/.."
protoc -I proto/embedder/v1 \
  --go_out=internal/infra/embedding/embedderpb --go_opt=paths=source_relative \
  --go-grpc_out=internal/infra/embedding/embedderpb --go-grpc_opt=paths=source_relative \
  proto/embedder/v1/embedder.proto
echo "generated into internal/infra/embedding/embedderpb"
