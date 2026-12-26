"""Exercise the automatic Go recovery guard without Docker."""

from contextlib import ExitStack
import fcntl
import importlib.util
from pathlib import Path
import tempfile
import unittest
from unittest.mock import call, patch


spec = importlib.util.spec_from_file_location("go_recover", Path(__file__).with_name("go-recover.py"))
recovery = importlib.util.module_from_spec(spec)
spec.loader.exec_module(recovery)


class RecoveryGuardTest(unittest.TestCase):
    def setUp(self):
        workspace = tempfile.TemporaryDirectory()
        self.addCleanup(workspace.cleanup)
        self.base = Path(workspace.name) / "iceslab-go-test"
        self.root = self.base / "src"
        self.root.mkdir(parents=True)
        self.lock = self.base / "install.lock"
        self.lock.touch()
        self.rollback = self.base / "rollback"
        self.revision = "a" * 40
        (self.base / "installed").write_text(self.revision + "\n")
        self.ids = {"api": "1" * 64, "sub": "2" * 64, "frontend": "3" * 64}
        self.running = {self.ids["api"]}
        patches = ExitStack()
        self.addCleanup(patches.close)
        self.inventory = patches.enter_context(patch.object(
            recovery, "container", side_effect=lambda project, root, role: self.ids[role],
        ))
        patches.enter_context(patch.object(recovery, "state", side_effect=self.container_state))
        self.docker = patches.enter_context(patch.object(recovery, "docker", side_effect=self.docker_start))
        self.git = patches.enter_context(patch.object(recovery.subprocess, "check_output", return_value=self.revision))

    def container_state(self, cid):
        running = cid in self.running
        return {
            "status": "running" if running else "exited",
            "healthy": running,
            "network": "container:" + self.ids["api"],
            "restart": "unless-stopped",
            "code": 0 if running else 128,
            "error": "" if running else "cannot join network namespace of " + self.ids["api"],
        }

    def docker_start(self, *args):
        self.assertEqual(args[0], "start")
        self.running.add(args[1])

    def assert_no_recovery_operations(self):
        self.git.assert_not_called()
        self.inventory.assert_not_called()
        self.docker.assert_not_called()

    def test_pending_marker_blocks_even_when_inventory_is_complete(self):
        attempt = self.rollback / "attempt"
        attempt.mkdir(parents=True)
        marker = attempt / "rollback-required"
        for contents in ("phase=pre-migration\n", "phase=attempted\n", ""):
            with self.subTest(contents=contents):
                marker.write_text(contents)
                with self.assertRaisesRegex(SystemExit, "unfinished Go recovery is pending"):
                    recovery.recover_installation(self.root)
                self.assert_no_recovery_operations()

    def test_scan_error_under_install_lock_blocks_recovery(self):
        self.rollback.mkdir()

        def denied(path):
            self.assertEqual(path, self.rollback)
            with self.lock.open("r") as probe:
                with self.assertRaises(BlockingIOError):
                    fcntl.flock(probe, fcntl.LOCK_EX | fcntl.LOCK_NB)
            raise PermissionError("denied fixture directory")

        with patch.object(Path, "iterdir", denied):
            with self.assertRaisesRegex(SystemExit, "cannot check for pending Go recovery"):
                recovery.recover_installation(self.root)
        self.assert_no_recovery_operations()

    def test_no_pending_marker_allows_normal_recovery(self):
        old_attempt = self.rollback / "attempt"
        old_attempt.mkdir(parents=True)
        (old_attempt / "pre-migration-failure").touch()
        (self.rollback / "rollback-required").touch()

        for sub_image in ("", "GO_SUB_IMAGE=iceslab-sub:current\n"):
            with self.subTest(split=bool(sub_image)):
                env = self.base / "go.env"
                saved = "GO_PANEL_IMAGE=iceslab-backend:current\n" + sub_image
                env.write_text(saved)
                self.running = {self.ids["api"]}
                self.docker.reset_mock()

                self.assertEqual(recovery.recover_installation(self.root), ["sub", "frontend"])
                self.assertEqual(self.docker.call_args_list, [
                    call("start", self.ids["sub"]), call("start", self.ids["frontend"]),
                ])
                self.assertEqual(env.read_text(), saved)


if __name__ == "__main__":
    unittest.main()
