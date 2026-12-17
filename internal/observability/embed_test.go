package observability

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/qabas1/qabas1-cli/internal/compose"
	"github.com/qabas1/qabas1-cli/internal/exitcode"
	"github.com/qabas1/qabas1-cli/internal/paths"
	"gopkg.in/yaml.v3"
)

func TestMaterializeWritesComposeAndConfig(t *testing.T) {
	dir := t.TempDir()
	p := paths.Paths{StateDir: dir}
	if err := Materialize(p); err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(p.LogsUIDir(), "compose.dozzle.yaml"),
		filepath.Join(p.LogsUIDir(), "compose.full.yaml"),
		filepath.Join(p.LogsUIDir(), "config", "alloy.alloy"),
		filepath.Join(p.LogsUIDir(), "config", "loki-config.yaml"),
		filepath.Join(p.LogsUIDir(), "config", "prometheus.yml"),
		filepath.Join(p.LogsUIDir(), "config", "tempo.yaml"),
		filepath.Join(p.LogsUIDir(), "config", "telemetry-smoke.sh"),
		filepath.Join(p.LogsUIDir(), "config", "dozzle", "users.yml"),
		filepath.Join(p.LogsUIDir(), "config", "grafana", "provisioning", "datasources", "loki.yaml"),
		filepath.Join(p.LogsUIDir(), "config", "grafana", "provisioning", "datasources", "prometheus.yaml"),
		filepath.Join(p.LogsUIDir(), "config", "grafana", "provisioning", "datasources", "tempo.yaml"),
		filepath.Join(p.LogsUIDir(), "config", "grafana", "provisioning", "dashboards", "json", "qabasone-logs.json"),
		filepath.Join(p.LogsUIDir(), "config", "grafana", "provisioning", "dashboards", "json", "qabas-infrastructure.json"),
		filepath.Join(p.LogsUIDir(), "config", "grafana", "provisioning", "dashboards", "json", "qabas-telemetry-health.json"),
	}
	for _, f := range want {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("missing materialized file %s: %v", f, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(p.LogsUIDir(), "compose.dozzle.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "amir20/dozzle:") {
		t.Fatal("dozzle compose missing pinned image")
	}
	if !strings.Contains(string(raw), "127.0.0.1") {
		t.Fatal("dozzle must bind localhost only")
	}
}

func TestGrafanaProvisioningDashboardsAreValidJSON(t *testing.T) {
	files, err := assets.ReadDir("config/grafana/provisioning/dashboards/json")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.IsDir() || filepath.Ext(file.Name()) != ".json" {
			continue
		}
		raw, err := assets.ReadFile("config/grafana/provisioning/dashboards/json/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		var dashboard map[string]any
		if err := json.Unmarshal(raw, &dashboard); err != nil {
			t.Errorf("%s: %v", file.Name(), err)
		}
	}
}

func TestObservabilityYAMLConfigsAreValid(t *testing.T) {
	files := []string{
		"config/loki-config.yaml",
		"config/prometheus.yml",
		"config/tempo.yaml",
		"config/grafana/provisioning/datasources/loki.yaml",
		"config/grafana/provisioning/datasources/prometheus.yaml",
		"config/grafana/provisioning/datasources/tempo.yaml",
		"config/grafana/provisioning/dashboards/dashboards.yaml",
	}
	for _, name := range files {
		t.Run(name, func(t *testing.T) {
			raw, err := assets.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			var config any
			if err := yaml.Unmarshal(raw, &config); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestComposeArgsSeparateProject(t *testing.T) {
	dir := t.TempDir()
	p := paths.Paths{StateDir: dir}
	if err := Materialize(p); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{Compose: compose.NewRuntime()}
	args := rt.composeArgs(p, false, "up", "-d")
	if got := args[0]; got != "compose" {
		t.Fatalf("args[0]=%q", got)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--project-name "+ProjectName) {
		t.Fatalf("missing project name in %s", joined)
	}
	if strings.Contains(joined, "--project-name qabasone ") {
		t.Fatalf("must not use product project name: %s", joined)
	}
	if !strings.Contains(joined, DozzleComposeFile(p)) {
		t.Fatalf("missing dozzle file in %s", joined)
	}
	if strings.Contains(joined, FullComposeFile(p)) {
		t.Fatalf("full compose should be absent without --full: %s", joined)
	}

	full := rt.composeArgs(p, true, "up", "-d")
	fullJoined := strings.Join(full, " ")
	if !strings.Contains(fullJoined, FullComposeFile(p)) {
		t.Fatalf("full compose missing: %s", fullJoined)
	}
}

func TestResolveURLs(t *testing.T) {
	t.Setenv(EnvLogsUIPort, "")
	t.Setenv(EnvGrafanaPort, "")
	u := ResolveURLs(Options{})
	if u.Dozzle != "http://127.0.0.1:9999" {
		t.Fatalf("dozzle url=%q", u.Dozzle)
	}
	if u.Grafana != "" {
		t.Fatalf("grafana should be empty without full: %q", u.Grafana)
	}
	u = ResolveURLs(Options{Full: true, Port: 8888})
	if u.Dozzle != "http://127.0.0.1:8888" {
		t.Fatalf("dozzle url=%q", u.Dozzle)
	}
	if u.Grafana != "http://127.0.0.1:3001" {
		t.Fatalf("grafana url=%q", u.Grafana)
	}
}

func TestRemoveLegacyDozzle(t *testing.T) {
	r, calls := fakeDocker(false, nil)
	r.removeLegacyDozzle()
	if len(*calls) != 1 {
		t.Fatalf("legacy cleanup calls = %d, want 1", len(*calls))
	}
	if got := strings.Join((*calls)[0], " "); got != "rm -f "+LegacyDozzleContainer {
		t.Fatalf("legacy cleanup args = %q", got)
	}
}

func TestComposePortConflictReturnsHint(t *testing.T) {
	dir := t.TempDir()
	p := paths.Paths{StateDir: dir}
	if err := Materialize(p); err != nil {
		t.Fatal(err)
	}
	rt := compose.NewRuntime()
	rt.LookPath = func(string) (string, error) { return "docker", nil }
	rt.Run = func(name string, args []string, env []string, stdout, stderr *bytes.Buffer) error {
		if stderr != nil {
			stderr.WriteString("Bind for 127.0.0.1:9999 failed: port is already allocated")
		}
		return errors.New("exit 1")
	}
	r := &Runtime{Compose: rt}
	var stderr bytes.Buffer
	err := r.runComposeOut(p, false, nil, []string{"up", "-d"}, nil, &stderr)
	if err == nil || !strings.Contains(exitcode.HintOf(err), "--port") {
		t.Fatalf("port conflict should include port hint: %v / %q", err, exitcode.HintOf(err))
	}
}

func TestParsePsJSONDetectsFull(t *testing.T) {
	raw := `{"Service":"dozzle","Name":"qabas1-dozzle","State":"running","Health":""}
{"Service":"prometheus","Name":"qabas1-prometheus","State":"running","Health":"healthy"}
{"Service":"tempo","Name":"qabas1-tempo","State":"running","Health":"healthy"}
`
	rows, full := parsePsJSON(raw)
	if !full {
		t.Fatal("expected full=true when loki present")
	}
	if len(rows) != 3 {
		t.Fatalf("rows=%d", len(rows))
	}
}

func TestParsePsJSONArray(t *testing.T) {
	raw := `[{"Service":"dozzle","Name":"qabas1-dozzle","State":"running","Health":""}]`
	rows, full := parsePsJSON(raw)
	if full {
		t.Fatal("expected full=false")
	}
	if len(rows) != 1 || rows[0].Service != "dozzle" {
		t.Fatalf("rows=%+v", rows)
	}
}

func TestLokiRetention(t *testing.T) {
	for in, want := range map[string]string{"": "7d", "14d": "14d", "72h": "72h", "4w": "4w", "0d": "7d", "forever": "7d"} {
		t.Setenv(EnvLogsRetention, in)
		if got := LokiRetention(); got != want {
			t.Errorf("LokiRetention(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMetricsAndTraceRetention(t *testing.T) {
	for in, want := range map[string]string{"": "15d", "30d": "30d", "1y": "1y", "0d": "15d", "forever": "15d"} {
		t.Setenv(EnvMetricsRetention, in)
		if got := PrometheusRetention(); got != want {
			t.Errorf("PrometheusRetention(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"": "168h", "336h": "336h", "30m": "30m", "7d": "168h", "0h": "168h"} {
		t.Setenv(EnvTracesRetention, in)
		if got := TempoRetention(); got != want {
			t.Errorf("TempoRetention(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAlloyRedactsBeforeLoki(t *testing.T) {
	raw, err := assets.ReadFile("config/alloy.alloy")
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if !strings.Contains(body, "forward_to = [loki.process.redact.receiver]") {
		t.Fatal("docker source must forward through the redact stage")
	}
	for _, route := range []string{
		"otelcol.receiver.otlp",
		"otelcol.exporter.loki",
		"otelcol.exporter.prometheus",
		"otelcol.exporter.otlp",
		"logs    = [otelcol.processor.transform.logs_sanitize.input]",
		`set(attributes["service.name"], resource.attributes["service.name"])`,
		`set(attributes["deployment.environment.name"], resource.attributes["deployment.environment.name"])`,
		`delete_key(attributes, "http.request.target")`,
		`send_batch_max_size = 1000`,
		`send_batch_max_size = 512`,
	} {
		if !strings.Contains(body, route) {
			t.Errorf("Alloy config missing OTLP route %q", route)
		}
		if strings.Contains(body, "resource_to_telemetry_conversion = true") {
			t.Fatal("OTLP resource attributes must not be copied wholesale into metric labels")
		}
		if strings.Contains(body, `error_mode = "ignore"`) {
			t.Fatal("sanitizer failures must not allow unredacted telemetry through")
		}
	}
	exprs := regexp.MustCompile("expression = `([^`]+)`").FindAllStringSubmatch(body, -1)
	if len(exprs) < 4 {
		t.Fatalf("expected redaction rules, got %d", len(exprs))
	}
	line := `login ok password=hunter22 url=postgres://u:pw1234@db/x Authorization: Bearer abcdefgh1234`
	for _, m := range exprs {
		re, err := regexp.Compile(m[1])
		if err != nil {
			t.Fatalf("rule %q is not RE2: %v", m[1], err)
		}
		line = re.ReplaceAllStringFunc(line, func(s string) string {
			sub := re.FindStringSubmatchIndex(s)
			return s[:sub[2]] + "***" + s[sub[3]:]
		})
	}
	for _, leak := range []string{"hunter22", "pw1234", "abcdefgh1234"} {
		if strings.Contains(line, leak) {
			t.Fatalf("leaked %q: %s", leak, line)
		}
	}
}

func TestVerifyUsesSyntheticProfileOnlyAfterHealthyFullStack(t *testing.T) {
	dir := t.TempDir()
	p := paths.Paths{StateDir: dir}
	if err := Materialize(p); err != nil {
		t.Fatal(err)
	}
	var smokeArgs []string
	rt := compose.NewRuntime()
	rt.LookPath = func(string) (string, error) { return "docker", nil }
	rt.Run = func(_ string, args []string, _ []string, stdout, _ *bytes.Buffer) error {
		if strings.Contains(strings.Join(args, " "), "ps --format json") {
			_, _ = stdout.WriteString(`{"Service":"alloy","State":"running","Health":"healthy"}
{"Service":"loki","State":"running","Health":"healthy"}
{"Service":"prometheus","State":"running","Health":"healthy"}
{"Service":"tempo","State":"running","Health":"healthy"}
{"Service":"grafana","State":"running","Health":"healthy"}
`)
			return nil
		}
		smokeArgs = append([]string(nil), args...)
		return nil
	}
	r := &Runtime{Compose: rt}
	if err := r.Verify(p); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(smokeArgs, " ")
	for _, part := range []string{"--profile smoke", "run --rm --no-deps telemetry-smoke"} {
		if !strings.Contains(joined, part) {
			t.Errorf("smoke command %q missing %q", joined, part)
		}
	}
}

func TestServiceHealthyRequiresReportedHealthyState(t *testing.T) {
	tests := []struct {
		name string
		row  ServiceRow
		want bool
	}{
		{name: "healthy", row: ServiceRow{Service: "tempo", State: "running", Health: "healthy"}, want: true},
		{name: "unhealthy", row: ServiceRow{Service: "tempo", State: "running", Health: "unhealthy"}},
		{name: "missing health check", row: ServiceRow{Service: "tempo", State: "running"}},
		{name: "stopped", row: ServiceRow{Service: "tempo", State: "exited", Health: "healthy"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := serviceHealthy([]ServiceRow{tt.row}, "tempo"); got != tt.want {
				t.Fatalf("serviceHealthy() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestLogsStackCapsOwnLogs(t *testing.T) {
	for _, f := range []string{"compose.dozzle.yaml", "compose.full.yaml"} {
		raw, _ := assets.ReadFile(f)
		if !strings.Contains(string(raw), `max-size: "20m"`) {
			t.Fatalf("%s: logs UI containers must rotate their own logs", f)
		}
	}
	raw, _ := assets.ReadFile("compose.full.yaml")
	if !strings.Contains(string(raw), "-config.expand-env=true") {
		t.Fatal("loki must expand QABAS_LOGS_RETENTION")
	}
}

func TestLogsStackIsolation(t *testing.T) {
	type svc struct {
		User        string         `yaml:"user"`
		CapDrop     []string       `yaml:"cap_drop"`
		ReadOnly    bool           `yaml:"read_only"`
		Volumes     []string       `yaml:"volumes"`
		Ports       []string       `yaml:"ports"`
		Environment map[string]any `yaml:"environment"`
	}
	services := map[string]svc{}
	for _, f := range []string{"compose.dozzle.yaml", "compose.full.yaml"} {
		raw, _ := assets.ReadFile(f)
		var doc struct {
			Services map[string]svc `yaml:"services"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for k, v := range doc.Services {
			services[k] = v
		}
	}
	for name, s := range services {
		for _, v := range s.Volumes {
			if strings.Contains(v, "docker.sock") && name != "socket-proxy" {
				t.Errorf("%s mounts the Docker socket; only socket-proxy may", name)
			}
		}
		for _, p := range s.Ports {
			if !strings.HasPrefix(p, "127.0.0.1:") {
				t.Errorf("%s publishes %q beyond localhost", name, p)
			}
		}
		if name == "socket-proxy" {
			if s.Environment["POST"] != 0 || s.Environment["EXEC"] != 0 {
				t.Errorf("socket-proxy must deny POST/EXEC: %v", s.Environment)
			}
			continue
		}
		if len(s.CapDrop) == 0 || s.CapDrop[0] != "ALL" || !s.ReadOnly {
			t.Errorf("%s must drop all capabilities and use a read-only rootfs", name)
		}
	}
}

func TestAlloyConstantsMatchCompose(t *testing.T) {
	raw, _ := assets.ReadFile("compose.full.yaml")
	var doc struct {
		Services map[string]struct {
			Image   string   `yaml:"image"`
			User    string   `yaml:"user"`
			Volumes []string `yaml:"volumes"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	a := doc.Services["alloy"]
	if a.Image != AlloyImage || a.User != AlloyUID {
		t.Fatalf("alloy service image=%q user=%q, constants image=%q uid=%q", a.Image, a.User, AlloyImage, AlloyUID)
	}
	want := strings.TrimPrefix(AlloyVolume, ProjectName+"_") + ":"
	found := false
	for _, v := range a.Volumes {
		found = found || strings.HasPrefix(v, want)
	}
	if !found {
		t.Fatalf("alloy volumes %v do not mount %s", a.Volumes, AlloyVolume)
	}
}

func TestFullComposeIncludesPrivateOTLPStorageAndSmokeProfile(t *testing.T) {
	raw, err := assets.ReadFile("compose.full.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Services map[string]struct {
			Ports    []string `yaml:"ports"`
			Networks []string `yaml:"networks"`
			Profiles []string `yaml:"profiles"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"prometheus", "tempo"} {
		if _, ok := doc.Services[name]; !ok {
			t.Fatalf("full compose missing %s", name)
		}
		if len(doc.Services[name].Ports) != 0 {
			t.Fatalf("%s publishes a host port: %v", name, doc.Services[name].Ports)
		}
	}
	alloy := doc.Services["alloy"]
	if len(alloy.Ports) != 0 {
		t.Fatalf("Alloy publishes a host port: %+v", alloy.Ports)
	}
	smoke := doc.Services["telemetry-smoke"]
	if !contains(smoke.Profiles, "smoke") || len(smoke.Ports) != 0 {
		t.Fatalf("synthetic verifier must be opt-in and private: %+v", smoke)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func fakeDocker(volumeExists bool, chownErr error) (*Runtime, *[][]string) {
	var calls [][]string
	rt := compose.NewRuntime()
	rt.LookPath = func(string) (string, error) { return "docker", nil }
	rt.Run = func(name string, args []string, env []string, stdout, stderr *bytes.Buffer) error {
		calls = append(calls, args)
		switch args[0] {
		case "volume":
			if !volumeExists {
				return errors.New("no such volume")
			}
		case "run":
			if chownErr != nil {
				stderr.WriteString("denied")
				return chownErr
			}
		}
		return nil
	}
	return &Runtime{Compose: rt}, &calls
}

func TestFixAlloyVolume(t *testing.T) {
	r, calls := fakeDocker(false, nil)
	if err := r.fixAlloyVolume(nil); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatalf("absent volume must not be touched: %v", *calls)
	}

	r, calls = fakeDocker(true, nil)
	if err := r.fixAlloyVolume(nil); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 {
		t.Fatalf("calls = %v", *calls)
	}
	got := strings.Join((*calls)[1], " ")
	for _, part := range []string{"--user 0:0", "--cap-drop ALL", "--cap-add CHOWN", "--network none", AlloyVolume + ":/d", "--entrypoint chown", AlloyImage + " -R " + AlloyUID + " /d"} {
		if !strings.Contains(got, part) {
			t.Errorf("chown args %q missing %q", got, part)
		}
	}

	r, _ = fakeDocker(true, errors.New("exit 1"))
	err := r.fixAlloyVolume(nil)
	if err == nil || !strings.Contains(err.Error(), "denied") || !strings.Contains(exitcode.HintOf(err), "chown") {
		t.Fatalf("failed repair must explain and hint the manual command: %v / %q", err, exitcode.HintOf(err))
	}
}

func TestStackEnvAllClearsFilter(t *testing.T) {
	t.Setenv(EnvDozzleFilter, "stale")
	env := stackEnv(Options{All: true, Port: 9999})
	found := false
	for _, e := range env {
		if strings.HasPrefix(e, EnvDozzleFilter+"=") {
			found = true
			if e != EnvDozzleFilter+"=" {
				t.Fatalf("expected empty filter, got %q", e)
			}
		}
	}
	if !found {
		t.Fatal("DOZZLE_FILTER not set")
	}
}
