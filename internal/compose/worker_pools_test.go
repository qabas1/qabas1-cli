package compose

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const workerBase = `schemaVersion: 1
pools:
  - poolId: operations
    service: operations-worker
    runtimeContractVersion: 1
    entrypoint: dist/workers/runtime/worker-pool.cli.js
    poolClass: business
    workloads: [operations.peer-transfer-expiry]
    replicas: 1
`

func TestParseWorkerPoolsNewResourceContract(t *testing.T) {
	raw := []byte(workerBase + `    scheduling: {cpu_shares: 1024}
    limits: {memory: 512m, pids: 256}
`)
	manifest, err := ParseWorkerPools(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := manifest.Pools[0].Scheduling.CPUShares; got != 1024 {
		t.Fatalf("cpu shares = %d", got)
	}
	if got := manifest.Pools[0].Limits; got.Memory != "512m" || got.PIDs != 256 || got.CPU != "" {
		t.Fatalf("limits = %+v", got)
	}
}

func TestSiblingDeployWorkerPoolCatalogWhenAvailable(t *testing.T) {
	path := filepath.Join("..", "..", "..", "qabas1-deploy", "compose", "worker-pools.yaml")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		t.Skip("deploy repository is not checked out beside CLI")
	}
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := ParseWorkerPools(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Pools) == 0 {
		t.Fatal("deploy worker pool catalog is empty")
	}
}

func TestParseWorkerPoolsLegacyCPUQuotaContract(t *testing.T) {
	raw := []byte(workerBase + `    limits: {memory: 512m, cpu: "0.50", pids: 256}
`)
	manifest, err := ParseWorkerPools(raw)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Pools[0].Limits.CPU != "0.50" {
		t.Fatalf("legacy CPU limit = %q", manifest.Pools[0].Limits.CPU)
	}
}

func TestParseWorkerPoolsRejectsInvalidSchedulingWeight(t *testing.T) {
	raw := []byte(strings.Replace(workerBase+`    scheduling: {cpu_shares: 1024}
`, "cpu_shares: 1024", "cpu_shares: 1", 1))
	if _, err := ParseWorkerPools(raw); err == nil || !strings.Contains(err.Error(), "CPU shares") {
		t.Fatalf("expected invalid shares error, got %v", err)
	}
}

func TestParseWorkerPoolsRejectsMissingScheduling(t *testing.T) {
	if _, err := ParseWorkerPools([]byte(workerBase + "    limits: {memory: 512m, pids: 256}\n")); err == nil {
		t.Fatal("expected missing CPU scheduling error")
	}
}
