# QabasOne telemetry integration contract

This contract is the infrastructure boundary for QabasOne services. The CLI
provisions the local collector and backends; application repositories own SDK
instrumentation. Telemetry is optional and must never be a prerequisite for
serving product traffic.

## Selected infrastructure

| Signal | Collector | Storage / query |
| --- | --- | --- |
| Container and OTLP logs | Existing Grafana Alloy | Existing Loki |
| Host and OTLP metrics | Existing Grafana Alloy | Prometheus |
| OTLP traces | Existing Grafana Alloy | Tempo |
| Visualization | Existing Grafana | Provisioned Prometheus, Tempo, and Loki sources |

Prometheus and Tempo use local named volumes and run as single-node services.
This avoids another database, a new collector, and an external telemetry
vendor. Their images are pinned and must be mirrored to the Qabas GHCR vendor
namespace before release. Prometheus stores metrics for 15 days by default;
Tempo stores traces for 168 hours; Loki keeps its existing 7-day default.

The full stack remains opt-in through `qabas logs ui up --full`. `qabas logs ui
up` without `--full` keeps its existing lightweight Dozzle-only behavior.

## Endpoints and networking

The CLI creates the Docker `internal` network `qabas1-telemetry-ingest`. It
connects Alloy and the current QabasOne API, frontend, and worker containers to
that network after deployment. If network creation or attachment fails, the
product deploy still succeeds and reports a warning. A later deploy or
`qabas logs ui up --full` retries attachment.

Applications use the Docker DNS name `alloy` on this private network:

| Protocol | Endpoint | Signal paths |
| --- | --- | --- |
| OTLP/gRPC | `alloy:4317` | traces, metrics, logs |
| OTLP/HTTP protobuf | `http://alloy:4318` | `/v1/traces`, `/v1/metrics`, `/v1/logs` |

The application SDK should use OTLP/HTTP protobuf unless its runtime has a
specific gRPC requirement. Alloy forwards traces to `tempo:4317`, metrics to
Prometheus' private remote-write receiver, and logs through the existing Loki
redaction pipeline. These destination ports, Grafana's data source ports,
Prometheus, Tempo, Loki, and Alloy's admin interface are not published on the
host. Grafana remains bound to localhost as it is today.

The shared ingestion network is internal-only. Product services keep their
existing application networks; adding this isolated network does not replace
their normal connectivity. There is no `depends_on` relationship between
product services and the collector or storage containers.

## Required SDK environment

`qabas1-deploy` should set these non-secret variables for each instrumented
service. Values shown are examples; service names and release/environment
values must be supplied by the deployment templates.

```dotenv
OTEL_SERVICE_NAME=qabas-api
OTEL_RESOURCE_ATTRIBUTES=service.namespace=qabas1,deployment.environment.name=production,deployment.version=2.8.0
OTEL_EXPORTER_OTLP_ENDPOINT=http://alloy:4318
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_TRACES_EXPORTER=otlp
OTEL_METRICS_EXPORTER=otlp
OTEL_LOGS_EXPORTER=none
OTEL_PROPAGATORS=tracecontext,baggage
OTEL_TRACES_SAMPLER=parentbased_traceidratio
OTEL_TRACES_SAMPLER_ARG=0.1
OTEL_BSP_MAX_QUEUE_SIZE=2048
OTEL_BSP_SCHEDULE_DELAY=5000
OTEL_BSP_EXPORT_TIMEOUT=3000
OTEL_METRIC_EXPORT_INTERVAL=30000
OTEL_EXPORTER_OTLP_TIMEOUT=3000
```

`OTEL_LOGS_EXPORTER=none` avoids duplicating the current Docker stdout/stderr
log stream. A service can switch logs to OTLP after its logging/output behavior
is reviewed; those records still pass through Alloy's credential redaction
before Loki.

For gRPC, set `OTEL_EXPORTER_OTLP_ENDPOINT=http://alloy:4317` and
`OTEL_EXPORTER_OTLP_PROTOCOL=grpc`. Do not configure signal-specific endpoints
to Prometheus, Tempo, or Loki directly; the SDK contract terminates at Alloy.
Do not add secrets to OTEL environment variables or resource attributes.

## Identity, propagation, and bounded dimensions

- `service.name` is a stable, lowercase logical name (`qabas-api`, `qabas-app`,
  `qabas-dash`, `qabas-siraj`, or a stable worker name); never include a pod,
  container ID, user, tenant, or request ID.
- `service.namespace` is `qabas1`.
- `deployment.environment.name` is a controlled value such as `production`,
  `staging`, or `development`.
- `deployment.version` is the deployed QabasOne release. For development
  images, use the stable dev release identifier plus the short image revision.
- Use W3C Trace Context (`traceparent`) across HTTP and worker/message
  boundaries. Propagate `baggage` only for small, non-sensitive, bounded
  values. Do not trust inbound trace context as an authorization signal.
- HTTP spans use route templates (`/api/v1/parties/{id}`), not concrete paths.
  Metric dimensions may include service, route template, method, status class,
  and a bounded operation name. Never use raw URLs, SQL text, user/party IDs,
  email addresses, arbitrary exception messages, or trace/span IDs as metric
  labels.
- Keep custom metric names and units aligned with OpenTelemetry semantic
  conventions. Histograms should use stable latency units and bucket
  boundaries; counters should be monotonic. Do not create labels from request
  headers or query parameters.

## Sampling and sensitive data

Sampling is configured in the application SDK so parent-based decisions remain
consistent across a distributed trace. The default ratio is 10% via
`OTEL_TRACES_SAMPLER_ARG=0.1`; operators can change it per environment in
`qabas1-deploy` without changing the collector. Keep all error traces only if
the application SDK explicitly supports and can afford that policy; do not
silently override the configured ratio in Alloy.

The Alloy trace pipeline removes authorization/cookie/secret-like attributes,
request bodies, SQL statement text, and full URLs/query strings before Tempo.
The OTLP log pipeline removes secret-like attributes and sends log bodies
through the same Loki redaction stages used by Docker logs. Applications must
still avoid recording credentials, payment data, personal data, raw SQL values,
or request/response bodies; collector redaction is defense in depth, not a
license to emit sensitive payloads.

## Failure behavior and operational limits

Each SDK must use a batch/async exporter with a bounded queue and short export
timeout. If `alloy` is unreachable, the SDK drops or retries telemetry within
that bounded queue, records a rate-limited diagnostic, and continues the
business operation. Never synchronously wait for export in an HTTP response,
database transaction, or job acknowledgement.

The collector and storage services have CPU scheduling weights, configurable
auxiliary CPU caps, memory limits, readiness
checks, bounded retention, and isolated internal networks. Defaults can be
overridden with:

| Variable | Default |
| --- | --- |
| `QABAS_LOGS_RETENTION` | `7d` |
| `QABAS_METRICS_RETENTION` | `15d` |
| `QABAS_TRACES_RETENTION` | `168h` |
| `QABAS_CPU_SHARES_AUXILIARY` | `256` |
| `QABAS_LOKI_CPU_LIMIT` | `1.5` |
| `QABAS_GRAFANA_CPU_LIMIT` | `1.0` |
| `QABAS_ALLOY_CPU_LIMIT` / `QABAS_ALLOY_MEMORY_LIMIT` | `0.50` / `512m` |
| `QABAS_PROMETHEUS_CPU_LIMIT` / `QABAS_PROMETHEUS_MEMORY_LIMIT` | `1.0` / `384m` |
| `QABAS_TEMPO_CPU_LIMIT` / `QABAS_TEMPO_MEMORY_LIMIT` | `1.0` / `384m` |

CPU shares are relative scheduling weights under contention, not reserved CPU
percentages. Auxiliary caps are ceilings; Grafana, Loki, Alloy, Prometheus, and
Tempo use 256 shares by default. The telemetry smoke job has no CPU quota.

`qabas logs ui status`, `qabas logs retention`, and `qabas doctor` report
service health and telemetry volume pressure. Autopilot warns when any
observability volume exceeds the existing 5 GiB warning threshold; it never
deletes telemetry volumes.

## Frontend rules

Browsers cannot reach the private Alloy network and no public OTLP endpoint is
provided. Frontends should propagate W3C `traceparent` on same-origin API
requests so browser navigation and interactions can be correlated with server
spans. Exporting browser spans requires a reviewed same-origin relay/proxy with
strict CORS, payload, and rate limits; do not expose Alloy OTLP ports publicly.
Real User Monitoring dashboards remain deferred until that relay and frontend
data contract are approved.

## Synthetic validation

Run `qabas logs ui verify` after `qabas logs ui up --full`. It sends one
synthetic metric and trace through OTLP/HTTP, queries Prometheus and Tempo,
checks Grafana data sources, and confirms the infrastructure dashboard is
provisioned. The signal identity is `service.name=qabas.synthetic` with
`deployment.environment.name=synthetic`; the data is synthetic, not a
production baseline, and remains subject to normal retention.

The provisioned **Qabas Infrastructure** dashboard uses live host metrics
collected by Alloy's Unix exporter: CPU, memory, filesystem, network, and
scrape health. **Qabas Telemetry Health** shows Prometheus series and storage.
No application endpoint or SQL dashboard is populated until application
instrumentation is deployed.

## Downstream repository work

### `qabas1-deploy`

- Mirror the pinned Prometheus, Tempo, and synthetic-verifier images into the
  vendor namespace before publishing a compatible CLI release.
- Keep app/worker containers in the existing `qabasone` Compose project and
  use stable Compose service labels so the CLI can attach the intended
  services to the internal telemetry network.
- Supply `OTEL_SERVICE_NAME`, resource identity attributes, OTLP endpoint and
  protocol, sampling ratio, bounded processor settings, and export timeout in
  API/worker/frontend server environment files.
- Set release and environment resource values from the actual deployment
  state. Do not publish OTLP, Prometheus, Tempo, or Loki host ports or add
  `depends_on` edges from product services to telemetry.

### `qabas1-api` and worker services

- Add OpenTelemetry SDK initialization, HTTP server/client instrumentation,
  W3C context propagation, SQL client spans, and HTTP/SQL metrics.
- Use route templates, bounded metric dimensions, and semantic-convention
  names. Exclude SQL text, request/response bodies, auth headers, and sensitive
  identifiers.
- Make instrumentation optional and bounded; failed exports must never fail
  requests, writes, or job acknowledgements.

### Frontend repositories

- Propagate `traceparent` on same-origin API calls and instrument navigation,
  rendering, and interaction locally.
- Do not export directly to Alloy from a browser. Coordinate a private/same-
  origin relay before enabling frontend OTLP export or RUM dashboards.
