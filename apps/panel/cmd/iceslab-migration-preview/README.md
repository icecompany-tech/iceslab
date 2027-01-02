# Offline subscription migration rehearsal

Run from the repository root with Go 1.27.3 and a synthetic export. The command
reads one UTF-8 JSON document from stdin, writes one report to stdout and accepts
no flags. It has no database, network, credential, or apply path.

```sh
go run ./apps/panel/cmd/iceslab-migration-preview < apps/panel/cmd/iceslab-migration-preview/testdata/rehearsal.json
go test ./apps/panel/internal/subscribers/migrationpreview ./apps/panel/cmd/iceslab-migration-preview
```

Two empty arrays produce a batch-wide review with `EMPTY_BATCH` and no row
numbers. A first import with an empty current array and a populated desired
array is valid.

The example proposes one creation. To rehearse replay, copy the desired array
into current and submit both. The result has one unchanged account and equal
digests. Reduce `remainingBytes` on the desired side to see a delta. Change
`publicIp` while keeping `keepIp` true to see `REQUIRED_IP_CHANGED`.

## Schema 1

[Complete example](testdata/rehearsal.json). Every key is mandatory and case
sensitive. Empty collections are arrays. Unknown, repeated and null fields are
invalid. Maximum document size is 32 MiB.

- `current` and `desired` are **complete** snapshots for the same migration
  scope, including existing owners of all affected resources. Match users by
  opaque `externalId` and purchases by globally unique `leases[].id`. Names
  and group membership cannot establish ownership. Resolve ambiguous or shared
  services before export. Use `rights` and `denied` for allow and deny sets.
- `plan` is the product ID. Account and lease `status` values are `active`,
  `paused` and `disabled`. A disabled account or paused purchase still reserves
  resources. Report disappearance for review. Supply explicit status changes.
- `paidUntil`, `resetAt` and lease `until` are absolute UTC timestamps with
  second precision, like `2030-02-01T00:00:00Z`. `remainingBytes` and
  `deviceLimit` are nonnegative integers. The adapter maps product conventions
  before export. Supply the effective device allowance in increasing order.
  A smaller device allowance, suspended access, removed or newly denied rights,
  a suspended lease or a changed dedicated node require manual reconciliation.
  V1 has no override for these reductions. Reconcile the authoritative snapshots
  before retrying. A smaller remaining byte balance can reflect consumption.
  Verify usage independently before exporting. The comparison performs no
  wall-clock expiry or quota arithmetic.
- A lease of kind `ip` has one address. A `dedicated_node` lease reserves the
  entire `nodeId` even with one address. Include all addresses. A competing IP
  claim on that node blocks both users. Missing accounts, disappeared leases,
  shorter paid terms, lost denies and duplicate assignments require review.
- For each address, `sourceIp` is the originally contracted public IP and
  `publicIp` is the proposed public IP. Use a stable source across snapshots.
  A change requires `keepIp=false` and explicit `replacementApproved=true`.
  Flags record prior decisions. The command cannot verify approval, ownership,
  reachability, pool availability or the NAT mapping.

## Reading the report

Rows reference one-based positions in each input list. Each unique external ID
has action `create`, `update`, `unchanged` or `review`. Review `changedFields`,
`issues` and `clientAction` before preparing any rollout. `refresh_profile`
means the operator should arrange a fresh profile. It does not prove download,
admission or a successful connection.

When there are no blocked rows, compare `currentDigest` and `desiredDigest`.
Each is the SHA-256 of the normalized list encoded by Go's JSON encoder with
its final line feed. Sorting accounts, rights, denials, leases and addresses
makes order irrelevant. Keep digests and reports local to the rehearsal.

The compiled binary exits 0 for a clean comparison, 1 for blocked accounts and
2 for invalid input, arguments or a failed write. Stop the wave on any nonzero
exit. The `go run` wrapper may collapse nonzero statuses. No result authorizes
a live cutover. Verify separate database, API, actual device, revocation and
restore checks on an isolated deployment before acceptance.
