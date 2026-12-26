#!/usr/bin/env python3
"""Read-only queue preflight for the stopped, stock legacy Compose deployment.

Run while holding the cutover lock. The gate must also record an operator review
(legacy-queue-effects-verified) of prior effects and the UTC-slot handoff.
Keep the marker absent if any of those outcomes remains unresolved. Review
trimmed jobs, node ACKs, the last consumptive stats poll, quota resets and
notification delivery. Assign future slots and the gap since stopping legacy.
Only the retained BullMQ state is checked here. Redis 7, the stock Compose
Redis volume and the pinned BullMQ layout are required.
"""
import datetime
import json
import pathlib
import re
import subprocess
import sys

FIELDS = (
    "waiting", "active", "paused", "prioritized", "waiting_children",
    "failed", "stalled", "delayed", "future_cron", "unclassified_keys",
)
ATTESTATION = "legacy-queue-effects-verified"
FULL_ID = re.compile(r"[0-9a-f]{64}")


class Unknown(Exception):
    pass


def docker(*args):
    try:
        result = subprocess.run(["docker", *args], check=True, capture_output=True, timeout=12)
        return result.stdout.decode("utf-8")
    except (OSError, UnicodeError, subprocess.SubprocessError):
        raise Unknown("Docker or Redis read failed") from None


def inventory(root):
    compose = (
        "compose", "--project-directory", str(root), "-f", str(root / "docker-compose.prod.yml"),
        "--env-file", str(root / ".env.production"),
    )
    ids = docker(*compose, "ps", "--all", "--quiet", "--no-trunc", "backend", "migrate", "redis").split()
    if not ids or len(ids) != len(set(ids)) or any(not FULL_ID.fullmatch(id_) for id_ in ids):
        raise Unknown("incomplete legacy container inventory")
    containers = json.loads(docker("inspect", "--type", "container", *ids))
    if not isinstance(containers, list) or sorted(item["Id"] for item in containers) != sorted(ids):
        raise Unknown("incomplete legacy container inspection")

    services = {"backend": [], "migrate": [], "redis": []}
    projects = set()
    for item in containers:
        labels = item["Config"]["Labels"]
        project = labels["com.docker.compose.project"]
        if not re.fullmatch(r"[a-z0-9][a-z0-9_-]*", project) or labels["com.docker.compose.project.working_dir"] != str(root):
            raise Unknown("legacy project identity mismatch")
        projects.add(project)
        services[labels["com.docker.compose.service"]].append(item)
    if len(projects) != 1 or len(services["backend"]) != 1 or len(services["redis"]) != 1:
        raise Unknown("legacy backend or Redis identity is ambiguous")
    project, = projects
    backend, = services["backend"]
    redis, = services["redis"]

    state = backend["State"]
    if state["Status"] != "exited" or any(state[field] is not False for field in ("Running", "Paused", "Restarting")):
        raise Unknown("legacy backend is not stopped")
    migrations = []
    for migrate in services["migrate"]:
        state_migrate = migrate["State"]
        if (state_migrate["Status"] not in ("created", "exited") or
            any(state_migrate[field] is not False for field in ("Running", "Paused", "Restarting"))):
            raise Unknown("legacy migrate is not stopped")
        migrations.append((migrate["Id"], state_migrate["StartedAt"], state_migrate["FinishedAt"]))
    state_redis = redis["State"]
    if (
        state_redis["Status"] != "running" or state_redis["Running"] is not True
        or any(state_redis[field] is not False for field in ("Paused", "Restarting"))
    ):
        raise Unknown("legacy Redis is not running")

    env = [value for value in backend["Config"]["Env"] if value.startswith("REDIS_URL=")]
    match = re.fullmatch(r"REDIS_URL=redis://redis:6379(?:/(0|[1-9]|1[0-5])?)?", env[0]) if len(env) == 1 else None
    if not match:
        raise Unknown("unsupported legacy Redis address or authentication")
    db = match.group(1) or "0"
    network = project + "_default"
    redis_network = redis["NetworkSettings"]["Networks"][network]
    backend_network = backend["NetworkSettings"]["Networks"][network]
    if (
        "redis" not in redis_network["Aliases"] or not redis_network["NetworkID"]
        or backend_network["NetworkID"] not in ("", redis_network["NetworkID"])
    ):
        raise Unknown("legacy Redis network does not match the backend")

    mount = [entry for entry in redis["Mounts"] if entry["Destination"] == "/data"]
    volume = project + "_redis_prod_data"
    if len(mount) != 1 or mount[0]["Type"] != "volume" or mount[0]["Name"] != volume:
        raise Unknown("legacy Redis data volume is unsupported")
    labels = json.loads(docker("volume", "inspect", "--format", "{{json .Labels}}", volume))
    if (
        labels["com.docker.compose.project"] != project
        or labels["com.docker.compose.volume"] != "redis_prod_data"
    ):
        raise Unknown("legacy Redis data volume identity mismatch")

    finished = state["FinishedAt"]
    if not re.fullmatch(r"20[0-9]{2}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z", finished):
        raise Unknown("legacy writer stop time is unknown")
    cutoff = int(datetime.datetime.fromisoformat(finished[:-1] + "+00:00").timestamp() * 1000)
    return (
        tuple(sorted(ids)), redis["Id"], redis["State"]["StartedAt"], redis_network["NetworkID"],
        db, cutoff, state["StartedAt"], finished, tuple(sorted(migrations)),
    )


def check(root, gate):
    if gate.read_text(encoding="utf-8").splitlines().count(ATTESTATION) != 1:
        raise Unknown("operator review of legacy effects and schedule ownership is missing")
    before = inventory(root)
    _, redis_id, _, _, db, cutoff, *_ = before
    script = pathlib.Path(__file__).with_suffix(".lua").read_text(encoding="utf-8")
    response = json.loads(docker(
        "exec", redis_id, "redis-cli", "-e", "--json", "-h", "127.0.0.1", "-p", "6379",
        "-n", db, "EVAL_RO", script, "0", str(cutoff),
    ))
    counts = json.loads(response) if isinstance(response, str) else None
    if (
        not isinstance(counts, dict) or counts.keys() != set(FIELDS)
        or any(type(value) is not int or value < 0 for value in counts.values())
    ):
        raise Unknown("Redis queue layout, state or scan budget is unsupported")
    if inventory(root) != before:
        raise Unknown("legacy inventory changed during the Redis read")
    blocked = any(value for field, value in counts.items() if field != "future_cron")
    print("legacy queue snapshot: " + " ".join(f"{field}={counts[field]}" for field in FIELDS))
    return 1 if blocked else 0


def main(argv):
    if len(argv) != 2:
        print("usage: go-queue-preflight.py LEGACY_ROOT CUTOVER_GATE", file=sys.stderr)
        return 2
    try:
        root = pathlib.Path(argv[0]).resolve(strict=True)
        if not root.is_dir():
            raise Unknown("legacy root is not a directory")
        return check(root, pathlib.Path(argv[1]))
    except Unknown as failure:
        print(f"legacy queue state unknown: {failure}", file=sys.stderr)
    except (KeyError, TypeError, AttributeError, ValueError, OSError):
        print("legacy queue state unknown: invalid or unreadable preflight input", file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
