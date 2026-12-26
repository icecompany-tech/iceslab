#!/usr/bin/env python3
"""Exercise the read-only preflight against a disposable Redis 7 Compose project.

Requires a locally available redis:7-alpine image. Compose never pulls.
"""
import json
import os
import pathlib
import re
import subprocess
import sys
import tempfile
import time
import uuid

HERE = pathlib.Path(__file__).resolve().parent
PREFLIGHT = HERE / "go-queue-preflight.py"


def run(*args):
    return subprocess.run(args, capture_output=True, text=True, timeout=40)


def must(*args):
    result = run(*args)
    if result.returncode:
        raise RuntimeError(f"fixture command failed: {args[:2]}")
    return result.stdout.strip()


def seed(redis, cron):
    now = int(redis("TIME").splitlines()[0]) * 1000
    due = now + 3600_000
    commands = []
    for queue in ("node-users", "geo-sets", "inbound-sync", "cron-tasks"):
        commands.append(["HSET", f"bull:{queue}:meta", "version", "bullmq:5.81.5"])
    for name, pattern in cron:
        key = "bull:cron-tasks:repeat:" + name
        job = key + ":" + str(due)
        commands.extend((
            ["ZADD", "bull:cron-tasks:repeat", due, name],
            ["HSET", key, "name", name, "pattern", pattern],
            ["HSET", job, "rjk", name, "name", name, "timestamp", now, "delay", due - now],
            ["ZADD", "bull:cron-tasks:delayed", due * 4096, job.removeprefix("bull:cron-tasks:")],
        ))
    redis("EVAL", "for _,cmd in ipairs(cjson.decode(ARGV[1])) do redis.call(unpack(cmd)) end return 1", "0", json.dumps(commands))
    return due


def scenarios(compose, root, gate, cron):
    redis_id = must(*compose, "ps", "--quiet", "redis")

    def redis(*args):
        return must("docker", "exec", redis_id, "redis-cli", "-e", "--raw", *args)

    def check(expected, text, label):
        result = run(sys.executable, "-I", str(PREFLIGHT), str(root), str(gate))
        output = result.stdout + result.stderr
        assert result.returncode == expected and text in output, (label, result.returncode, output)
        assert "fixture-private" not in output, label
        print(f"PASS {label} (exit {expected})")

    for _ in range(40):
        if run("docker", "exec", redis_id, "redis-cli", "PING").stdout.strip() == "PONG":
            break
        time.sleep(0.1)
    else:
        raise RuntimeError("isolated Redis fixture did not become ready")

    gate.write_text("legacy-queue-effects-verified\n", encoding="utf-8")
    check(2, "backend is not stopped", "running legacy writer")
    must(*compose, "stop", "--timeout", "1", "backend")
    due = seed(redis, cron)

    def digest():
        # Fixture-only read: compare the complete tiny keyspace before and after preflight.
        return redis("EVAL_RO", """
            local redis_keys = redis.call('KEYS', 'bull:*')
            table.sort(redis_keys)
            local result = {}
            for _, k in ipairs(redis_keys) do
                table.insert(result, redis.sha1hex(redis.call('DUMP', k)))
            end
            return redis.sha1hex(table.concat(result))
        """, "0")

    previous = digest()
    check(0, f"future_cron={len(cron)}", "quiesced queues with future scheduled work")
    assert digest() == previous, "preflight changed Redis fixture"

    # A retained completed job is history. A waiting, paused, failed, active,
    # delayed, prioritized or waiting-children job blocks the switch.
    prefix = "bull:node-users:"
    redis("HSET", prefix + "fixture-private", "name", "removeUser")
    redis("ZADD", prefix + "completed", "1", "fixture-private")
    check(0, "failed=0", "retained completed job")
    redis("DEL", prefix + "completed", prefix + "fixture-private")

    for state, command, expected_field in (
        ("wait", "LPUSH", "waiting"), ("active", "LPUSH", "active"), ("paused", "LPUSH", "paused"),
        ("failed", "ZADD", "failed"), ("delayed", "ZADD", "delayed"),
        ("prioritized", "ZADD", "prioritized"), ("waiting-children", "ZADD", "waiting_children"),
        ("stalled", "SADD", "stalled"),
    ):
        key = prefix + state
        member = ("1", "fixture-private") if command == "ZADD" else ("fixture-private",)
        redis(command, key, *member)
        check(1, expected_field + "=1", state)
        redis("DEL", key)

    name = "alert-near-expiry"
    repeat_index, delayed_index = "bull:cron-tasks:repeat", "bull:cron-tasks:delayed"
    for newer in ("torrent-observations", "xray-release-import", "reconcile-core-installations", "core-release-import"):
        member = "repeat:" + newer
        redis("ZREM", repeat_index, newer)
        redis("ZREM", delayed_index, member + ":" + str(due))
        redis("DEL", "bull:cron-tasks:" + member, "bull:cron-tasks:" + member + ":" + str(due))
    check(0, "future_cron=16", "v0.3.1 schedule inventory")
    redis("FLUSHDB")
    due = seed(redis, cron)
    scheduler = "bull:cron-tasks:repeat:" + name
    job = scheduler + ":" + str(due)
    redis("HSET", job, "ats", "1", "failedReason", "fixture-private")
    check(1, "delayed=1", "retry of a recurring one-off effect")
    redis("HDEL", job, "ats", "failedReason")
    overdue = due - 7200_000
    overdue_job = scheduler + ":" + str(overdue)
    redis("ZREM", delayed_index, job.removeprefix("bull:cron-tasks:"))
    redis("DEL", job)
    redis("ZADD", repeat_index, str(overdue), name)
    redis("HSET", overdue_job, "rjk", name, "name", name, "timestamp", str(overdue - 60000), "delay", "60000")
    redis("ZADD", delayed_index, str(overdue * 4096), overdue_job.removeprefix("bull:cron-tasks:"))
    check(1, "delayed=1", "scheduled effect already due at legacy stop")
    redis("FLUSHDB")
    seed(redis, cron)

    redis("SET", prefix + "fixture-private:lock", "fixture-private")
    check(1, "unclassified_keys=1", "unindexed lock")
    redis("DEL", prefix + "fixture-private:lock")
    redis("HSET", "bull:unknown-legacy:meta", "version", "bullmq:5.81.5")
    check(2, "unknown", "unknown legacy queue")
    redis("DEL", "bull:unknown-legacy:meta")

    redis("HSET", scheduler, "pattern", "* * * * *")
    check(2, "unknown", "schedule mismatch")
    redis("HSET", scheduler, "pattern", dict(cron)[name])
    redis("HDEL", "bull:geo-sets:meta", "version")
    check(2, "unknown", "missing Redis queue metadata")
    redis("HSET", "bull:geo-sets:meta", "version", "bullmq:5.81.5")

    redis("ACL", "SETUSER", "default", "-eval_ro")
    check(2, "read failed", "Redis access denied")
    redis("ACL", "SETUSER", "default", "+eval_ro")

    gate.write_text("", encoding="utf-8")
    check(2, "operator review", "missing evidence for effects")
    gate.write_text("legacy-queue-effects-verified\n", encoding="utf-8")
    check(0, f"future_cron={len(cron)}", "restored positive control")
    must(*compose, "stop", "--timeout", "1", "redis")
    check(2, "Redis is not running", "Redis unavailable")


def main():
    must("docker", "image", "inspect", "redis:7-alpine")
    cron_source = HERE.parents[1] / "apps/panel-backend/src/modules/scheduler/cron-jobs.ts"
    cron = re.findall(r"name:\s*'([^']+)',\s*pattern:\s*'([^']+)'", cron_source.read_text(encoding="utf-8"))
    assert len(cron) == 20
    project = "iceslab-queue-preflight-" + uuid.uuid4().hex[:12]
    os.environ["COMPOSE_PROJECT_NAME"] = project
    with tempfile.TemporaryDirectory(prefix=project + "-") as directory:
        root = pathlib.Path(directory).resolve()
        compose_file = root / "docker-compose.prod.yml"
        compose_file.write_text("""
services:
  backend:
    image: redis:7-alpine
    pull_policy: never
    command: ["sleep", "600"]
    environment:
      REDIS_URL: redis://redis:6379
  redis:
    image: redis:7-alpine
    pull_policy: never
    command: ["redis-server", "--save", "", "--appendonly", "no"]
    volumes:
      - redis_prod_data:/data
networks:
  default:
    internal: true
volumes:
  redis_prod_data:
""", encoding="utf-8")
        env = root / ".env.production"
        env.write_text(f"COMPOSE_PROJECT_NAME={project}\n", encoding="utf-8")
        compose = ("docker", "compose", "-p", project, "--project-directory", str(root), "-f", str(compose_file), "--env-file", str(env))
        try:
            must(*compose, "up", "-d", "--pull", "never")
            scenarios(compose, root, root / "cutover.gate", cron)
        finally:
            must(*compose, "down", "--volumes")
            print("Removed isolated Compose containers, network and Redis volume")


if __name__ == "__main__":
    main()
