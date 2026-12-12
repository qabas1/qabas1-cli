package cli

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/qabas1/qabas1-cli/internal/compose"
	"github.com/qabas1/qabas1-cli/internal/config"
	"github.com/qabas1/qabas1-cli/internal/paths"
)

func TestBlueGreenHandoffKeepsCandidateDuringCanonicalUpdate(t *testing.T) {
	var steps []string
	rt := &compose.Runtime{
		LookPath: func(string) (string, error) { return "docker", nil },
		Run: func(_ string, args []string, _ []string, stdout, _ *bytes.Buffer) error {
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, " run -d --no-deps --name "):
				steps = append(steps, "start")
			case strings.HasPrefix(joined, "inspect "):
				steps = append(steps, "health")
				_, _ = stdout.WriteString("healthy\n")
			case strings.Contains(joined, " up -d --no-deps "):
				steps = append(steps, "canonical")
			case strings.HasPrefix(joined, "rm -f "):
				steps = append(steps, "remove")
			default:
				return fmt.Errorf("unexpected docker invocation: %s", joined)
			}
			return nil
		},
	}
	oldSwitch := gatewaySwitch
	gatewaySwitch = func(_ *env, _ config.Config, _ string, backend string) error {
		if backend == "" {
			steps = append(steps, "restore")
		} else {
			steps = append(steps, "candidate-route")
		}
		return nil
	}
	t.Cleanup(func() { gatewaySwitch = oldSwitch })
	e := &env{Paths: paths.Paths{ConfigDir: t.TempDir(), StateDir: t.TempDir()}}
	if err := runBlueGreen(e, config.Config{}, rt, "app", nil, []string{"app"}); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(steps, ",")
	want := "start,health,health,candidate-route,canonical,restore,remove"
	if got != want {
		t.Fatalf("steps=%s; want %s", got, want)
	}
}

func TestBlueGreenUnhealthyCandidateLeavesCanonicalUntouched(t *testing.T) {
	var steps []string
	rt := &compose.Runtime{
		LookPath: func(string) (string, error) { return "docker", nil },
		Run: func(_ string, args []string, _ []string, stdout, _ *bytes.Buffer) error {
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, " run -d --no-deps --name "):
				steps = append(steps, "start")
			case strings.HasPrefix(joined, "inspect "):
				steps = append(steps, "health")
				_, _ = stdout.WriteString("unhealthy\n")
			case strings.HasPrefix(joined, "rm -f "):
				steps = append(steps, "remove")
			default:
				return fmt.Errorf("unexpected docker invocation: %s", joined)
			}
			return nil
		},
	}
	e := &env{Paths: paths.Paths{ConfigDir: t.TempDir(), StateDir: t.TempDir()}}
	if err := runBlueGreen(e, config.Config{}, rt, "app", nil, []string{"app"}); err == nil {
		t.Fatal("expected unhealthy candidate error")
	}
	if got := strings.Join(steps, ","); got != "start,health,remove" {
		t.Fatalf("unexpected steps: %s", got)
	}
}
