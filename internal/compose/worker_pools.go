package compose

import (
	"fmt"
	"regexp"
	"strconv"

	"gopkg.in/yaml.v3"
)

var (
	poolIDPattern     = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	workloadIDPattern = regexp.MustCompile(`^[a-z][a-z0-9]*([.-][a-z][a-z0-9]*)*$`)
	poolClassPattern  = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
)

type WorkerPoolsManifest struct {
	SchemaVersion int          `yaml:"schemaVersion" json:"schemaVersion"`
	Pools         []WorkerPool `yaml:"pools" json:"pools"`
}

type WorkerPool struct {
	PoolID                 string         `yaml:"poolId" json:"poolId"`
	Service                string         `yaml:"service" json:"service"`
	RuntimeContractVersion int            `yaml:"runtimeContractVersion" json:"runtimeContractVersion"`
	Entrypoint             string         `yaml:"entrypoint" json:"entrypoint"`
	PoolClass              *string        `yaml:"poolClass" json:"poolClass"`
	Workloads              []string       `yaml:"workloads" json:"workloads"`
	Replicas               int            `yaml:"replicas" json:"replicas"`
	Scheduling             Scheduling     `yaml:"scheduling" json:"scheduling"`
	Limits                 ResourceLimits `yaml:"limits" json:"limits"`
}

// Scheduling contains relative CPU priority. Shares never reserve CPU capacity.
type Scheduling struct {
	CPUShares int `yaml:"cpu_shares" json:"cpu_shares"`
}

// ResourceLimits contains hard limits only. An omitted CPU field is unlimited.
type ResourceLimits struct {
	Memory string `yaml:"memory" json:"memory"`
	CPU    string `yaml:"cpu" json:"cpu,omitempty"`
	PIDs   int    `yaml:"pids" json:"pids"`
}

func ParseWorkerPools(raw []byte) (WorkerPoolsManifest, error) {
	var manifest WorkerPoolsManifest
	if err := yaml.Unmarshal(raw, &manifest); err != nil {
		return WorkerPoolsManifest{}, fmt.Errorf("parse worker pool catalog: %w", err)
	}
	if manifest.SchemaVersion != 1 || len(manifest.Pools) == 0 {
		return WorkerPoolsManifest{}, fmt.Errorf("worker pool catalog needs schemaVersion 1 and at least one pool")
	}
	ids := make(map[string]bool, len(manifest.Pools))
	services := make(map[string]bool, len(manifest.Pools))
	for i := range manifest.Pools {
		pool := &manifest.Pools[i]
		if !poolIDPattern.MatchString(pool.PoolID) || pool.Service == "" || pool.Entrypoint == "" {
			return WorkerPoolsManifest{}, fmt.Errorf("worker pool %d has an invalid ID, service, or entrypoint", i)
		}
		if ids[pool.PoolID] || services[pool.Service] {
			return WorkerPoolsManifest{}, fmt.Errorf("worker pool IDs and services must be unique")
		}
		ids[pool.PoolID], services[pool.Service] = true, true
		if pool.RuntimeContractVersion < 0 || pool.RuntimeContractVersion > 1 {
			return WorkerPoolsManifest{}, fmt.Errorf("worker pool %s has unsupported runtime contract version", pool.PoolID)
		}
		if pool.PoolClass != nil && !poolClassPattern.MatchString(*pool.PoolClass) {
			return WorkerPoolsManifest{}, fmt.Errorf("worker pool %s has an invalid compatibility class", pool.PoolID)
		}
		if pool.Scheduling.CPUShares != 0 && (pool.Scheduling.CPUShares < 2 || pool.Scheduling.CPUShares > 262144) {
			return WorkerPoolsManifest{}, fmt.Errorf("worker pool %s has CPU shares outside Docker's supported range", pool.PoolID)
		}
		if pool.Scheduling.CPUShares == 0 && pool.Limits.CPU == "" {
			return WorkerPoolsManifest{}, fmt.Errorf("worker pool %s is missing CPU scheduling or legacy CPU limit", pool.PoolID)
		}
		if pool.Limits.CPU != "" {
			quota, err := strconv.ParseFloat(pool.Limits.CPU, 64)
			if err != nil || quota <= 0 {
				return WorkerPoolsManifest{}, fmt.Errorf("worker pool %s has an invalid CPU limit", pool.PoolID)
			}
		}
		seenWorkloads := map[string]bool{}
		for _, workload := range pool.Workloads {
			if !workloadIDPattern.MatchString(workload) || seenWorkloads[workload] {
				return WorkerPoolsManifest{}, fmt.Errorf("worker pool %s has an invalid or duplicate workload ID", pool.PoolID)
			}
			seenWorkloads[workload] = true
		}
	}
	return manifest, nil
}

func WorkerPoolByID(pools []WorkerPool, id string) (WorkerPool, bool) {
	for _, pool := range pools {
		if pool.PoolID == id {
			return pool, true
		}
	}
	return WorkerPool{}, false
}
