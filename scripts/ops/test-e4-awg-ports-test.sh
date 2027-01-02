#!/usr/bin/env bash
# Offline tests for the report gate in test-e4-awg-ports.sh.
# They exercise only synthetic Go test logs and never touch a namespace.
set -euo pipefail
umask 077
root=$(cd -- "$(dirname -- "$0")" && pwd)
runner=$root/test-e4-awg-ports.sh
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
parser=$tmp/parser.py

python3 - "$runner" "$parser" <<'PY'
from pathlib import Path
import sys

lines = Path(sys.argv[1]).read_text().splitlines()
start = next(i for i, line in enumerate(lines) if "python3 -I -" in line and "<<'PY'" in line)
end = next(i for i in range(start + 1, len(lines)) if lines[i] == "PY")
Path(sys.argv[2]).write_text("\n".join(lines[start + 1:end]) + "\n")
PY

cat >"$tmp/all-pass.report" <<'REPORT'
=== RUN   TestAWGPortsIsolatedSmoke
=== RUN   TestAWGPortsIsolatedSmoke/UDP_matching_IPv4
=== RUN   TestAWGPortsIsolatedSmoke/UDP_other_IPv4
=== RUN   TestAWGPortsIsolatedSmoke/UDP_IPv4_wildcard
=== RUN   TestAWGPortsIsolatedSmoke/UDP_dual-stack_wildcard
=== RUN   TestAWGPortsIsolatedSmoke/UDP_IPv6-only_wildcard
=== RUN   TestAWGPortsIsolatedSmoke/TCP_bound_before_listen
=== RUN   TestAWGPortsIsolatedSmoke/TCP_listening
--- PASS: TestAWGPortsIsolatedSmoke/UDP_matching_IPv4 (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/UDP_other_IPv4 (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/UDP_IPv4_wildcard (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/UDP_dual-stack_wildcard (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/UDP_IPv6-only_wildcard (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/TCP_bound_before_listen (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/TCP_listening (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke (0.00s)
PASS
REPORT

cat >"$tmp/bound-inactive.report" <<'REPORT'
=== RUN   TestAWGPortsIsolatedSmoke
=== RUN   TestAWGPortsIsolatedSmoke/UDP_matching_IPv4
=== RUN   TestAWGPortsIsolatedSmoke/UDP_other_IPv4
=== RUN   TestAWGPortsIsolatedSmoke/UDP_IPv4_wildcard
=== RUN   TestAWGPortsIsolatedSmoke/UDP_dual-stack_wildcard
=== RUN   TestAWGPortsIsolatedSmoke/UDP_IPv6-only_wildcard
=== RUN   TestAWGPortsIsolatedSmoke/TCP_bound_before_listen
=== RUN   TestAWGPortsIsolatedSmoke/TCP_listening
--- PASS: TestAWGPortsIsolatedSmoke/UDP_matching_IPv4 (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/UDP_other_IPv4 (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/UDP_IPv4_wildcard (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/UDP_dual-stack_wildcard (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/UDP_IPv6-only_wildcard (0.00s)
--- SKIP: TestAWGPortsIsolatedSmoke/TCP_bound_before_listen (0.00s)
BLOCKED: kernel TCP_BOUND_INACTIVE support is unavailable
--- PASS: TestAWGPortsIsolatedSmoke/TCP_listening (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke (0.00s)
PASS
REPORT

cat >"$tmp/unexplained-skip.report" <<'REPORT'
=== RUN   TestAWGPortsIsolatedSmoke
=== RUN   TestAWGPortsIsolatedSmoke/UDP_matching_IPv4
=== RUN   TestAWGPortsIsolatedSmoke/UDP_other_IPv4
=== RUN   TestAWGPortsIsolatedSmoke/UDP_IPv4_wildcard
=== RUN   TestAWGPortsIsolatedSmoke/UDP_dual-stack_wildcard
=== RUN   TestAWGPortsIsolatedSmoke/UDP_IPv6-only_wildcard
=== RUN   TestAWGPortsIsolatedSmoke/TCP_bound_before_listen
=== RUN   TestAWGPortsIsolatedSmoke/TCP_listening
--- PASS: TestAWGPortsIsolatedSmoke/UDP_matching_IPv4 (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/UDP_other_IPv4 (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/UDP_IPv4_wildcard (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/UDP_dual-stack_wildcard (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/UDP_IPv6-only_wildcard (0.00s)
--- SKIP: TestAWGPortsIsolatedSmoke/TCP_bound_before_listen (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke/TCP_listening (0.00s)
--- PASS: TestAWGPortsIsolatedSmoke (0.00s)
PASS
REPORT

expect_code() {
  local want=$1 report=$2 out=$tmp/out err=$tmp/err code
  set +e
  python3 -I "$parser" "$report" >"$out" 2>"$err"
  code=$?
  set -e
  [[ "$code" == "$want" ]] || { echo "unexpected parser exit=$code want=$want" >&2; return 1; }
  cat "$out" "$err"
}

expect_code 0 "$tmp/all-pass.report" | grep -Fx 'PASS all seven isolated socket probes' >/dev/null
expect_code 77 "$tmp/bound-inactive.report" | grep -Fx 'BLOCKED incomplete TCP visibility, six other probes passed' >/dev/null
expect_code 1 "$tmp/unexplained-skip.report" | grep -Fx 'FAIL socket probe failed or skipped' >/dev/null
for damage in missing duplicate; do
  if [[ $damage == missing ]]; then
    grep -v 'TCP_listening' "$tmp/all-pass.report" >"$tmp/$damage.report"
  else
    cat "$tmp/all-pass.report" "$tmp/all-pass.report" >"$tmp/$damage.report"
  fi
  expect_code 1 "$tmp/$damage.report" | grep -Fx 'FAIL incomplete or repeated socket probe' >/dev/null
done
printf 'PASS synthetic AWG ports report gate\n'
