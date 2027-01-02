#!/usr/bin/env bash
# Run the current local suite: install -> panel-web checks/build -> Go compile
# and tests -> nginx subscription proxy regression.
#
# Meant to run inside the dev container, or any node:22 container that can reach
# the compose services. No credentials are inherited by this script.
set -uo pipefail
cd "$(dirname "$0")/.."

fail=0
step() { echo ""; echo "===== $1 ====="; }

corepack enable

step "pnpm install"
pnpm install --frozen-lockfile 2>&1 | tail -3 || fail=1

step "panel-web typecheck"
pnpm --filter @iceslab/panel-web typecheck || fail=1

step "panel-web tool tests"
pnpm --filter @iceslab/panel-web test:tools || fail=1

step "panel-web build"
pnpm --filter @iceslab/panel-web build || fail=1

step "panel-web budget"
pnpm --filter @iceslab/panel-web budget || fail=1

step "Go panel compile and tests"
( cd apps/panel && CGO_ENABLED=0 go test -run '^$' ./... ) || fail=1
( cd apps/panel && CGO_ENABLED=0 go build ./cmd/iceslab ) || fail=1

step "nginx subscription upstream regression"
if command -v nginx >/dev/null 2>&1 && command -v envsubst >/dev/null 2>&1 && command -v openssl >/dev/null 2>&1; then
  python3 scripts/nginx/test_subscription_upstream.py --nginx "$(command -v nginx)" || fail=1
else
  echo "NGINX_SUBSCRIPTION_TEST_SKIP: nginx, envsubst and openssl are required"
fi

echo ""
echo "===== SUMMARY fail=$fail ====="
exit $fail
