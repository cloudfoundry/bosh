#!/usr/bin/env bash
set -eu -o pipefail

REPO_ROOT="$( cd "$( dirname "${BASH_SOURCE[0]}" )/../../.." && pwd )"
REPO_PARENT="$( cd "${REPO_ROOT}/.." && pwd )"

if [[ -n "${DEBUG:-}" ]]; then
  set -x
  export BOSH_LOG_LEVEL=debug
  export BOSH_LOG_PATH="${BOSH_LOG_PATH:-${REPO_PARENT}/bosh-debug.log}"
fi

pushd "${REPO_ROOT}/bosh/src/bosh-nats-sync/"
  go run github.com/onsi/ginkgo/v2/ginkgo \
    -r -v --race \
    --randomize-suites --randomize-all \
    .
popd
