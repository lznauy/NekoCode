#!/bin/sh
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
cp "$root/runtime/standard/testdata/consumer/consumer.go" "$dir/"
cd "$dir"
export GOWORK=off
go mod init example.org/consumer
go mod edit -require=nekocode@v0.0.0 -replace="nekocode=$root"
go build -mod=mod .
