package cli

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qabas1/qabas1-cli/internal/config"
)

// CI runs this against real NGINX and Docker DNS; ordinary unit tests stay offline.
func TestGatewaySameClientRESTAndPollingIntegration(t *testing.T) {
	if os.Getenv("QABAS_GATEWAY_INTEGRATION") != "1" {
		t.Skip("set QABAS_GATEWAY_INTEGRATION=1 with Docker available")
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v: %s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	network := fmt.Sprintf("qabas-gateway-test-%d", time.Now().UnixNano())
	docker("network", "create", network)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", network).Run() })
	image := "nginxinc/nginx-unprivileged:1.28-alpine"
	docker("pull", image)
	dir := t.TempDir()
	backend := filepath.Join(dir, "backend.conf")
	if err := os.WriteFile(backend, []byte("pid /tmp/nginx.pid; error_log /dev/stderr; events {} http { server { listen 3030; location / { return 200 '$hostname'; } } }"), 0o644); err != nil {
		t.Fatal(err)
	}
	start := func(name, path string, publish bool) string {
		t.Helper()
		args := []string{"run", "-d", "--network", network, "--hostname", name, "--entrypoint", "nginx", "-v", path + ":/etc/nginx/test.conf:ro"}
		if publish {
			args = append(args, "-p", "127.0.0.1::8080")
		} else {
			args = append(args, "--network-alias", "api")
		}
		args = append(args, image, "-c", "/etc/nginx/test.conf", "-g", "daemon off;")
		id := docker(args...)
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })
		return id
	}
	start("backend-a", backend, false)
	start("backend-b", backend, false)
	cfg := config.Default()
	cfg.Domain = "qabas.one"
	rendered, err := gatewayConfig(cfg.EffectiveDomains())
	if err != nil {
		t.Fatal(err)
	}
	gatewayPath := filepath.Join(dir, "gateway.conf")
	if err := os.WriteFile(gatewayPath, []byte(rendered), 0o644); err != nil {
		t.Fatal(err)
	}
	id := start("gateway", gatewayPath, true)
	docker("exec", id, "nginx", "-t", "-c", "/etc/nginx/test.conf")
	address := "http://" + docker("port", id, "8080/tcp")
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	request := func(path string) (string, error) {
		req, err := http.NewRequest(http.MethodGet, address+path, nil)
		if err != nil {
			return "", err
		}
		req.Host = "api.qabas.one"
		req.Header.Set("X-Forwarded-For", "198.51.100.10")
		res, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		body, err := io.ReadAll(io.LimitReader(res.Body, 1024))
		if err != nil || res.StatusCode != http.StatusOK {
			return "", fmt.Errorf("gateway returned status %d: %v", res.StatusCode, err)
		}
		return string(body), nil
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := request("/ready"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("test gateway did not become ready")
		}
		time.Sleep(200 * time.Millisecond)
	}
	seen := map[string]bool{}
	for i := 0; i < 20; i++ {
		body, err := request("/api/v1/test")
		if err != nil {
			t.Fatal(err)
		}
		seen[body] = true
	}
	if !seen["backend-a"] || !seen["backend-b"] || len(seen) != 2 {
		t.Fatalf("same-client REST requests did not reach both replicas: %v", seen)
	}
	var pinned string
	for i := 0; i < 12; i++ {
		if i == 6 {
			// Cross the resolver's 10-second refresh window with the peer set unchanged.
			time.Sleep(12 * time.Second)
		}
		path := "/socket.io/?EIO=4&transport=polling"
		if i%2 == 0 {
			path = "/socket.io?EIO=4&transport=polling"
		}
		body, err := request(path)
		if err != nil {
			t.Fatal(err)
		}
		if pinned != "" && body != pinned {
			t.Fatal("polling requests from the same client changed backend")
		}
		pinned = body
	}
}

func TestGatewayFrontendHandoffIntegration(t *testing.T) {
	if os.Getenv("QABAS_GATEWAY_INTEGRATION") != "1" {
		t.Skip("set QABAS_GATEWAY_INTEGRATION=1 with Docker available")
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	network := fmt.Sprintf("qabas-handoff-test-%d", time.Now().UnixNano())
	docker("network", "create", network)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", network).Run() })
	image := "nginxinc/nginx-unprivileged:1.28-alpine"
	dir := t.TempDir()
	backend := filepath.Join(dir, "backend.conf")
	if err := os.WriteFile(backend, []byte("pid /tmp/nginx.pid; error_log /dev/stderr; events {} http { server { listen 8080; location / { return 200 '$hostname'; } } }"), 0o644); err != nil {
		t.Fatal(err)
	}
	startBackend := func(hostname string, alias string) string {
		t.Helper()
		args := []string{"run", "-d", "--network", network, "--hostname", hostname, "--entrypoint", "nginx", "-v", backend + ":/etc/nginx/backend.conf:ro"}
		if alias != "" {
			args = append(args, "--network-alias", alias)
		}
		args = append(args, image, "-c", "/etc/nginx/backend.conf", "-g", "daemon off;")
		id := docker(args...)
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })
		return id
	}
	old := startBackend("old-app", "app")
	startBackend("candidate-app", "candidate-app")
	cfg := config.Default()
	cfg.Domain = "qabas.one"
	configPath := filepath.Join(dir, "nginx.conf")
	writeGateway := func(backend string) {
		t.Helper()
		rendered, err := gatewayConfigBackend(cfg.EffectiveDomains(), "app", backend)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(configPath, []byte(rendered), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeGateway("")
	id := docker("run", "-d", "--network", network, "--entrypoint", "nginx", "-v", dir+":/etc/qabas-gateway:ro", "-p", "127.0.0.1::8080", image, "-c", "/etc/qabas-gateway/nginx.conf", "-g", "daemon off;")
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })
	address := "http://" + docker("port", id, "8080/tcp")
	client := &http.Client{Timeout: 3 * time.Second}
	request := func(want string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			req, _ := http.NewRequest(http.MethodGet, address+"/", nil)
			req.Host = "app.qabas.one"
			res, err := client.Do(req)
			if err == nil {
				body, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
				_ = res.Body.Close()
				if res.StatusCode == http.StatusOK && string(body) == want {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("gateway never served %s: %v", want, err)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	request("old-app")
	writeGateway("candidate-app")
	docker("exec", id, "nginx", "-t", "-c", "/etc/qabas-gateway/nginx.conf")
	docker("exec", id, "nginx", "-c", "/etc/qabas-gateway/nginx.conf", "-s", "reload")
	request("candidate-app")
	docker("rm", "-f", old)
	startBackend("new-app", "app")
	request("candidate-app")
	writeGateway("")
	docker("exec", id, "nginx", "-t", "-c", "/etc/qabas-gateway/nginx.conf")
	docker("exec", id, "nginx", "-c", "/etc/qabas-gateway/nginx.conf", "-s", "reload")
	request("new-app")
}

func TestScopedMaintenanceNginxIntegration(t *testing.T) {
	if os.Getenv("QABAS_GATEWAY_INTEGRATION") != "1" {
		t.Skip("set QABAS_GATEWAY_INTEGRATION=1 with Docker available")
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	root := t.TempDir()
	layout := layoutFromRoot(root, "")
	if err := os.MkdirAll(layout.HTMLDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeMaintenanceInclude(layout, time.Now().Add(time.Hour), "<html>maintenance</html>"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(layout.HTMLDir, "qabas1-maintenance-app.qabas.one.enabled"), []byte("on"), 0o644); err != nil {
		t.Fatal(err)
	}
	conf := `pid /tmp/nginx.pid; error_log /dev/stderr; events {} http {
server { listen 8080; server_name app.qabas.one; include /etc/nginx/includes/qabas1-maintenance.conf; location / { return 200 'app'; } }
server { listen 8080; server_name dash.qabas.one; include /etc/nginx/includes/qabas1-maintenance.conf; location / { return 200 'dash'; } }
}`
	confPath := filepath.Join(root, "nginx.conf")
	if err := os.WriteFile(confPath, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	image := "nginxinc/nginx-unprivileged:1.28-alpine"
	id := docker("run", "-d", "--entrypoint", "nginx", "-v", root+":/etc/qabas-test:ro", "-v", layout.HTMLDir+":/usr/share/nginx/html:ro", "-v", layout.IncludesDir+":/etc/nginx/includes:ro", "-p", "127.0.0.1::8080", image, "-c", "/etc/qabas-test/nginx.conf", "-g", "daemon off;")
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })
	docker("exec", id, "nginx", "-t", "-c", "/etc/qabas-test/nginx.conf")
	address := "http://" + docker("port", id, "8080/tcp")
	client := &http.Client{Timeout: 3 * time.Second}
	check := func(host string, status int) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			req, _ := http.NewRequest(http.MethodGet, address+"/", nil)
			req.Host = host
			res, err := client.Do(req)
			if err == nil {
				_ = res.Body.Close()
				if res.StatusCode == status {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s never returned %d: %v", host, status, err)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	check("app.qabas.one", http.StatusServiceUnavailable)
	check("dash.qabas.one", http.StatusOK)
}

func TestComposeCandidateWithFixedContainerNameIntegration(t *testing.T) {
	if os.Getenv("QABAS_GATEWAY_INTEGRATION") != "1" {
		t.Skip("set QABAS_GATEWAY_INTEGRATION=1 with Docker available")
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	project := fmt.Sprintf("qabas-candidate-test-%d", time.Now().UnixNano())
	canonical := project + "-app"
	candidate := project + "-candidate"
	composePath := filepath.Join(t.TempDir(), "compose.yaml")
	composeBody := fmt.Sprintf(`services:
  app:
    image: nginxinc/nginx-unprivileged:1.28-alpine
    container_name: %s
    healthcheck:
      test: ["CMD", "wget", "-qO-", "http://127.0.0.1:8080/"]
      interval: 2s
      retries: 5
`, canonical)
	if err := os.WriteFile(composePath, []byte(composeBody), 0o644); err != nil {
		t.Fatal(err)
	}
	compose := func(args ...string) string {
		all := append([]string{"compose", "--project-name", project, "-f", composePath}, args...)
		return docker(all...)
	}
	t.Cleanup(func() {
		_ = exec.Command("docker", "compose", "--project-name", project, "-f", composePath, "down", "--remove-orphans").Run()
	})
	compose("up", "-d", "--wait", "app")
	compose("run", "-d", "--no-deps", "--name", candidate, "app")
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", candidate).Run() })
	if got := docker("inspect", "--format", "{{.State.Health.Status}}", candidate); got != "healthy" {
		deadline := time.Now().Add(20 * time.Second)
		for got != "healthy" && time.Now().Before(deadline) {
			time.Sleep(200 * time.Millisecond)
			got = docker("inspect", "--format", "{{.State.Health.Status}}", candidate)
		}
		if got != "healthy" {
			t.Fatalf("candidate health=%s", got)
		}
	}
	if body := docker("exec", canonical, "wget", "-qO-", "http://"+candidate+":8080/"); !strings.Contains(body, "Welcome to nginx") {
		t.Fatalf("candidate not reachable by container name: %s", body)
	}
}
