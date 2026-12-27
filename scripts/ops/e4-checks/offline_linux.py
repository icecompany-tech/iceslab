"""Linux-only test launcher for repository fixtures. Never accepts a user program."""
import __future__
import ctypes
import errno
import ipaddress
import json
import os
from pathlib import Path
import resource
import socket
import sys
import types
import typing

SCRIPTS = {
    "e4.entry.v1": "check_entry_v1.py",
    "e4.country.v1": "check_country_v1.py",
    "e4.gemini.v1": "check_gemini_v1.py",
    "e4.nat_ip.v1": "check_nat_ip_v1.py",
}


def restrict():
    # Only anonymous pipes are inherited from the Go test. The parent bounds
    # the pipe and wall time. Do not allow opening files, sockets or processes.
    os.closerange(3, os.sysconf("SC_OPEN_MAX"))
    os.environ.clear()
    lib = ctypes.CDLL("libseccomp.so.2")
    for kind, limit in (
        (resource.RLIMIT_AS, 96 << 20),
        (resource.RLIMIT_CORE, 0),
        (resource.RLIMIT_FSIZE, 0),
        (resource.RLIMIT_CPU, 2),
        (resource.RLIMIT_NOFILE, 3),
    ):
        resource.setrlimit(kind, (limit, limit))
    ptr, uint, integer = ctypes.c_void_p, ctypes.c_uint32, ctypes.c_int
    lib.seccomp_init.argtypes = [uint]
    lib.seccomp_init.restype = ptr
    lib.seccomp_rule_add.argtypes = [ptr, uint, integer, ctypes.c_uint]
    lib.seccomp_load.argtypes = [ptr]
    lib.seccomp_syscall_resolve_name.argtypes = [ctypes.c_char_p]
    libc = ctypes.CDLL(None)
    if libc.prctl(38, 1, 0, 0, 0) != 0:  # PR_SET_NO_NEW_PRIVS
        raise RuntimeError
    ctx = lib.seccomp_init(0x00050000 | errno.EPERM)  # SCMP_ACT_ERRNO
    if not ctx:
        raise RuntimeError
    for name in (b"read", b"write", b"close", b"exit", b"exit_group", b"brk",
                 b"mmap", b"munmap", b"mremap", b"madvise", b"futex",
                 b"clock_gettime", b"rt_sigreturn", b"rt_sigprocmask"):
        syscall = lib.seccomp_syscall_resolve_name(name)
        if syscall < 0 or lib.seccomp_rule_add(ctx, 0x7FFF0000, syscall, 0) != 0:
            raise RuntimeError
    if lib.seccomp_load(ctx) != 0:
        raise RuntimeError
    # The read-only probes must be denied by the filter, not merely fail
    # because a file was absent or the open file limit was reached.
    for probe in (lambda: os.open("/dev/null", os.O_RDONLY), socket.socket, lambda: os.getpgid(0)):
        try:
            probe()
        except PermissionError as exc:
            if exc.errno == errno.EPERM:
                continue
        raise RuntimeError


def main():
    if (sys.platform != "linux" or not sys.flags.isolated or not sys.flags.no_site
            or not sys.flags.dont_write_bytecode or os.geteuid() == 0 or os.getuid() == 0
            or len(sys.argv) != 2 or sys.argv[1] not in SCRIPTS):
        return 77
    root = Path(__file__).resolve().parent
    common = (root / "_common_v1.py").read_bytes()
    script = (root / SCRIPTS[sys.argv[1]]).read_bytes()
    if len(script) + len(common) > 65536:
        return 77
    restrict()
    module = types.ModuleType("_common_v1")
    sys.modules[module.__name__] = module
    exec(compile(common, "_common_v1", "exec"), module.__dict__)
    exec(compile(script, "fixture", "exec"), {"__name__": "__main__"})
    return 1


if __name__ == "__main__":
    try:
        result = main()
    except Exception:
        result = 77
    sys.exit(result)
