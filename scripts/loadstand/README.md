# Load stand

## Go workload check

From the repository root, use the same local images as the Go Compose test.
The runner needs Python 3, Node.js 22+, OpenSSL 3, Docker Compose v2 and
locally cached postgres:16-alpine, redis:7-alpine and grafana/k6:1.3.0.

```sh
export GO_PANEL_IMAGE=iceslab-backend:local
export GO_WEB_IMAGE=iceslab-frontend:local
export GO_SUB_IMAGE=iceslab-sub:local
export GO_NODE_IMAGE=iceslab-node:local
export GO_SYNTH_IMAGE=iceslab-synth:local
docker build -f apps/panel/Dockerfile --target runtime -t "$GO_PANEL_IMAGE" .
docker build -f apps/panel/Dockerfile --target sub -t "$GO_SUB_IMAGE" .
docker build -f apps/panel-web/Dockerfile -t "$GO_WEB_IMAGE" .
docker build -f scripts/loadstand/synth.Dockerfile -t "$GO_SYNTH_IMAGE" apps/node
python3 -I scripts/loadstand/test-go-b2.py
```

The runner creates a fresh project and uses docker-compose.go-b2.yml over
docker-compose.go.yml. All database clients use iceslab_b2. Only nginx is
published on a random loopback port. The operator is created locally before
setup.mjs logs in. Node.js runs the setup and push clients on the host.
The server processes use Go. The fixture contains 120 users, 90 active,
192 devices and three synthetic nodes. The runner waits for the profile
revision to reach all three and checks the active counters per node.

Three k6 clients run concurrently for ten seconds each. The subscription
client checks VLESS content in plain, Mihomo, sing-box and Xray JSON responses
with VERIFY_BODIES=1. The runner compares request and journal counts and
checks for sequence gaps. It also matches each sale to three River add
acknowledgements and the corresponding synthetic agent events. Sales create
users only. The screens client reads five operator endpoints. The runner
removes the project, volumes and temporary credentials on exit.

This short test verifies the workload. Capacity measurements require dedicated
resources, separate generators, sustained background traffic and longer runs.
The instructions below describe the original production stack.

### Expiry and quota wave

Run `python3 -I scripts/loadstand/test-go-b2.py --limit-wave` with the same
image variables. This starts a separate disposable project. One synth-agent
process models three nodes. All three must receive the full roster of 1,001
users and apply the new profile revision before the wave begins.

One transaction changes the expiry time for 500 users and sets another 500
at or above quota. The scheduler owns the status changes. The runner times
convergence from that transaction through 1,000 completed reconciliation jobs
and 3,000 acknowledged removals. It checks the exact user and node pairs in
the agent log, rejects repeated removals or restored access, and waits for
a subsequent stats poll on each node. The unaffected user remains on all three
nodes and is counted online on one. Five original links cover both ends of
each cohort and the control through the file and JSON routes.

The timings include the wait for scheduled work and local polling overhead.
This case measures a single wave on a small fleet. The longer background,
burst and overnight runs still require dedicated resources.

### Measure tables on the Go schema

Use the same images and run one cell at a time. For example, run
`python3 -I scripts/loadstand/test-go-b2.py --volume z`, then repeat with
`--volume p30` or `--volume p200`. Each invocation creates a new project and
removes its volumes when finished. Allow at least 50 GiB free both on the
host and inside the PostgreSQL volume. On Docker Desktop the virtual disk
may report more free space than the host.

The runner creates nodes, hosts and groups through the Go API, verifies
three distinct nodes per group, then stops the application before seeding.
After vacuum it checks the row counts and reports data, index and total
bytes for six tables and the database size from pg_database_size. These
figures exclude WAL and Docker storage overhead. The runner checks for
remaining project containers, networks and volumes after teardown.
It does not exercise the synthetic agents or measure serving capacity.

| Cell | Requests | Request days | Usage rows over 180 days |
| --- | ---: | ---: | ---: |
| Z | 648,000 | 90 | 734,760 |
| P30 | 102,384,000 | 90 | 2,397,600 |
| P200 | 106,176,000 | 14 | 15,984,000 |

P200 uses 316,000 devices at one request per device per hour for 14 days.
The 90-day estimate of 682,560,000 requests is outside this measurement.

## Original load stand

Measures a released panel at 30 000 and 200 000 users without changing it: every
number comes from outside the panel (Postgres, Redis, container stats, and the
time requests reach the synthetic fleet). Only for a throwaway database; the SQL
refuses any database not named `iceslab_b2`.

| File | What it does |
|---|---|
| `docker-compose.b2.yml` | Overlay on `docker-compose.prod.yml`: `pg_stat_statements`, the fleet, k6, the probe |
| `gen-env.sh` | Writes `.work/b2.env` with fresh secrets |
| `stand-init.sql` | The extension, in a schema of its own |
| `setup.mjs` | Admin, profile, nodes, hosts and squads through the panel's API; writes the fleet file |
| `seed.sql` | Users, devices and history of one cell |
| `tokens.sql` | The token and device list k6 asks with |
| `k6/sub.js`, `k6/sales.js`, `k6/screens.js` | Subscription load, user creation, admin screens |
| `probe.sh`, `collect.sql` | Samples around a scenario and what Postgres says after it |
| `expire-wave.sql`, `expired-history.sql` | Prepare the expiry and daily-cleanup scenarios |
| `analyze.mjs`, `summary.mjs` | Read the fleet's event log and k6's summaries |
| `snapshot-users.sql` + `apps/node/cmd/snapshot-probe` | Size of a subscription snapshot |

The fleet is `apps/node/cmd/synth-agent`: real agent servers with a stand-in core.

## A run

```sh
c="docker compose -p iceslab-b2 --env-file scripts/loadstand/.work/b2.env \
  -f docker-compose.prod.yml -f scripts/loadstand/docker-compose.b2.yml"
bash scripts/loadstand/gen-env.sh https://stand.example.com
$c up -d --build
psql_in() { docker exec -i iceslab-prod-postgres psql -X -U iceslab -d iceslab_b2 "$@"; }
psql_in < scripts/loadstand/stand-init.sql

set -a; . scripts/loadstand/.work/b2.env; set +a
PANEL_URL=http://127.0.0.1:2680 node scripts/loadstand/setup.mjs 20 <fleet-ip> 3
psql_in -v users=30000 -v active=22200 -v devices=47400 -v history_rows=102384000 -v history_days=90 \
  -v usage_days=180 < scripts/loadstand/seed.sql
psql_in -q < scripts/loadstand/tokens.sql > scripts/loadstand/.work/tokens.csv

B2_REACH=3 $c --profile synth up -d --build synth   # on one machine; or on the load VPS

$c --profile probe run -d --rm --name b2-probe probe start p30-bg
$c --profile k6 run --rm -e MODE=steady -e RATE=13 -e DURATION=60m \
  -e OUT=/work/raw/p30-bg/sub.json k6 run --quiet /scripts/sub.js
$c --profile probe run --rm probe stop p30-bg

node scripts/loadstand/summary.mjs scripts/loadstand/.work/raw/p30-bg/sub.json
node scripts/loadstand/analyze.mjs scripts/loadstand/.work/events.ndjson scripts/loadstand/.work/raw/p30-bg
```

A push to the whole fleet is `node scripts/loadstand/push.mjs` between a probe's start
and stop. `B2_BACKEND_MEM` and `B2_NODE_OPTIONS` raise the backend's ceilings, which at
148 000 active users and 50 nodes it needs: at the default 512m heap the first push
kills it.

`RATE_LIMIT_SUB_*` are raised in the env file, otherwise one source address hits
them within seconds. What a client population needs is a separate question.

## Device counts for the load cells

| Cell | Users | Active users | Devices | Nodes |
| --- | ---: | ---: | ---: | ---: |
| Z | 30,000 | 6,804 | 14,521 | 5 |
| P30 | 30,000 | 22,200 | 47,400 | 20 |
| P200 | 200,000 | 148,000 | 316,000 | 50 |

The five nodes in Z are a test assumption. Pass the device count as
`-v devices=47400` for P30. If omitted, the seed selects the table value by
active user count, or rounds 2.13 devices per active user for a custom cell.
The seed checks the device total and every day of traffic history before committing.
It accounts for squads that reach just one node. Check the exported token row
count against the same target before starting k6.

Use an empty disposable stand after running setup. A missing node binding,
invalid population or incomplete history fails the seed. Population, history
and index changes commit together. Vacuum runs after commit. If it fails,
retry maintenance separately or recreate the disposable stand before reseeding.

### Expiry and daily history cleanup

Use only a disposable database named `iceslab_b2` initialized with
`stand-init.sql` (the `b2` schema) and `seed.sql`. Run these preparations
separately on fresh copies of the fixture.

* `psql -X -d iceslab_b2 -v wave=1000 -f expire-wave.sql` changes only
  expiry timestamps of active synthetic users. The scheduler owns status
  changes and membership reconciliation. Insufficient candidates roll back.
* `psql -X -d iceslab_b2 -v rows=7600000 -v active=148000 -f expired-history.sql`
  adds one UTC day 92 days ago. The expected active population must match.
  A second insert on the same day fails. This prepares rows only.

The separate Go `TestRetentionRiverHistory` requires an empty, isolated
`iceslab_retention_history_river_test` database on IPv4 loopback through
`ICESLAB_RETENTION_HISTORY_RIVER_TEST_DATABASE_URL`. It checks a real River
delete and a zero-row retry at the same scheduled time. For the manual
large run set `ICESLAB_RETENTION_LARGE=1` and use a Go test timeout of at
least 23 minutes. It loads 7,600,000 expired requests for **one synthetic
user** and keeps two rows at and just above the cutoff. This isolates
delete correctness. It does not measure concurrent request latency, the
full P200 population, or disk reclamation.
