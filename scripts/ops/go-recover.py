"""Retry a failed Docker network namespace join, without recreating any service."""

import json
from pathlib import Path
import re
import stat
import subprocess
import time


def docker(*args):
    try:
        return subprocess.run(["docker", *args], capture_output=True, text=True,
                              check=True, timeout=30).stdout.strip()
    except (subprocess.CalledProcessError, subprocess.TimeoutExpired):
        raise SystemExit(f"recovery: docker {args[0]} failed") from None


def container(project, root, role):
    ids = docker("ps", "-aq", "--no-trunc",
                 "--filter", "label=com.docker.compose.project=" + project,
                 "--filter", "label=com.docker.compose.service=" + role).splitlines()
    if len(ids) != 1 or not re.fullmatch("[a-f0-9]{64}", ids[0]):
        raise SystemExit(f"recovery: expected exactly one {role} container")
    directory = docker("inspect", "-f", '{{index .Config.Labels "com.docker.compose.project.working_dir"}}', ids[0])
    if Path(directory).resolve() != root:
        raise SystemExit(f"recovery: unexpected {role} checkout")
    return ids[0]


def state(cid):
    # Inspect only the fields we need. Health logs and environment may contain secrets.
    return json.loads(docker("inspect", "-f", """{
        "status":{{json .State.Status}}, "code":{{.State.ExitCode}},
        "error":{{json .State.Error}}, "network":{{json .HostConfig.NetworkMode}},
        "restart":{{json .HostConfig.RestartPolicy.Name}},
        "healthy":{{if .State.Health}}{{eq .State.Health.Status "healthy"}}{{else}}false{{end}}
    }""", cid))


def join_failed(s):
    if s["status"] != "exited" or s["restart"] != "unless-stopped":
        return False
    if s["code"] == 128:
        return s["error"].startswith("cannot join network namespace of ")
    # runc also returns 127 if Docker already resolved an API PID that went
    # away during boot. Never retry unrelated missing commands or mounts.
    return s["code"] == 127 and re.fullmatch(
        r"failed to create task for container: failed to create shim task: "
        r"OCI runtime create failed: runc create failed: unable to create new parent process: "
        r"namespace path: lstat /proc/[1-9][0-9]*/ns/net: no such file or directory",
        s["error"],
    ) is not None


def wait_healthy(cid, role, deadline):
    while time.monotonic() < deadline:
        s = state(cid)
        if s["status"] == "running" and s["healthy"]:
            return
        time.sleep(2)
    raise SystemExit(f"recovery: {role} did not become healthy")


def recover(project, root):
    api = container(project, root, "api")
    dependents = [(role, container(project, root, role)) for role in ("sub", "frontend")]
    states = [state(cid) for _, cid in dependents]
    if any(s["network"] != "container:" + api for s in states):
        raise SystemExit("recovery: API network identity mismatch")
    if not any(map(join_failed, states)):
        return []
    deadline = time.monotonic() + 150
    wait_healthy(api, "api", deadline)
    started = []
    for role, cid in dependents:
        current = state(cid)
        if join_failed(current):
            docker("start", cid)
            started.append(role)
            print(f"recovery: started {role} after failed namespace join", flush=True)
        elif current["status"] != "running":
            # In particular, never undo an operator's explicit stop.
            if role == "sub" and join_failed(states[1]):
                raise SystemExit("recovery: sub was stopped separately, leaving frontend stopped")
            if current["error"]:
                raise SystemExit(f"recovery: {role} failed for a different reason")
            break
        wait_healthy(cid, role, deadline)
    return started


def check_pending_recovery(base):
    rollback = base / "rollback"
    try:
        try:
            mode = rollback.lstat().st_mode
        except FileNotFoundError:
            return
        if not stat.S_ISDIR(mode):
            raise NotADirectoryError(rollback)
        # Match go_recovery_pending: regular files at rollback/<attempt>/rollback-required.
        for attempt in rollback.iterdir():
            if not stat.S_ISDIR(attempt.lstat().st_mode):
                continue
            try:
                mode = (attempt / "rollback-required").lstat().st_mode
            except FileNotFoundError:
                continue
            if stat.S_ISREG(mode):
                raise SystemExit("recovery: unfinished Go recovery is pending")
    except OSError:
        raise SystemExit("recovery: cannot check for pending Go recovery") from None


def recover_installation(root):
    import fcntl

    base = root.parent
    with (base / "install.lock").open("r") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise SystemExit("recovery: installation or update in progress") from None
        check_pending_recovery(base)
        revision = subprocess.check_output(["git", "-C", str(root), "rev-parse", "HEAD"], text=True).strip()
        if revision != (base / "installed").read_text().strip():
            raise SystemExit("recovery: installation incomplete")
        return recover(base.name, root)


if __name__ == "__main__":
    root = Path(__file__).resolve().parents[2]
    if root.name != "src" or not re.fullmatch(r"/opt/iceslab-go(-[a-z0-9]+)*", str(root.parent)):
        raise SystemExit("recovery: expected an installed Go panel")
    recover_installation(root)
