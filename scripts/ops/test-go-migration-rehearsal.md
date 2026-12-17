# Go migration rehearsal

`test-go-migration-rehearsal.ps1` creates a fresh temporary PostgreSQL 18
cluster on `127.0.0.1`, creates only `iceslab_migration_rehearsal_test`, and
removes the cluster in `finally`. It runs the real
`internal/platform/schema.BootstrapStand` path and uses the local PostgreSQL
client tools for a verified custom-format dump/restore.

The test proves, on synthetic data only:

- clean Go installation;
- upgrade from a committed prefix of the public migration history;
- idempotent repeat;
- fail-closed checksum mismatch and recovery after restoring the checksum;
- dump/restore with migration history, a real synthetic River job, control/status
  data, and a probe row preserved;
- an N→N+1 tail rejected by the old verifier while the source N+1 objects stay
  intact, and a restored N that passes the old verifier twice without duplicate
  River/control effects.

It intentionally does not start the API or any River consumers, Redis, BullMQ,
or a release rollback process. Those are separate acceptance gates and must be tested on an
isolated release rehearsal before cutover. Existing application databases are
never selected: the harness requires the exact dedicated database name and
uses a random temporary cluster directory and port.

Run from PowerShell with PostgreSQL 18 installed:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\ops\test-go-migration-rehearsal.ps1
```

The script does not modify migration files, workflows, or production data.
