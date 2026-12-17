#!/bin/sh
set -eu

trace_id=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')
span_id=$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n')
now=$(date +%s)
start=$((now * 1000000000))
end=$((start + 10000000))
metric_value=$(od -An -N4 -tu4 /dev/urandom | tr -d ' ')

trace_payload=$(cat <<JSON
{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"qabas.synthetic"}},{"key":"service.namespace","value":{"stringValue":"qabas1"}},{"key":"deployment.environment.name","value":{"stringValue":"synthetic"}},{"key":"deployment.version","value":{"stringValue":"smoke"}}]},"scopeSpans":[{"scope":{"name":"qabas-observability-smoke"},"spans":[{"traceId":"$trace_id","spanId":"$span_id","name":"synthetic.request","kind":2,"startTimeUnixNano":"$start","endTimeUnixNano":"$end","attributes":[{"key":"qabas.synthetic","value":{"boolValue":true}}],"status":{"code":1}}]}]}]}
JSON
)

metric_payload=$(cat <<JSON
{"resourceMetrics":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"qabas.synthetic"}},{"key":"service.namespace","value":{"stringValue":"qabas1"}},{"key":"deployment.environment.name","value":{"stringValue":"synthetic"}},{"key":"deployment.version","value":{"stringValue":"smoke"}}]},"scopeMetrics":[{"scope":{"name":"qabas-observability-smoke"},"metrics":[{"name":"qabas_synthetic_probe","unit":"1","gauge":{"dataPoints":[{"timeUnixNano":"$end","asDouble":$metric_value}]}}]}]}]}
JSON
)

curl --fail --silent --show-error -H 'Content-Type: application/json' \
  --data "$trace_payload" http://alloy:4318/v1/traces >/dev/null
curl --fail --silent --show-error -H 'Content-Type: application/json' \
  --data "$metric_payload" http://alloy:4318/v1/metrics >/dev/null

check_prometheus() {
  curl --fail --silent --show-error --get \
    --data-urlencode 'query=qabas_synthetic_probe{service_name="qabas.synthetic",deployment_environment_name="synthetic"}' \
    http://prometheus:9090/api/v1/query
}

check_trace() {
  curl --fail --silent --show-error "http://tempo:3200/api/traces/$trace_id"
}

attempt=0
while [ "$attempt" -lt 30 ]; do
  if check_prometheus | grep -q "\"$metric_value\""; then
    break
  fi
  attempt=$((attempt + 1))
  sleep 2
done
if [ "$attempt" -eq 30 ]; then
  echo "synthetic metric was not queryable in Prometheus" >&2
  exit 1
fi

attempt=0
while [ "$attempt" -lt 30 ]; do
  if check_trace | grep -q '"synthetic.request"'; then
    break
  fi
  attempt=$((attempt + 1))
  sleep 2
done
if [ "$attempt" -eq 30 ]; then
  echo "synthetic trace was not queryable in Tempo" >&2
  exit 1
fi

for datasource in prometheus tempo; do
  curl --fail --silent --show-error -u "$GRAFANA_USER:$GRAFANA_PASSWORD" \
    "http://grafana:3000/api/datasources/uid/$datasource/health" >/dev/null
done
curl --fail --silent --show-error -u "$GRAFANA_USER:$GRAFANA_PASSWORD" \
  http://grafana:3000/api/dashboards/uid/qabas-infrastructure | grep -q '"title":"Qabas Infrastructure"'

echo "Synthetic metrics and traces were ingested, queried, and visualized successfully."
echo "Synthetic data uses service.name=qabas.synthetic and deployment.environment.name=synthetic."
