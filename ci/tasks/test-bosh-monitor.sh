#!/usr/bin/env bash
set -eu -o pipefail

cd bosh/src/bosh-monitor/

go test -race ./...
