package compose

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/qabas1/qabas1-cli/internal/exitcode"
)

const (
	edgeNetwork      = "edge-network"
	TelemetryNetwork = "qabas1-telemetry-ingest"
)

var telemetryServices = map[string]bool{
	"api": true, "app": true, "dash": true, "siraj": true,
}

// EnsureTelemetryNetwork connects product services and Alloy through a private
// bridge. Telemetry connectivity is managed separately from product Compose.
func (r *Runtime) EnsureTelemetryNetwork(env []string) error {
	var stdout, stderr bytes.Buffer
	err := r.rawDocker(env, []string{"network", "inspect", "--format", "{{.Internal}}", TelemetryNetwork}, &stdout, &stderr)
	if err != nil {
		stderr.Reset()
		if err := r.rawDocker(env, []string{"network", "create", "--internal", "--label", "com.qabas1.managed-by=qabas1-cli", TelemetryNetwork}, &stdout, &stderr); err != nil {
			return exitcode.New(exitcode.Network, "create private telemetry network: %s", dockerError(err, &stderr))
		}
		stdout.Reset()
		stderr.Reset()
		if err := r.rawDocker(env, []string{"network", "inspect", "--format", "{{.Internal}}", TelemetryNetwork}, &stdout, &stderr); err != nil {
			return exitcode.New(exitcode.Network, "inspect private telemetry network: %s", dockerError(err, &stderr))
		}
	}
	if strings.TrimSpace(stdout.String()) != "true" {
		return exitcode.New(exitcode.Network, "%s exists but is not an internal Docker network; refusing telemetry attachment", TelemetryNetwork)
	}

	stdout.Reset()
	stderr.Reset()
	if err := r.rawDocker(env, []string{"ps", "--filter", "label=com.docker.compose.project=qabasone", "--format", `{{.Names}} {{.Label "com.docker.compose.service"}}`}, &stdout, &stderr); err != nil {
		return exitcode.New(exitcode.Network, "discover QabasOne telemetry services: %s", dockerError(err, &stderr))
	}
	type target struct {
		name  string
		alias string
	}
	targets := []target{{name: "qabas1-alloy", alias: "alloy"}}
	for _, line := range strings.Split(stdout.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !telemetryService(fields[1]) {
			continue
		}
		targets = append(targets, target{name: fields[0]})
	}

	for _, target := range targets {
		stdout.Reset()
		stderr.Reset()
		err := r.rawDocker(env, []string{"inspect", "--type", "container", "--format", "{{json .NetworkSettings.Networks}}", target.name}, &stdout, &stderr)
		if err != nil {
			msg := stderr.String()
			if strings.Contains(msg, "No such object") || strings.Contains(msg, "No such container") {
				continue
			}
			return exitcode.New(exitcode.Network, "inspect telemetry target %s: %s", target.name, dockerError(err, &stderr))
		}
		var networks map[string]json.RawMessage
		if err := json.Unmarshal(stdout.Bytes(), &networks); err != nil {
			return fmt.Errorf("decode %s networks: %w", target.name, err)
		}
		if _, attached := networks[TelemetryNetwork]; attached {
			continue
		}
		args := []string{"network", "connect"}
		if target.alias != "" {
			args = append(args, "--alias", target.alias)
		}
		args = append(args, TelemetryNetwork, target.name)
		stderr.Reset()
		if err := r.rawDocker(env, args, &bytes.Buffer{}, &stderr); err != nil {
			return exitcode.New(exitcode.Network, "connect %s to private telemetry network: %s", target.name, dockerError(err, &stderr))
		}
	}
	return nil
}

func telemetryService(service string) bool {
	return telemetryServices[service] || strings.Contains(strings.ToLower(service), "worker")
}

// EnsureEdgeNetwork restores the shared proxy network after Compose recreates
// containers. Docker's manual network connections are lost on recreation.
func (r *Runtime) EnsureEdgeNetwork(env []string) error {
	if err := r.rawDocker(env, []string{"network", "inspect", edgeNetwork}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		var stderr bytes.Buffer
		if createErr := r.rawDocker(env, []string{"network", "create", edgeNetwork}, &bytes.Buffer{}, &stderr); createErr != nil {
			return exitcode.New(exitcode.Network, "create %s: %s", edgeNetwork, dockerError(createErr, &stderr))
		}
	}
	for _, name := range []string{"qabas1-app", "qabas1-dash", "qabas1-api", "qabas1-minio", "qabas1-siraj", "edge-nginx"} {
		var stdout, stderr bytes.Buffer
		err := r.rawDocker(env, []string{"inspect", "--type", "container", "--format", "{{json .NetworkSettings.Networks}}", name}, &stdout, &stderr)
		if err != nil {
			// The external proxy and services omitted by older Compose bundles
			// need no connection on this host.
			if strings.Contains(stderr.String(), "No such object") || strings.Contains(stderr.String(), "No such container") {
				continue
			}
			return exitcode.New(exitcode.Network, "inspect %s networks: %s", name, dockerError(err, &stderr))
		}
		var networks map[string]json.RawMessage
		if err := json.Unmarshal(stdout.Bytes(), &networks); err != nil {
			return fmt.Errorf("decode %s networks: %w", name, err)
		}
		if _, attached := networks[edgeNetwork]; attached {
			continue
		}
		stderr.Reset()
		if err := r.rawDocker(env, []string{"network", "connect", edgeNetwork, name}, &bytes.Buffer{}, &stderr); err != nil {
			return exitcode.New(exitcode.Network, "connect %s to %s: %s", name, edgeNetwork, dockerError(err, &stderr))
		}
	}
	return nil
}

func dockerError(err error, stderr *bytes.Buffer) string {
	if msg := strings.TrimSpace(stderr.String()); msg != "" {
		return msg
	}
	return err.Error()
}
