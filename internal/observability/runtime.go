package observability

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/qabas1/qabas1-cli/internal/compose"
	"github.com/qabas1/qabas1-cli/internal/exitcode"
	"github.com/qabas1/qabas1-cli/internal/paths"
)

// Options control how the logs UI stack is started.
type Options struct {
	Full bool // include the complete logs, metrics, and tracing stack
	All  bool // show all Docker containers in Dozzle (no project filter)
	Port int  // Dozzle host port (0 = default / env)
	Wipe bool // on Down, also remove volumes
}

// URLs are the localhost endpoints for the running stack.
type URLs struct {
	Dozzle  string `json:"dozzle"`
	Grafana string `json:"grafana,omitempty"`
	Loki    string `json:"loki,omitempty"`
}

// Status describes the qabas1-logs Compose project.
type Status struct {
	Running  bool         `json:"running"`
	Full     bool         `json:"full"`
	Services []ServiceRow `json:"services,omitempty"`
	URLs     URLs         `json:"urls"`
}

// ServiceRow is one container from docker compose ps.
type ServiceRow struct {
	Service string `json:"service"`
	Name    string `json:"name"`
	State   string `json:"state"`
	Health  string `json:"health,omitempty"`
}

// Runtime drives the separate qabas1-logs Compose project.
type Runtime struct {
	Compose *compose.Runtime
}

func NewRuntime() *Runtime {
	return &Runtime{Compose: compose.NewRuntime()}
}

func (r *Runtime) docker() *compose.Runtime {
	if r == nil || r.Compose == nil {
		return compose.NewRuntime()
	}
	return r.Compose
}

// Up materializes assets and starts Dozzle (and optionally the full stack).
func (r *Runtime) Up(p paths.Paths, opt Options) (URLs, Credentials, error) {
	rt := r.docker()
	if !rt.Available() {
		return URLs{}, Credentials{}, exitcode.New(exitcode.InvalidInput, "docker is not installed")
	}
	r.removeLegacyDozzle()
	if err := Materialize(p); err != nil {
		return URLs{}, Credentials{}, err
	}
	cred, err := EnsureCredentials(p)
	if err != nil {
		return URLs{}, Credentials{}, err
	}
	env := append(stackEnv(opt), credentialsEnv(cred)...)
	args := []string{"up", "-d", "--remove-orphans"}
	if opt.Full {
		if err := rt.EnsureTelemetryNetwork(env); err != nil {
			return URLs{}, cred, err
		}
		if err := r.fixAlloyVolume(env); err != nil {
			return URLs{}, cred, err
		}
		// Wait for the collector, storage backends, and Grafana healthchecks.
		args = append(args, "--wait", "--wait-timeout", "120")
	}
	if err := r.runCompose(p, opt.Full, env, args...); err != nil {
		return URLs{}, cred, err
	}
	if opt.Full {
		if err := rt.EnsureTelemetryNetwork(env); err != nil {
			return URLs{}, cred, err
		}
	}
	return ResolveURLs(opt), cred, nil
}

// Down stops the qabas1-logs project.
func (r *Runtime) Down(p paths.Paths, wipe bool) error {
	rt := r.docker()
	if !rt.Available() {
		return exitcode.New(exitcode.InvalidInput, "docker is not installed")
	}
	r.removeLegacyDozzle()
	// Materialize so -f paths exist even if never started on this host.
	if err := Materialize(p); err != nil {
		return err
	}
	args := []string{"down", "--remove-orphans"}
	if wipe {
		args = append(args, "-v")
	}
	// Always pass both files so a prior --full stack is fully torn down.
	if err := r.runCompose(p, true, composeReadEnv(p), args...); err != nil {
		return err
	}
	if wipe {
		_ = os.Remove(p.LogsUICredentialsFile())
	}
	return nil
}

// Status reports whether the logs UI project is running.
func (r *Runtime) Status(p paths.Paths) (Status, error) {
	rt := r.docker()
	urls := ResolveURLs(Options{})
	st := Status{URLs: urls}
	if !rt.Available() {
		return st, nil
	}
	if _, err := os.Stat(DozzleComposeFile(p)); err != nil {
		// Not materialized yet — treat as stopped.
		return st, nil
	}
	var stdout, stderr bytes.Buffer
	env := composeReadEnv(p)
	if err := r.runComposeOut(p, true, env, []string{"ps", "--format", "json"}, &stdout, &stderr); err != nil {
		// Project may not exist yet.
		return st, nil
	}
	rows, full := parsePsJSON(stdout.String())
	st.Services = rows
	st.Full = full
	for _, row := range rows {
		if strings.EqualFold(row.State, "running") {
			st.Running = true
			break
		}
	}
	st.URLs = ResolveURLs(Options{Full: full})
	if !full {
		st.URLs.Grafana = ""
		st.URLs.Loki = ""
	}
	return st, nil
}

// Verify sends synthetic OTLP metrics and traces through the live stack and
// checks that both backends and their Grafana data sources can query them.
func (r *Runtime) Verify(p paths.Paths) error {
	rt := r.docker()
	if !rt.Available() {
		return exitcode.New(exitcode.InvalidInput, "docker is not installed")
	}
	st, err := r.Status(p)
	if err != nil {
		return err
	}
	if !st.Full || !st.Running {
		return exitcode.NewHint(exitcode.InvalidInput,
			"run `qabas logs ui up --full` first",
			"synthetic telemetry verification requires the full observability stack")
	}
	for _, name := range []string{"alloy", "loki", "prometheus", "tempo", "grafana"} {
		if !serviceHealthy(st.Services, name) {
			return exitcode.NewHint(exitcode.Health,
				"run `qabas logs ui status` and inspect the unhealthy service",
				"synthetic telemetry verification requires healthy %s", name)
		}
	}
	if err := Materialize(p); err != nil {
		return err
	}
	args := r.composeArgs(p, true, "--profile", "smoke", "run", "--rm", "--no-deps", "telemetry-smoke")
	var stderr bytes.Buffer
	if err := rt.Run("docker", args, composeReadEnv(p), nil, &stderr); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return exitcode.New(exitcode.Health, "synthetic telemetry verification failed: %s", msg)
	}
	return nil
}

func serviceHealthy(rows []ServiceRow, name string) bool {
	for _, row := range rows {
		if row.Service != name || !strings.EqualFold(row.State, "running") {
			continue
		}
		return strings.EqualFold(row.Health, "healthy")
	}
	return false
}

// Compose interpolates required Grafana variables even for down and ps.
// Supply the saved credentials without creating or rotating them during reads.
func composeReadEnv(p paths.Paths) []string {
	env := os.Environ()
	cred := parseCredentialsEnv(readFileString(p.LogsUICredentialsFile()))
	user := firstNonEmpty(os.Getenv(EnvGrafanaUser), cred.User, DefaultLogsUIUser)
	password := firstNonEmpty(os.Getenv(EnvGrafanaPassword), cred.GrafanaPassword)
	if password == "" {
		// The value is only used to satisfy interpolation when no credentials
		// file exists; down and ps never start Grafana.
		password = "unused"
	}
	env = withoutEnvKeys(env, EnvGrafanaUser, EnvGrafanaPassword)
	return append(env, EnvGrafanaUser+"="+user, EnvGrafanaPassword+"="+password)
}

// OpenBrowser opens the Dozzle URL (best-effort).
func OpenBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

func ResolveURLs(opt Options) URLs {
	dozzlePort := portOrDefault(opt.Port, EnvLogsUIPort, DefaultLogsUIPort)
	u := URLs{
		Dozzle: fmt.Sprintf("http://127.0.0.1:%s", dozzlePort),
	}
	if opt.Full {
		u.Grafana = fmt.Sprintf("http://127.0.0.1:%s", envOr(EnvGrafanaPort, DefaultGrafanaPort))
		// Loki stays on the internal compose network (no host publish).
	}
	return u
}

func stackEnv(opt Options) []string {
	port := portOrDefault(opt.Port, EnvLogsUIPort, DefaultLogsUIPort)
	filter := DefaultDozzleFilter
	if opt.All {
		filter = ""
	} else if v := os.Getenv(EnvDozzleFilter); v != "" {
		filter = v
	}
	grafana := envOr(EnvGrafanaPort, DefaultGrafanaPort)

	env := withoutEnvKeys(os.Environ(),
		EnvLogsUIPort, EnvDozzleFilter, EnvGrafanaPort, EnvLokiPort,
		EnvLogsRetention, EnvMetricsRetention, EnvTracesRetention,
		EnvGrafanaUser, EnvGrafanaPassword, EnvDozzleUser, EnvDozzlePassword, EnvLogsUIUser,
	)
	env = append(env,
		EnvLogsUIPort+"="+port,
		EnvDozzleFilter+"="+filter,
		EnvGrafanaPort+"="+grafana,
		EnvLogsRetention+"="+LokiRetention(),
		EnvMetricsRetention+"="+PrometheusRetention(),
		EnvTracesRetention+"="+TempoRetention(),
	)
	return env
}

var retentionPattern = regexp.MustCompile(`^[1-9][0-9]*[hdw]$`)

// LokiRetention is QABAS_LOGS_RETENTION (e.g. 72h, 14d, 4w) or the 7d default.
// Invalid values fall back to the default so Loki always starts.
func LokiRetention() string {
	v := strings.TrimSpace(os.Getenv(EnvLogsRetention))
	if !retentionPattern.MatchString(v) {
		return DefaultLogsRetention
	}
	return v
}

var prometheusRetentionPattern = regexp.MustCompile(`^[1-9][0-9]*(y|w|d|h|m|s)$`)
var tempoRetentionPattern = regexp.MustCompile(`^[1-9][0-9]*(h|m|s)$`)

// PrometheusRetention is QABAS_METRICS_RETENTION or the 15d default.
func PrometheusRetention() string {
	v := strings.TrimSpace(os.Getenv(EnvMetricsRetention))
	if !prometheusRetentionPattern.MatchString(v) {
		return DefaultMetricsRetention
	}
	return v
}

// TempoRetention is QABAS_TRACES_RETENTION or the 168h default.
func TempoRetention() string {
	v := strings.TrimSpace(os.Getenv(EnvTracesRetention))
	if !tempoRetentionPattern.MatchString(v) {
		return DefaultTracesRetention
	}
	return v
}

func withoutEnvKeys(env []string, keys ...string) []string {
	drop := map[string]struct{}{}
	for _, k := range keys {
		drop[k] = struct{}{}
	}
	out := make([]string, 0, len(env))
	for _, e := range env {
		key, _, _ := strings.Cut(e, "=")
		if _, ok := drop[key]; ok {
			continue
		}
		out = append(out, e)
	}
	return out
}

func portOrDefault(flagPort int, envKey, fallback string) string {
	if flagPort > 0 {
		return strconv.Itoa(flagPort)
	}
	return envOr(envKey, fallback)
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// AlloyChownArgs re-owns the Alloy volume with only the capabilities chown needs.
func AlloyChownArgs() []string {
	return []string{
		"run", "--rm", "--user", "0:0",
		"--cap-drop", "ALL", "--cap-add", "CHOWN", "--cap-add", "DAC_OVERRIDE",
		"--network", "none",
		"-v", AlloyVolume + ":/d",
		"--entrypoint", "chown",
		AlloyImage, "-R", AlloyUID, "/d",
	}
}

// fixAlloyVolume repairs an Alloy volume left root-owned by older stacks. A missing
// volume is left for compose to create, so it keeps its project labels.
func (r *Runtime) fixAlloyVolume(env []string) error {
	rt := r.docker()
	var out, errb bytes.Buffer
	if err := rt.Run("docker", []string{"volume", "inspect", AlloyVolume}, env, &out, &errb); err != nil {
		return nil
	}
	errb.Reset()
	if err := rt.Run("docker", AlloyChownArgs(), env, &out, &errb); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return exitcode.NewHint(exitcode.Generic,
			"run manually: docker "+strings.Join(AlloyChownArgs(), " "),
			"repair ownership of %s for Alloy (uid %s): %s", AlloyVolume, AlloyUID, msg)
	}
	return nil
}

// removeLegacyDozzle removes the pre-rename logs UI container that owned port
// 9999 before logs UI moved to its separate qabas1-logs Compose project.
// Missing and already-removed containers are intentionally ignored.
func (r *Runtime) removeLegacyDozzle() {
	rt := r.docker()
	_ = rt.Run("docker", []string{"rm", "-f", LegacyDozzleContainer}, nil, nil, nil)
}

func (r *Runtime) composeArgs(p paths.Paths, full bool, extra ...string) []string {
	args := []string{
		"compose",
		"--project-name", ProjectName,
		"-f", DozzleComposeFile(p),
	}
	if full {
		args = append(args, "-f", FullComposeFile(p))
	}
	return append(args, extra...)
}

func (r *Runtime) runCompose(p paths.Paths, full bool, env []string, extra ...string) error {
	return r.runComposeOut(p, full, env, extra, nil, nil)
}

func (r *Runtime) runComposeOut(p paths.Paths, full bool, env []string, extra []string, stdout, stderr *bytes.Buffer) error {
	rt := r.docker()
	if _, err := rt.LookPath("docker"); err != nil {
		return exitcode.New(exitcode.InvalidInput, "docker is not installed")
	}
	args := r.composeArgs(p, full, extra...)
	err := rt.Run("docker", args, env, stdout, stderr)
	if err != nil {
		msg := err.Error()
		if stderr != nil && stderr.Len() > 0 {
			msg = strings.TrimSpace(stderr.String())
		}
		lower := strings.ToLower(msg)
		if strings.Contains(lower, "port is already allocated") || strings.Contains(lower, "address already in use") {
			return exitcode.NewHint(exitcode.Network,
				"qabas logs ui up --port <available-port>",
				"docker compose %s: %s", strings.Join(extra, " "), msg)
		}
		return exitcode.New(exitcode.Network, "docker compose %s: %s", strings.Join(extra, " "), msg)
	}
	return nil
}

func parsePsJSON(raw string) ([]ServiceRow, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	var rows []ServiceRow
	full := false
	dec := json.NewDecoder(strings.NewReader(raw))
	for dec.More() {
		var row struct {
			Service string `json:"Service"`
			Name    string `json:"Name"`
			State   string `json:"State"`
			Health  string `json:"Health"`
		}
		if err := dec.Decode(&row); err != nil {
			// Compose sometimes emits a JSON array instead of NDJSON.
			var arr []struct {
				Service string `json:"Service"`
				Name    string `json:"Name"`
				State   string `json:"State"`
				Health  string `json:"Health"`
			}
			if err2 := json.Unmarshal([]byte(raw), &arr); err2 != nil {
				return rows, full
			}
			for _, a := range arr {
				rows = append(rows, ServiceRow{Service: a.Service, Name: a.Name, State: a.State, Health: a.Health})
				if isFullService(a.Service) {
					full = true
				}
			}
			return rows, full
		}
		rows = append(rows, ServiceRow{Service: row.Service, Name: row.Name, State: row.State, Health: row.Health})
		if isFullService(row.Service) {
			full = true
		}
	}
	return rows, full
}

func isFullService(service string) bool {
	switch service {
	case "loki", "grafana", "alloy", "prometheus", "tempo":
		return true
	default:
		return false
	}
}
