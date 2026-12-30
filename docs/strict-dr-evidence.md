# Strict DR evidence gate

**Current result: isolated drills pending.** The production CLI has no bound
PostgreSQL-and-MinIO durability verifier. Keep strict promotion disabled until
the lab meets the gate and the release has explicit approval. The current
local-only mode does not grant cross-node promotion.

## Fault model and recovery objectives

The drill covers loss or pause of either data node, asymmetric network
partitions, loss of a witness majority, PostgreSQL or object replication lag,
loss of the object destination, stale configuration, and an old writer
restarting with active sessions. Exercise both API and direct data paths.
Assume separately controlled witness failure domains and credentials. Record
clock skew, storage durability assumptions, and what privileged operators can
do. Simultaneous destruction of every durable copy is outside the zero-loss
claim and belongs to the backup/restore drill.

**RPO target:** zero acknowledged writes within the verified fault model.
An acknowledgment means the client received application success for the
business transaction, and the exact object versions referenced by its database
rows are durable on the selected recovery site. Include deletes, overwrites,
and tombstones. For an ambiguous client outcome, preserve the operation ID
and reconcile it before retrying. For direct PostgreSQL and object ingress,
either demonstrate equivalent guarantees or prove that those write paths are
denied within the declared trust boundary.

**RTO:** record observed times from fault injection to old-writer fencing,
verified durable target, first valid write acknowledgment, and restored
read-only serving. Set a release target with the operators after measurements.
Treat an unavailable durability or fencing proof as unavailable write
service. Read-only DR remains available under its verified lag and access
policy, with observed data age visible to the operator.

## Inputs and evidence

Pin CLI, API and Deploy commits, image digests, PostgreSQL and MinIO versions,
the exact manifest and overlays, backup identifiers, and the client workload
revision. Record three independent authenticated witness hosts, including
failure domains, durable storage and credential isolation. Use disposable
application data and sanitized logs. Do not put tokens, passwords, or source
data in the report.

Run `qabas dr check --json` on the lab writer. It captures this session's
PostgreSQL settings and the writer's replication rows. Capture `qabas dr lease
show --json` and `qabas dr status --json` from the relevant nodes alongside
the application workload log. A synchronous sender alone is insufficient.
Confirm the application role cannot override acknowledgment settings, that
the named physical standby has flushed the acknowledged LSN, and that loss
of that standby blocks acknowledgments within the tested policy.

For each unique workload ID, record whether the client saw success, the row
and durable LSN evidence, and the destination version and content hash for each
object. Match overwrite and delete evidence to exact versions and tombstones.
Compare against the application persistence findings in
[API #230](https://github.com/qabas1/qabas1-api/issues/230). An object
replication rule or an observed sentinel does not establish application
acknowledgment semantics.

| Drill | Evidence required | Result |
| --- | --- | --- |
| Partitions in both directions, witness loss, and stale lease or registry | Witness epochs and grants, fail-closed writes when authority is unverified, and zero concurrent writers at API, SQL, and object endpoints | Pending |
| Old writer paused and rebooted | Old epoch rejected after restart and prior database sessions and object credentials remain fenced | Pending |
| Synchronous standby loss or WAL lag | Acknowledgment blocks or the eligible standby retains every acknowledged PostgreSQL write | Pending |
| Object lag, destination unavailable, overwrite, and delete | Every acknowledged row references the correct durable object versions or tombstones, otherwise application success is blocked | Pending |
| Backup verification and restore | Isolated restore of PostgreSQL and object data, consistency check and measured restore time | Pending |
| Read-only DR and rejoin | Read-only service works under the recorded access and lag policy, with former writer retained as a standby after controlled rejoin | Pending |

## Release and rollback

Run workload checks before and after planned switchover. Do not open target
writes before verifying prior-writer fencing, witness authority, migrations,
and durable acknowledgments. Use a fresh epoch for any subsequent handoff.
Do not roll back acknowledged writes by switching traffic to a node that may
lack them. Rejoin or rebuild the former writer as a verified standby and
reattest the same evidence before failback. Use verified immutable backups
when both live copies are uncertain.

For the release record, attach exact inputs, per-drill observed results,
measured RTOs, unresolved gaps, and approval. The promotion-time verifier
must independently verify live target durability and old-writer fencing.
Keep strict promotion disabled if that verifier is absent or any required
evidence is inconclusive.
