# Strict DR consistency requirements

**Deployment status:** Lease mode must now be selected explicitly with `qabas dr lease mode local-only` or `qabas dr lease mode strict`. An older registry without a mode fails closed. Local-only renews the node-local API lease without independent fencing and disables cross-node promotion and switchover. Strict mode requires at least three declared failure domains and reachable witnesses, and fences renewal when a promotable peer probe is unknown. Strict renewal, initial grants, promotion, and switchover also require a PostgreSQL-and-MinIO durability verifier. No production verifier exists yet, so strict mode deliberately stops writes. This is a safety stop, not a completed zero-loss DR system.

jsreport Studio now owns report templates in its own volume. Managed backups include that
volume for releases that declare jsreport, but replica synchronization does not replicate
it. Restore and verify the Studio data before issuing documents after a recovery; automatic
DR promotion cannot claim template availability until a replication check is added.

`qabas dr witness add NAME --url URL --failure-domain SITE` records the claimed failure domain. The CLI can reject duplicate names, endpoints, and declared domains and probe witness connectivity. It cannot prove that hosts or storage are physically independent; operators must verify this outside the CLI. Do not select strict mode until the full release gate below is satisfied. Mode changes are audited and the registry must be synchronized to every node.

## Non-negotiable invariants

1. Exactly one writer may accept business writes. The old writer must be fenced at the database and object-store write paths before a new writer is opened. A failed TCP or SSH probe is not proof of fencing. Promotion needs an independently witnessed lease and a verified fencing mechanism for the old writer, including after reboot.
2. Every acknowledged PostgreSQL commit must be durably present on the intended failover target. Configure PostgreSQL synchronous replication with a specifically named target, `synchronous_commit=on` or `remote_apply`, `fsync=on`, and protected server-side settings. Verify `pg_stat_replication.sync_state` and the exact target identity. An unavailable synchronous standby must block commits. Do not promote an asynchronous or unverified standby. A zero-second lag sample does not prove zero recovery point.
3. Every acknowledged object mutation must be durably present on the intended failover target. Current MinIO one-way bucket replication is asynchronous. For the AGPL MinIO product in use here, its documentation says `--sync` may still return a successful source `PUT` when replication fails; its implementation notes also say `DELETE` operations remain queued in sync mode. Do not transfer guarantees from MinIO AIStor documentation to this deployment. The application must verify the destination object version, content hash, and replication completion before acknowledging the operation, or use a storage architecture that provides an equivalent durable cross-site acknowledgment. Apply the rule to deletes and overwrites as well as uploads.
4. PostgreSQL rows and MinIO objects are separate systems. Attachment workflows need an explicit state machine or recovery protocol so an acknowledged accounting operation cannot reference an object that is absent after failover. Never present a partially durable operation as committed.
5. Witnesses must be at least three independently hosted, authenticated, and persistently stored voters. Three paths or files on the same machine are not independent. A CLI witness count cannot validate failure-domain independence.

## Current gaps outside this CLI workspace

- `qabas1-deploy/compose/compose.primary-replication.yaml` enables WAL streaming but does not configure `synchronous_standby_names` or force a synchronous commit policy.
- `qabas1-cli/internal/minioctl/minioctl.go` creates replication without `--sync`; changing that flag alone would still leave a successful-`PUT` loss window.
- `qabas1-api` uses `writer.json` to reject API mutations, but its lease check does not fence direct PostgreSQL or MinIO writers. When the writer-state file is not configured, `resolveWriterState` returns `holdsLease: true`; DR deployments must prohibit that fail-open path.
- The current promotion path has no durable proof that a selected standby received every acknowledged PostgreSQL commit or every acknowledged object mutation.
- The CLI durability hook is deliberately unbound in production. It must be backed by an end-to-end proof from the database, object store, and application before lease grants or writer transitions can succeed. A passing TCP probe or MinIO sentinel is insufficient.
- A delayed watchdog, paused host, root-level direct access, storage failure, or unverified clock skew can defeat a lease-based claim unless the fencing design and failure assumptions address them explicitly.

## Required release gate

Keep the new fail-closed CLI changes out of production until independent witnesses, PostgreSQL synchronous acknowledgment, object acknowledgment, database and object fencing, and promotion proofs have been implemented together. Exercise partitions in both directions, witness loss, standby loss, host pause/reboot, stale registry, and object-target failure. In every test, either the acknowledged write is present on the selected new writer or the client never receives success. A fault that cannot be proven safe must pause writes and refuse promotion.

Even this design cannot promise protection against simultaneous loss or corruption of every durable copy. Maintain verified, immutable backups and restore drills for that failure class.

## Status consumers

`qabas dr status --json` reports writer service observations in `writerStatus`.
`state` distinguishes `STARTING`, `STOPPED`, `READ_ONLY`, `RECOVERY`,
`AUTHORITY_UNKNOWN`, `UNKNOWN` and `WRITABLE`. `sqlReady: null` represents
an inconclusive probe. `transactionReadOnly` retains its existing meaning
(the PostgreSQL default setting), while `effectiveTransactionReadOnly`
reports the fresh session's effective setting. The read-only settings alone
do not establish fence ownership. `authority` reports validation of the
writer node, epoch, and expiry against its local lease and, in strict mode,
matching witness votes. MinIO health and DR readiness have separate fields.

For compatibility, `writerReachable` still indicates that SQL returned a
primary role, and `writerSeenBy` still lists WireGuard ping observations.
Neither field establishes writability, service health or loss of authority.
Use `writerStatus.state` to distinguish a stopped service from an unverified
one. The Deploy `scripts/dr-drill.sh` checks that expect
`PARTIAL_PARTITION` from host pings or `WRITER_DOWN` after losing contact
need to consume the explicit writer service state before running against
this status contract.

## Local-only renewal during startup

The local-only timer checks the enrolled node, current registry and local
writer record before granting a fresh API lease. Docker or SQL unavailability
on the same enrolled writer and epoch expires the API lease without stopping
PostgreSQL or MinIO. The next timer pass retries. A confirmed read-only setting
on an otherwise authorized writer also keeps the API lease expired.

A real fence records its reason, node, epoch, prior PostgreSQL setting and
step results in `<state-dir>/dr-audit/lease-fence.json`. A pending setting
change without confirmation requires operator verification. Preserve this
file and the current PostgreSQL configuration while investigating a fence.
An older fence without provenance cannot establish whether PostgreSQL's
read-only setting belongs to the CLI or to an administrator.

Before releasing a change to this path, use disposable HQ and DR1 nodes to
exercise cold boot, slow startup, Compose recreation and overlapping timer
and deploy runs. Verify that startup leaves both data services available and
that the API remains gated until renewal. Check three automatic renewals,
an application transaction with rollback, MinIO health and advancing DR
replay. Interrupt real fencing between steps and verify the journal, API
lease expiration and service stops. Roll back the binary only with the
writer's state and timer accounted for. An older timer can trigger the
original shutdown loop and does not interpret the fence journal.

## Recover a journaled local-only writer

Use this procedure on the enrolled writer, with direct physical standbys and
no topology changes in progress. Keep application ingress in maintenance and
keep direct PostgreSQL and MinIO write access isolated while staging. If fencing
stopped the services, an operator must inspect the recorded fence and stage the
existing PostgreSQL primary read-only, MinIO, and the API behind the expired
lease. Stop the renewal timer temporarily during staging if it is repeating the
fence, keeping the unit enabled. Leave the existing volume, setting, and lease
files in place. Recovery restarts the enabled timer while holding the operations
lock.

1. Run `qabas dr lease recover` (add `--json` for the full report). This is a
   read-only preflight. It checks the fence journal, the enrolled writer and
   expired epoch, the API containers' lease mounts, MinIO, and migration
   history. It checks each registered standby through its pinned SSH identity
   and matching registry, recovery role, timeline, replay and physical slot.
2. Run `qabas dr lease recover --apply --confirm <writer>` when the preflight
   reports `ready`. Apply restores the one journaled PostgreSQL setting,
   checks a new session and rolls back a temporary write. It preserves other
   settings, archives the journal and renews the same writer epoch. A result
   of `partial` means the operator should keep traffic isolated, inspect the
   reported refusal and retry the preflight. An interrupted setting change
   resumes only when the live policy matches one of the recorded states.
3. Run `qabas dr lease recover --verify` without manual lease renewals running
   in parallel. This observes three automatic timer renewals and checks API
   readiness, migration history, PostgreSQL, MinIO, and standby replay
   advancement. Restore ingress after it reports `verified`.

Legacy fences without a journal, unfinished fence mutations, administrator
read-only policies, mismatched timelines, conflicting or missing observations,
relay and cascading topologies, and strict mode require operator escalation.
Preserve the original configuration, lease, and fence audit for investigation.
The local-only recovery procedure assumes the operator controls direct
database and storage access and has isolated external writers during staging.

## References

- [PostgreSQL synchronous replication and commit guarantees](https://www.postgresql.org/docs/16/warm-standby.html#SYNCHRONOUS-REPLICATION)
- [PostgreSQL failover and old-primary fencing](https://www.postgresql.org/docs/16/warm-standby-failover.html)
- [AGPL MinIO replication modes and successful PUT after failed synchronous replication](https://minio.community/community/minio-object-store/administration/bucket-replication.html)
- [MinIO replication design, including queued deletes](https://github.com/minio/minio/blob/master/docs/bucket/replication/DESIGN.md)
