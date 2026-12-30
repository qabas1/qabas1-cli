# Fixed-writer CLI policy

Fixed-writer mode has one enrolled PostgreSQL writer. Loss of HQ leaves no
managed write destination. The CLI refreshes HQ's API authorization from local
identity and fresh database state. The check requires neither a witness vote
nor connectivity to a standby. Expiry, startup errors, and unavailable peers
do not make the CLI set PostgreSQL read-only or stop HQ data services.

## Enrollment boundary

The CLI accepts a provisioned schema 2 registry with `leaseMode: fixed-writer`
and a `fixedWriter` object containing the registered `node`, its existing
`epoch`, PostgreSQL `systemIdentifier`, and `credentialSHA256`. There must
be no witnesses, and each replica must have role `standby` and
`promotable: false`. The credential is independently provisioned on HQ in
`qabas-writer-identity/credential`, beside the CLI config directory
(`/etc/qabas-writer-identity/credential` by default on Linux). Use a private
file with at least 32 bytes of randomly generated data. Keep it outside
backup, replica synchronization, container volumes, and clone images.
Provisioning must restrict access to the trusted host administrator, including
with an ACL on Windows. The hash is the SHA-256 of the file's exact bytes.

The CLI rejects changes to the enrolled writer, epoch, credential hash, and
database identity through registry saves. It refuses grants, promotion,
switchover, rejoin, failback, generic restore, and automatic replica
provisioning and sync in this mode. Normal writable ingress rendered by the
CLI targets HQ alone. Status identifies the sole eligible writer and flags
replicas observed outside recovery. A schema 1 CLI rejects the new registry
when loading it. All binaries and timer unit paths must be inventoried and
verified before the registry switch, since commands outside the registry
path and privileged processes can still act on services.

## Unverified deployment requirements

This policy code is a CLI implementation for review. Keep production on its
existing policy until API and Deploy enforcement and the isolated drill are
verified.

- Provision every replica with a standby-only startup overlay and
  replica-specific credentials. Ensure missing writer authorization fails
  closed in the API. Restrict application SQL, object ingress, worker startup,
  container control and host/data volume access independently of the CLI.
- Use a deployment gate to reject older binaries, stale manifests and restored
  copies of the enrollment. Isolate any replica found outside recovery and
  revoke its routes. Recover HQ only through authorized, audited
  reprovisioning. Host and database administrators are trusted to protect this
  boundary.
- Verify migration and rollback while ingress stays gated. The original
  registry can be restored only with matching workloads and timer state and
  after the fixed enrollment is withdrawn under the reprovisioning procedure.
  The CLI cannot safely perform that rollback by switching a lease mode.
- Exercise HQ and two standbys alongside a WAL archiver in an isolated
  deployment. Record HQ reboot, stale timers, partition longer than the API
  lease, HQ loss, authorized HQ recovery, cloned data, conflicting identity,
  rejected promotion and blocked write routing. Record successful HQ writes
  during isolation, zero managed writes during HQ loss, continued replica
  write rejection and HQ-only resumption.
