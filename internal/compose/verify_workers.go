package compose

import (
	"bytes"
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
