#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."

verify_fixtures() {
  local pattern=$1
  report=$(mktemp)
  trap 'unlink "$report"' EXIT
  MCPFATHER_IT_LOCAL_ONLY=1 GOMAXPROCS="${IT_GOMAXPROCS:-2}" GOFLAGS="${IT_GOFLAGS:--p=1}" \
    go test -v -count=1 -timeout 900s -parallel 1 ./it/ -run "$pattern" | tee "$report"
  if awk '/--- SKIP:/ { skipped = 1 } END { exit !skipped }' "$report"; then
    printf '%s\n' 'A verifier was skipped.' >&2
    exit 1
  fi
}

case "${1:-local}" in
local)
  verify_fixtures '^Test(Generator_|Auth_|Logging_|Download_|Upload_|Form|Multipart|FileRef|Case|Mcpclient|CLI_|CyclicRef_|Regression_|Config_|TFS_|LoggingConfig_|EnvOverride_|Scenario_|DSLSchema_|E2E_)'
  ;;
oidc)
  export DOCKER_CONTEXT=colima
  verify_fixtures '^Test(Server_|OIDC)'
  ;;
deploy)
  if [[ $(kubectl config current-context) != colima ]]; then
    printf '%s\n' 'The deployment verifier requires the Colima default Kubernetes context.' >&2
    exit 1
  fi
  DOCKER_CONTEXT=colima MCPFATHER_IT_LOCAL_ONLY=1 make test-it-deploy
  ;;
*)
  printf '%s\n' 'Usage: use-cases/verifiers/verify.sh [local|oidc|deploy]' >&2
  exit 2
  ;;
esac
