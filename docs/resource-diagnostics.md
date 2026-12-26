# Resource diagnostics

`qabas resources` runs the read-only verifier shipped by the installed
`qabas1-deploy` bundle. The deploy repository owns Compose defaults and the
measurement implementation; the CLI passes the installed config directory,
project selection, and diagnostic settings to it.

## Commands

```sh
sudo qabas resources
sudo qabas resources --interval 30
sudo qabas resources --watch --interval 5
sudo qabas resources --service api
sudo qabas resources --service postgres --json
sudo qabas resources policy
sudo qabas resources verify
sudo qabas resources verify --json
```

The default command samples once (10 seconds by default). `--watch` refreshes
until Ctrl+C. `policy` renders the active Compose CPU shares, optional CPU
caps, memory and PID limits. `verify` compares running and stopped project
containers with that policy and returns a nonzero result for violations.
Service and project filters apply to runtime inspection. The verifier requires
Linux, Docker Engine, cgroup v2, Bash, jq, awk, df and getconf on the host.
An older deployment without the utility gets an upgrade hint; `qabas top`
continues to provide its existing host view.

Sampling and diagnostic thresholds can be set in `/etc/qabasone/.env`:

| Variable | Default | Meaning |
|---|---:|---|
| `QABAS_RESOURCE_SAMPLE_INTERVAL` | `10` | Sample interval, 1–3600 seconds |
| `QABAS_RESOURCE_THROTTLE_THRESHOLD` | `5` | Warn at or above this throttled-period percentage |
| `QABAS_RESOURCE_CPU_PRESSURE_THRESHOLD` | `10` | CPU PSI `some.avg10` warning percentage |
| `QABAS_RESOURCE_MEMORY_PRESSURE_THRESHOLD` | `10` | Memory PSI `some.avg10` warning percentage |
| `QABAS_RESOURCE_IO_PRESSURE_THRESHOLD` | `10` | I/O PSI `some.avg10` warning percentage |

Flags override these values. Thresholds accept 0 through 100. The CLI only
passes `QABAS_RESOURCE_*` values to the verifier; it does not forward unrelated
environment settings.

## JSON schema version 1

`--json` writes one JSON object to stdout, with no ANSI sequences or progress
text. Times are UTC. Byte counts, CPU microseconds, percentages, seconds,
shares and core-equivalent rates are named in fields or units. Unavailable
measurements are `null`; unlimited CPU quota is represented by
`cpuQuotaUnlimited: true` and `configuredCpuQuotaCores: null`.

Top-level fields are `schemaVersion`, `collectedAt`, `intervalSeconds`,
`host`, `containers`, `diagnostics`, and `policyViolations`. Host fields
include logical CPUs, CPU usage/idle/steal/I/O wait percentages, load averages,
memory and swap byte counts, filesystem capacity, and host PSI. Each container
includes Compose project/service/name/replica/state, usage in percent and
cores, configured quota and period, effective inherited quota, configured
shares and cgroup weight, period and throttle deltas, throttle percentage and
microseconds, cgroup PSI, memory usage/limit/events, effective cpuset, tier,
and policy compliance with violation strings.

All CPU percentages are 0–100 values. `cpuUsageCores` is the number of
logical-core equivalents used during the sample window. `throttledPercent` is
throttled scheduling periods divided by elapsed scheduling periods. Pressure
objects preserve kernel `some` and `full` values and include `avg10`, `avg60`,
`avg300`, and cumulative `total` when exposed by the kernel.

## Migration and compatibility

The current deploy policy uses relative CPU shares for scheduling and removes
quotas from critical, operational and ordinary worker tiers. Only documented
auxiliary workloads retain configurable hard caps. Old environment variables
such as `QABAS_API_CPUS` and `QABAS_POSTGRES_CPU_LIMIT` are ignored by current
Compose and produce an actionable warning during deploy/upgrade. Remove those
obsolete values; use `QABAS_CPU_SHARES_*` for priority and the documented
auxiliary `*_CPU_LIMIT` variables for explicit caps.

The verifier is fetched as an optional release asset and staged with Compose.
It is promoted only after the Compose switch. Older deploy refs without the
asset remain deployable and remove a previously staged verifier on rollback.
No previously published release artifact is rewritten. Worker pool schema
version remains 1: older catalogs with `limits.cpu` remain readable, while
current catalogs put `cpu_shares` under `scheduling` and keep memory/PID/any
exceptional CPU limits under `limits`.

## Safe rollout and rollback

1. Roll out the deploy repository changes through the normal immutable release
   process, then upgrade the CLI that fetches and installs the verifier.
2. Before changing production, render the exact Compose overlays and inspect
   `qabas resources policy`; verify tiers, shares, hard caps, memory/PID limits,
   replica counts and health.
3. Capture a baseline, deploy in a maintenance window, and compare service
   health, API latency, database pool/transaction latency, worker queue depth,
   CPU use, throttling, CPU/memory/I/O PSI, steal, disk latency and replication
   lag under representative traffic.
4. For rollback, use the existing CLI rollback flow to restore the prior
   immutable deploy ref and Compose bundle. Keep the prior release available;
   do not edit a published artifact. Confirm health and rerun `resources
   verify` after rollback.

Shares express relative priority under contention; they neither reserve CPU
nor protect storage from contention. A parent cgroup quota can still restrict
all containers. Runtime behavior must be checked on the target Docker/cgroup
host; unit and Compose validation do not emulate kernel scheduling or PSI.
