# Offline reports on personal laptops

The existing `qabas replica` command provisions a trusted server, not a personal
offline client. A replica receives a full PostgreSQL copy, replicated objects,
the application's runtime secrets, and registry credentials. Read-only behavior
prevents writes to the standby; it does not restrict a laptop administrator from
reading local data and files. Do not use this role for general employee laptops.

## Proposed client model

1. Enroll a device with a scoped identity. The laptop opens an outbound TLS
   connection; no inbound port or WireGuard peer is required.
2. On the server, authorize the exact report types, entities, date range, and
   attachments the user may take offline. Build a versioned snapshot from those
   records. Never export PostgreSQL roles, application signing/encryption keys,
   GitHub/GHCR tokens, or MinIO administrator credentials.
3. Store the snapshot in a local encrypted database. Keep its decryption key in
   the operating system's protected key store and require local user sign-in.
   Disk encryption helps against theft, but a device administrator can still
   access data while the application is unlocked.
4. Render authorized reports locally from packaged, versioned templates. Use the
   Windows print dialog or the Linux print service. The client is read-only and
   does not run the server API, PostgreSQL, MinIO, or jsreport.
5. Sync by outbound requests when online. Apply snapshots atomically, display
   the last successful sync time on every offline report, and retain the previous
   snapshot if a download is interrupted.
6. Give device credentials a limited scope and lifetime. Server-side revocation
   blocks future sync; it cannot erase data already held by a disconnected device.
   Define local expiry and remote wipe behavior with that limitation visible.

Before rollout, test enrollment, a full offline restart, representative report
printing, interrupted sync, device loss, and the allowed-data boundary. The
report/product application must implement this client and server export API;
the CLI alone cannot turn a full replica into a limited offline client.
