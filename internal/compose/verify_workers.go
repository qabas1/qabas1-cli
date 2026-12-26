package compose

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/qabas1/qabas1-cli/internal/exitcode"
	"github.com/qabas1/qabas1-cli/internal/manifest"
)

// VerifyAPIWorkerEntrypoints checks that the pulled API image contains the worker
// CLI files referenced by qabas1-deploy compose services.
func (r *Runtime) VerifyAPIWorkerEntrypoints(rel *manifest.Release, composeYAML []byte, env []string) error {
	if rel == nil {
		return exitcode.New(exitcode.InvalidInput, "release is required to verify API worker entrypoints")
	}
	image := strings.TrimSpace(rel.Components.API.DigestRef())
	if image == "" || !strings.Contains(image, "@") {
		return exitcode.New(exitcode.InvalidInput, "API image digest is required to verify worker entrypoints")
	}
	paths, err := WorkerEntrypointsForImage(composeYAML, "QABASONE_API_IMAGE")
	if err != nil {
		return exitcode.Wrap(exitcode.Compatibility, err)
	}
	for _, path := range paths {
		if err := r.verifyImageHasFile(image, path, env); err != nil {
			return err
		}
	}
	return nil
}

// VerifyAPIWorkerPools ensures the release image's handler-free manifest
// contains every workload assigned by the deployment-side catalog.
func (r *Runtime) VerifyAPIWorkerPools(rel *manifest.Release, raw []byte) error {
	if len(raw) == 0 {
		return nil
	}
	if rel == nil {
		return exitcode.New(exitcode.InvalidInput, "release is required to verify API worker pools")
	}
	pools, err := ParseWorkerPools(raw)
	if err != nil {
		return err
	}
	needsManifest := false
	for _, pool := range pools.Pools {
		if pool.RuntimeContractVersion == 1 && len(pool.Workloads) > 0 {
			needsManifest = true
		}
	}
	if !needsManifest {
		return nil
	}
	image := strings.TrimSpace(rel.Components.API.DigestRef())
	if image == "" || !strings.Contains(image, "@") {
		return exitcode.New(exitcode.InvalidInput, "API image digest is required to verify worker pools")
	}
	if _, err := r.LookPath("docker"); err != nil {
		return exitcode.New(exitcode.InvalidInput, "docker is not installed")
	}
	var stdout, stderr bytes.Buffer
	args := []string{"run", "--rm", "--entrypoint", "node", image, "dist/workers/runtime/manifest.cli.js"}
	if err := r.Run("docker", args, nil, &stdout, &stderr); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return exitcode.NewHint(exitcode.Compatibility,
			"publish an API image with workers:manifest before deploying this worker catalog",
			"API image %s cannot provide its worker manifest (%s)", image, detail)
	}
	var apiManifest struct {
		RuntimeContractVersion int `json:"runtimeContractVersion"`
		Workloads              []struct {
			ID             string `json:"id"`
			IsolationClass string `json:"isolationClass"`
		} `json:"workloads"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &apiManifest); err != nil {
		return exitcode.New(exitcode.Compatibility, "API image returned an invalid worker manifest: %v", err)
	}
	available := make(map[string]string, len(apiManifest.Workloads))
	for _, workload := range apiManifest.Workloads {
		available[workload.ID] = workload.IsolationClass
	}
	for _, pool := range pools.Pools {
		if pool.RuntimeContractVersion != 1 || len(pool.Workloads) == 0 {
			continue
		}
		for _, workloadID := range pool.Workloads {
			class, ok := available[workloadID]
			if !ok {
				return exitcode.New(exitcode.Compatibility, "API image does not register workload %s assigned to pool %s", workloadID, pool.PoolID)
			}
			if pool.PoolClass != nil && class != *pool.PoolClass {
				return exitcode.New(exitcode.Compatibility,
					"API workload %s uses class %s but pool %s selects class %s", workloadID, class, pool.PoolID, *pool.PoolClass)
			}
		}
	}
	if apiManifest.RuntimeContractVersion != 1 {
		return exitcode.New(exitcode.Compatibility,
			"API image worker contract version %d is not supported by deployment pool metadata", apiManifest.RuntimeContractVersion)
	}
	return nil
}

func (r *Runtime) verifyImageHasFile(image, path string, env []string) error {
	if _, err := r.LookPath("docker"); err != nil {
		return exitcode.New(exitcode.InvalidInput, "docker is not installed")
	}
	var stderr bytes.Buffer
	args := []string{"run", "--rm", "--entrypoint", "test", image, "-f", path}
	err := r.Run("docker", args, env, nil, &stderr)
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return exitcode.NewHint(exitcode.Compatibility,
			"rebuild and push qabas1-api so the image includes worker CLIs, then redeploy",
			"API image %s is missing required worker entrypoint %s (%s)", image, path, detail)
	}
	return nil
}
