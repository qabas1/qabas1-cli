package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/qabas1/qabas1-cli/internal/compose"
	"github.com/qabas1/qabas1-cli/internal/config"
)

var gatewaySwitch = switchGatewayBackend

const switchStrategyScopedRestart = "scoped-restart"

// blueGreenReady only accepts the CLI-managed gateway and an edge config that
// visibly sends the target host to it. Legacy direct-to-service edge routing
// uses scoped maintenance instead.
func blueGreenReady(e *env, cfg config.Config, service string) bool {
	if _, err := os.Stat(filepath.Join(e.Paths.ComposeDir(), "compose.gateway.yaml")); err != nil {
		return false
	}
	if _, err := installedGatewayContainerID(e); err != nil {
		return false
	}
	want, err := gatewayConfig(cfg.EffectiveDomains())
	if err != nil {
		return false
	}
	got, err := os.ReadFile(filepath.Join(gatewayDir(e), "nginx.conf"))
	if err != nil || string(got) != want {
		return false
	}
	host, err := serviceMaintenanceHost(cfg, service)
	if err != nil {
		return false
	}
	layout, err := resolveEdgeLayout()
	if err != nil {
		return false
	}
	files, err := maintenanceVerifyPaths(layout)
	if err != nil {
		return false
	}
	found := false
	for _, path := range files {
		body, err := os.ReadFile(path)
		if err == nil {
			for _, block := range edgeServerBlocks(string(body), host) {
				found = true
				if !strings.Contains(block, "proxy_pass http://gateway:8080") && !strings.Contains(block, "proxy_pass http://qabas1-gateway:8080") {
					return false
				}
			}
		}
	}
	return found
}

func gatewayCandidateRoute(e *env, service string) bool {
	body, err := os.ReadFile(filepath.Join(gatewayDir(e), "nginx.conf"))
	return err == nil && strings.Contains(string(body), "server qabas-"+service+"-candidate-")
}

func switchGatewayBackend(e *env, cfg config.Config, service, backend string) error {
	id, err := installedGatewayContainerID(e)
	if err != nil {
		return err
	}
	path := filepath.Join(gatewayDir(e), "nginx.conf")
	previous, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	next, err := gatewayConfigBackend(cfg.EffectiveDomains(), service, backend)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(next), 0o644); err != nil {
		return err
	}
	if err := testAndReloadGateway(id); err != nil {
		_ = os.WriteFile(path, previous, 0o644)
		_ = testAndReloadGateway(id)
		return err
	}
	return nil
}

func testAndReloadGateway(id string) error {
	if out, err := gatewayDockerExec(id, "-t"); err != nil {
		return fmt.Errorf("gateway config test: %w: %s", err, out)
	}
	if out, err := gatewayDockerExec(id, "-s", "reload"); err != nil {
		return fmt.Errorf("gateway reload: %w: %s", err, out)
	}
	return nil
}

func gatewayDockerExec(id string, args ...string) (string, error) {
	command := append([]string{"exec", id, "nginx", "-c", "/etc/qabas-gateway/nginx.conf"}, args...)
	out, err := exec.Command("docker", command...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func runBlueGreen(e *env, cfg config.Config, rt *compose.Runtime, service string, targetEnv []string, services []string) error {
	name := fmt.Sprintf("qabas-%s-candidate-%d", service, time.Now().UnixNano())
	if err := rt.StartCandidate(e.Paths, targetEnv, service, name); err != nil {
		return err
	}
	serving := false
	defer func() {
		if !serving {
			_ = rt.RemoveCandidate(name)
		}
	}()
	deadline := time.Now().Add(180 * time.Second)
	for time.Now().Before(deadline) {
		health, err := rt.CandidateHealth(name)
		if err != nil {
			return err
		}
		if health == "healthy" {
			break
		}
		if health == "unhealthy" || health == "missing" {
			return fmt.Errorf("candidate %s health is %s", name, health)
		}
		time.Sleep(2 * time.Second)
	}
	health, err := rt.CandidateHealth(name)
	if err != nil || health != "healthy" {
		return fmt.Errorf("candidate %s did not become healthy within 180s: %s: %v", name, health, err)
	}
	if err := gatewaySwitch(e, cfg, service, name); err != nil {
		return err
	}
	serving = true
	if err := rt.UpScopedServices(e.Paths, targetEnv, services); err != nil {
		return fmt.Errorf("canonical %s update failed; candidate %s remains serving: %w", service, name, err)
	}
	if err := gatewaySwitch(e, cfg, service, ""); err != nil {
		return fmt.Errorf("gateway restore failed; candidate %s remains serving: %w", name, err)
	}
	if err := rt.RemoveCandidate(name); err != nil {
		e.Out.Warnf("canonical %s is serving; remove candidate %s manually: %v\n", service, name, err)
	}
	serving = true
	return nil
}
