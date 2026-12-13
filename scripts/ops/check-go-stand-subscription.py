"""Exercise an isolated API + sub pair across the three upgrade stages."""

import http.client
import json
import ssl
import sys
import time
from pathlib import Path

stage, root, api, snapshot, sub, user, token, stream = sys.argv[1:]
root = Path(root)
tls = ssl.create_default_context(cafile=str(root / "ca.crt"))
tls.load_cert_chain(root / "client.crt", root / "client.key")


def check(condition, message):
    if not condition:
        raise SystemExit(f"{stage}: {message}")


def call(port, path, method="GET", body=None, headers=None):
    options = {"timeout": 3}
    if port == snapshot:
        conn = http.client.HTTPSConnection("127.0.0.1", int(port), context=tls, **options)
    else:
        conn = http.client.HTTPConnection("127.0.0.1", int(port), **options)
    try:
        conn.request(method, path, body=body, headers=headers or {})
        response = conn.getresponse()
        return response.status, response.read()
    finally:
        conn.close()


def subscription(revoked):
    deadline = time.monotonic() + 20
    status = None
    while time.monotonic() < deadline:
        try:
            status, data = call(sub, f"/sub/{token}/raw", headers={"X-Hwid": "phone"})
        except ConnectionRefusedError:
            time.sleep(0.2)
            continue
        if revoked and status == 403:
            check(json.loads(data).get("reason") == "REVOKED", "wrong refusal reason")
            return
        if status == 200:
            check(stage != "rollback", "rollback reopened the revoked subscription")
            if not revoked:
                return
        else:
            check(status == 503, f"unexpected subscription HTTP {status}")
        time.sleep(0.5)
    check(False, f"subscription timeout, last status {status}")


def submit(seq):
    event = {"seq": seq, "kind": "fetch", "format": "plain", "userId": user,
             "at": "2026-12-13T00:00:00Z", "ip": "127.0.0.1"}
    data = json.dumps({"stream": stream, "events": [event]})
    status, body = call(snapshot, "/v1/subscription/journal", "POST", data,
                        {"Content-Type": "application/json"})
    check(status == 200 and json.loads(body) == {"stream": stream, "through": seq},
          f"journal ACK mismatch, HTTP {status}")


def backlog():
    status, body = call(sub, "/-/live")
    check(status == 200, f"sub health HTTP {status}")
    state = json.loads(body)
    check(state["journalDropped"] == 0, "queue dropped events")
    return state["journalPending"]


if stage == "drained":
    deadline = time.monotonic() + 45
    while backlog():
        check(time.monotonic() < deadline, "sub queue did not drain")
        time.sleep(0.25)
    sys.exit(0)

if stage == "offline":
    check(backlog() == 0, "queue not empty before API outage")
    for index in range(1, 4):
        status, _ = call(sub, f"/sub/{token}/raw",
                         headers={"X-Hwid": "phone", "User-Agent": f"qa-offline-{index}"})
        check(status == 200, f"cached subscription HTTP {status}")
    # Leave the publisher down across the queue's one-second flush interval.
    time.sleep(2)
    check(backlog() >= 3, "unacknowledged requests disappeared")
    print("offline: three cached downloads queued")
    sys.exit(0)

if stage == "offline-revoked":
    status, data = call(sub, f"/sub/{token}/raw", headers={"X-Hwid": "phone"})
    check(status == 403 and json.loads(data).get("reason") == "REVOKED",
          f"revoked subscription during rollback HTTP {status}")
    sys.exit(0)

subscription(stage == "rollback")
for sequence in {"old": [1, 1], "new": [1, 4, 4], "rollback": [4, 5, 5]}[stage]:
    submit(sequence)

if stage == "new":
    bearer = (root / "operator").read_text().strip()
    status, data = call(api, f"/api/users/{user}/revoke", "POST",
                        headers={"Authorization": f"Bearer {bearer}"})
    check(status == 200, f"revoke HTTP {status}")
    result = json.loads(data)
    check(result.get("subRevokedAt") and result.get("subscriptionToken") == token,
          "revoke did not preserve the original subscription token")
    subscription(True)

if stage == "rollback":
    bearer = (root / "operator").read_text().strip()
    status, data = call(api, f"/api/users/{user}/rotate-subscription", "POST",
                        headers={"Authorization": f"Bearer {bearer}"})
    check(status == 200, f"rotate HTTP {status}")
    result = json.loads(data)
    fresh = result.get("subscriptionToken")
    check(fresh and fresh != token and not result.get("subRevokedAt"), "rotation failed")
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        old_status, _ = call(sub, f"/sub/{token}/raw", headers={"X-Hwid": "phone"})
        check(old_status in (403, 404), f"old URL after rotation HTTP {old_status}")
        status, _ = call(sub, f"/sub/{fresh}/raw", headers={"X-Hwid": "phone"})
        if status == 200:
            stale, _ = call(sub, f"/sub/{token}/raw", headers={"X-Hwid": "phone"})
            check(stale == 404, f"replaced URL HTTP {stale}")
            break
        check(status == 404, f"new URL HTTP {status}")
        time.sleep(0.5)
    else:
        check(False, "rotation did not reach the subscription mirror")

print(f"{stage}: subscription and journal replay passed")
