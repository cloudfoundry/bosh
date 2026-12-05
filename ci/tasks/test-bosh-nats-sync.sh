#!/usr/bin/env bash
set -eu -o pipefail

cd bosh/src/bosh-nats-sync/

go test ./...
