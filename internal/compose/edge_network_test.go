package compose

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestEnsureEdgeNetworkRepairsOnlyMissingConnections(t *testing.T) {
	var connected []string
	r := &Runtime{
		LookPath: func(string) (string, error) { return "docker", nil },
		Run: func(_ string, args []string, _ []string, stdout, stderr *bytes.Buffer) error {
			switch {
			case reflect.DeepEqual(args, []string{"network", "inspect", edgeNetwork}):
				return nil
			case len(args) == 6 && args[0] == "inspect":
				if args[5] == "edge-nginx" {
					_, _ = stdout.WriteString(`{"edge-network":{}}`)
				} else {
					_, _ = stdout.WriteString(`{"qabasone_default":{}}`)
				}
				return nil
			case len(args) == 4 && args[0] == "network" && args[1] == "connect":
				connected = append(connected, args[3])
				return nil
			}
			t.Fatalf("unexpected docker args: %v", args)
			return nil
		},
	}
	if err := r.EnsureEdgeNetwork(nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"qabas1-app", "qabas1-dash", "qabas1-api", "qabas1-minio", "qabas1-siraj"}
	if !reflect.DeepEqual(connected, want) {
		t.Fatalf("connected %v, want %v", connected, want)
	}
}

func TestEnsureEdgeNetworkReportsConnectFailure(t *testing.T) {
	r := &Runtime{
		LookPath: func(string) (string, error) { return "docker", nil },
		Run: func(_ string, args []string, _ []string, stdout, stderr *bytes.Buffer) error {
			if len(args) > 1 && args[1] == "inspect" && args[0] == "network" {
				return nil
			}
			if args[0] == "inspect" {
				_, _ = stdout.WriteString(`{}`)
				return nil
			}
			_, _ = stderr.WriteString("network connect failed")
			return errors.New("exit status 1")
		},
	}
	if err := r.EnsureEdgeNetwork(nil); err == nil || !strings.Contains(err.Error(), "network connect failed") {
		t.Fatalf("expected connection error, got %v", err)
	}
}

func TestEnsureTelemetryNetworkCreatesInternalNetworkAndRepairsConnections(t *testing.T) {
	var calls [][]string
	var connected [][]string
	r := &Runtime{
		LookPath: func(string) (string, error) { return "docker", nil },
		Run: func(_ string, args []string, _ []string, stdout, stderr *bytes.Buffer) error {
			calls = append(calls, append([]string(nil), args...))
			switch {
			case reflect.DeepEqual(args, []string{"network", "inspect", "--format", "{{.Internal}}", TelemetryNetwork}):
				if len(calls) == 1 {
					_, _ = stderr.WriteString("No such network")
					return errors.New("exit status 1")
				}
				_, _ = stdout.WriteString("true\n")
				return nil
			case len(args) == 6 && args[0] == "network" && args[1] == "create":
				if !reflect.DeepEqual(args[2:], []string{"--internal", "--label", "com.qabas1.managed-by=qabas1-cli", TelemetryNetwork}) {
					t.Fatalf("network create args = %v", args)
				}
				return nil
			case reflect.DeepEqual(args, []string{"ps", "--filter", "label=com.docker.compose.project=qabasone", "--format", `{{.Names}} {{.Label "com.docker.compose.service"}}`}):
				_, _ = stdout.WriteString("qabas1-api api\nqabas1-app app\nqabas1-api-worker-1 api-worker\nqabas1-postgres postgres\n")
				return nil
			case len(args) == 6 && args[0] == "inspect" && args[1] == "--type":
				switch args[5] {
				case "qabas1-api":
					_, _ = stdout.WriteString(`{"qabasone_default":{}}`)
				case "qabas1-app":
					_, _ = stdout.WriteString(`{"qabas1-telemetry-ingest":{}}`)
				case "qabas1-api-worker-1":
					_, _ = stdout.WriteString(`{"qabasone_default":{}}`)
				case "qabas1-alloy":
					_, _ = stdout.WriteString(`{"qabas1-logs-backend":{}}`)
				default:
					t.Fatalf("unexpected container inspect: %v", args)
				}
				return nil
			case args[0] == "network" && args[1] == "connect":
				connected = append(connected, append([]string(nil), args...))
				return nil
			default:
				t.Fatalf("unexpected docker args: %v", args)
				return nil
			}
		},
	}
	if err := r.EnsureTelemetryNetwork(nil); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"network", "connect", "--alias", "alloy", TelemetryNetwork, "qabas1-alloy"},
		{"network", "connect", TelemetryNetwork, "qabas1-api"},
		{"network", "connect", TelemetryNetwork, "qabas1-api-worker-1"},
	}
	if !reflect.DeepEqual(connected, want) {
		t.Fatalf("connections = %v, want %v", connected, want)
	}
}

func TestEnsureTelemetryNetworkRefusesNonInternalNetwork(t *testing.T) {
	r := &Runtime{
		LookPath: func(string) (string, error) { return "docker", nil },
		Run: func(_ string, args []string, _ []string, stdout, _ *bytes.Buffer) error {
			if !reflect.DeepEqual(args, []string{"network", "inspect", "--format", "{{.Internal}}", TelemetryNetwork}) {
				t.Fatalf("unexpected docker args: %v", args)
			}
			_, _ = stdout.WriteString("false\n")
			return nil
		},
	}
	if err := r.EnsureTelemetryNetwork(nil); err == nil || !strings.Contains(err.Error(), "not an internal Docker network") {
		t.Fatalf("expected unsafe network rejection, got %v", err)
	}
}
