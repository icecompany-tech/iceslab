#!/usr/bin/env python3
"""Create a reproducible, production-only Go Compose source bundle.

The bundle is deliberately made from ``git archive`` at one full commit SHA;
working-tree files, ignored files and legacy applications never enter it.
"""

from __future__ import annotations

import argparse
import gzip
import hashlib
import pathlib
import re
import shutil
import subprocess
import tarfile
import tempfile
from typing import NoReturn


REVISION_RE = re.compile(r"[0-9a-f]{40}")
PREFIX = "iceslab-go-source/"

# These are the inputs used by docker-compose.go.yml and its two production
# Docker builds. Keep this list explicit; adding a broad repository root would
# silently re-introduce legacy apps, CI files or local operator material.
ALLOWED_PREFIXES = (
    "LICENSE",
    "go.work",
    "package.json",
    "pnpm-lock.yaml",
    "pnpm-workspace.yaml",
    "docker-compose.go.yml",
    "docker-compose.go-ghcr.yml",
    "apps/node/go.mod",
    "apps/panel/Dockerfile",
    "apps/panel/Dockerfile.dockerignore",
    "apps/panel/go.mod",
    "apps/panel/go.sum",
    "apps/panel/db/migrations/",
    "apps/panel/awgowner/",
    "apps/panel/cmd/",
    "apps/panel/internal/",
    "apps/panel/parity/",
    "apps/panel/api/operator-openapi.json",
    "apps/panel-web/",
    "packages/contract/",
    "packages/shared/",
    "scripts/nginx/",
)

REQUIRED_PATHS = {
    "LICENSE",
    "go.work",
    "package.json",
    "pnpm-lock.yaml",
    "pnpm-workspace.yaml",
    "docker-compose.go.yml",
    "docker-compose.go-ghcr.yml",
    "apps/node/go.mod",
    "apps/panel/Dockerfile",
    "apps/panel/Dockerfile.dockerignore",
    "apps/panel/go.mod",
    "apps/panel/go.sum",
    "apps/panel/api/operator-openapi.json",
    "apps/panel/awgowner/client.go",
    "apps/panel/parity/p1_contract_matrix_test.go",
    "apps/panel/parity/binding_write_native_test.go",
    "apps/panel/parity/binding_enqueue_rollback_test.go",
    "apps/panel/parity/subscription_preview_test.go",
    "apps/panel/parity/native_read_access_test.go",
    "apps/panel/parity/native_operator_endpoints_test.go",
    "apps/panel-web/Dockerfile",
    "apps/panel-web/Dockerfile.dockerignore",
    "apps/panel-web/package.json",
    "packages/contract/go.mod",
    "packages/contract/go.sum",
    "packages/shared/package.json",
    "scripts/nginx/17-subscription-upstream.envsh",
}

FORBIDDEN_PARTS = {
    ".git",
    ".github",
    "node_modules",
    "dist",
    "coverage",
}
FORBIDDEN_SUFFIXES = (".env", ".pem", ".key", ".p12", ".pfx")
FORBIDDEN_LEGACY = ("apps/panel-backend/", "apps/panel-frontend/")


def fail(message: str) -> "NoReturn":
    raise SystemExit(f"go-source-bundle: {message}")


def git(repo: pathlib.Path, *args: str) -> str:
    result = subprocess.run(
        ["git", "-C", str(repo), *args],
        check=False,
        capture_output=True,
        text=True,
        encoding="utf-8",
    )
    if result.returncode:
        fail(result.stderr.strip() or f"git {' '.join(args)} failed")
    return result.stdout.strip()


def allowed(path: str) -> bool:
    return any(
        path.startswith(prefix) if prefix.endswith("/") else path == prefix
        for prefix in ALLOWED_PREFIXES
    )


def is_nonproduction(path: str) -> bool:
    if path.startswith("apps/panel/parity/"):
        return False
    if path.endswith("_test.go") or "/testdata/" in f"/{path}":
        return True
    if path.startswith("apps/panel-web/"):
        name = pathlib.PurePosixPath(path).name
        return ".test." in name or ".spec." in name or path.startswith("apps/panel-web/src/test/")
    return False


def committed_files(repo: pathlib.Path, revision: str) -> dict[str, tuple[str, str]]:
    """Index the selected commit, independently of checkout and archive filters."""
    rows = git(repo, "ls-tree", "-rz", revision, "--", *ALLOWED_PREFIXES)
    files = {}
    for row in rows.split("\0"):
        if not row:
            continue
        meta, path = row.split("\t", 1)
        mode, kind, blob = meta.split()
        if kind == "blob" and mode in {"100644", "100755"}:
            files[path] = (mode, blob)
    return files


def validate_entry(path: str) -> None:
    if not path or path.startswith("/") or "\\" in path:
        fail(f"unsafe archive path: {path!r}")
    parts = pathlib.PurePosixPath(path).parts
    if ".." in parts or any(part in FORBIDDEN_PARTS for part in parts):
        fail(f"forbidden archive path: {path}")
    if any(path.startswith(prefix) for prefix in FORBIDDEN_LEGACY):
        fail(f"legacy application in archive: {path}")
    if any(part.startswith(".env") for part in parts):
        fail(f"environment file in archive: {path}")
    if any(path.lower().endswith(suffix) for suffix in FORBIDDEN_SUFFIXES):
        fail(f"credential file in archive: {path}")
    if not allowed(path):
        fail(f"path outside production allowlist: {path}")


def write_exclusive(path: pathlib.Path, data: bytes) -> None:
    try:
        with path.open("xb") as stream:
            stream.write(data)
    except FileExistsError:
        fail(f"refusing to overwrite existing file: {path}")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--revision", required=True, help="full 40-character SHA of the current checkout")
    parser.add_argument("--output", required=True, type=pathlib.Path, help="new .tar.gz output path")
    parser.add_argument("--repo", type=pathlib.Path, default=None, help="repository root (defaults to this checkout)")
    args = parser.parse_args()

    if not REVISION_RE.fullmatch(args.revision):
        fail("--revision must be a lowercase full 40-character commit SHA")
    repo = (args.repo or pathlib.Path(__file__).resolve().parents[2]).resolve()
    if not (repo / ".git").exists() and not (repo / "go.work").exists():
        fail(f"repository root is not a checkout: {repo}")
    resolved = git(repo, "rev-parse", "--verify", f"{args.revision}^{{commit}}")
    head = git(repo, "rev-parse", "HEAD")
    if resolved != args.revision or head != args.revision:
        fail("--revision must exactly match HEAD of the current checkout")

    output = args.output.expanduser().resolve()
    if output.suffixes[-2:] != [".tar", ".gz"]:
        fail("--output must end in .tar.gz")
    output.parent.mkdir(parents=True, exist_ok=True)
    sidecar_sha = output.with_name(output.name + ".sha256")
    sidecar_revision = output.with_name(output.name + ".revision")
    for candidate in (output, sidecar_sha, sidecar_revision):
        if candidate.exists() or candidate.is_symlink():
            fail(f"refusing to overwrite existing file: {candidate}")

    committed = committed_files(repo, args.revision)
    archive_paths = list(ALLOWED_PREFIXES)
    with tempfile.TemporaryDirectory(prefix="iceslab-go-source-") as temp_name:
        raw = pathlib.Path(temp_name) / "source.tar"
        command = [
            # Git archive applies local checkout conversions even for a commit ID.
            "git", "-C", str(repo), "-c", "core.autocrlf=false", "-c", "core.eol=lf",
            "-c", "tar.umask=0002", "archive", "--format=tar", f"--prefix={PREFIX}",
            args.revision, "--", *archive_paths,
        ]
        with raw.open("wb") as raw_stream:
            result = subprocess.run(command, check=False, stdout=raw_stream, stderr=subprocess.PIPE)
        if result.returncode:
            fail(result.stderr.decode("utf-8", "replace").strip() or "git archive failed")

        filtered = pathlib.Path(temp_name) / "production.tar"
        names: set[str] = set()
        with tarfile.open(raw, "r:") as archive:
            with tarfile.open(filtered, "w") as production:
                for member in archive.getmembers():
                    if member.name == PREFIX.rstrip("/"):
                        continue
                    if not member.name.startswith(PREFIX):
                        fail(f"archive prefix mismatch: {member.name}")
                    relative = member.name.removeprefix(PREFIX).rstrip("/")
                    if member.issym() or member.islnk():
                        fail(f"links are not allowed in archive: {member.name}")
                    if not member.isfile():
                        # Git emits parent directory entries; files recreate
                        # the directory tree on extraction, so omit those
                        # service entries from the reproducible tar.
                        continue
                    if not relative:
                        fail(f"empty archive path: {member.name}")
                    if is_nonproduction(relative):
                        continue
                    validate_entry(relative)
                    if relative not in committed or relative in names:
                        fail(f"unexpected or duplicate production input: {relative}")
                    mode, expected = committed[relative]
                    if bool(member.mode & 0o111) != (mode == "100755"):
                        fail(f"executable bit differs from commit: {relative}")
                    # Check the actual bytes against the Git blob ID. The release
                    # archive still has a separate SHA-256 checksum.
                    with archive.extractfile(member) as source:
                        blob = hashlib.sha1(f"blob {member.size}\0".encode("ascii"), usedforsecurity=False)
                        while block := source.read(1024 * 1024):
                            blob.update(block)
                        if blob.hexdigest() != expected:
                            fail(f"production input differs from commit: {relative}")
                        source.seek(0)
                        production.addfile(member, source)
                    names.add(relative)
            omitted = sorted(path for path in committed if path not in names and not is_nonproduction(path))
            if omitted:
                fail(f"production input omitted during export: {omitted[0]}")
            missing = sorted(REQUIRED_PATHS - names)
            if missing:
                fail("required production input missing: " + ", ".join(missing))

        try:
            with output.open("xb") as destination, filtered.open("rb") as source, gzip.GzipFile(fileobj=destination, mode="wb", filename="", mtime=0) as compressed:
                shutil.copyfileobj(source, compressed)
        except FileExistsError:
            fail(f"refusing to overwrite existing file: {output}")
        except BaseException:
            if output.exists():
                output.unlink()
            raise

    digest = hashlib.sha256(output.read_bytes()).hexdigest()
    created: list[pathlib.Path] = [output]
    try:
        write_exclusive(sidecar_sha, f"{digest}  {output.name}\n".encode("ascii"))
        created.append(sidecar_sha)
        write_exclusive(sidecar_revision, f"{args.revision}\n".encode("ascii"))
        created.append(sidecar_revision)
    except BaseException:
        for candidate in created:
            if candidate.exists():
                candidate.unlink()
        raise
    print(f"bundle={output}")
    print(f"sha256={digest}")
    print(f"revision={args.revision}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
