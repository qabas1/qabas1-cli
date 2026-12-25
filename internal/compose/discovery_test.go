package compose

import (
	"reflect"
	"testing"
)

func TestServicesForImage(t *testing.T) {
	raw := []byte(`services:
  api:
    image: ${QABASONE_API_IMAGE:?required}
  new-worker:
    image: ${QABASONE_API_IMAGE}
  app:
    image: ${QABASONE_APP_IMAGE}
`)
	got, err := ServicesForImage(raw, "QABASONE_API_IMAGE")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"api", "new-worker"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("services = %v, want %v", got, want)
	}
	if _, err := ServicesForImage(raw, "UNKNOWN_IMAGE"); err == nil {
		t.Fatal("missing image mapping should fail before deployment")
	}
}

func TestWorkerEntrypointsForImage(t *testing.T) {
	raw := []byte(`services:
  api:
    image: ${QABASONE_API_IMAGE:?required}
  migrate:
    image: ${QABASONE_API_IMAGE}
    restart: "no"
    command: [sh, -ec, "migrate"]
  operations-worker:
    image: ${QABASONE_API_IMAGE}
    command: [node, dist/modules/driver-app/operations.worker.cli.js]
  new-pool:
    image: ${QABASONE_API_IMAGE}
    command: [node, dist/workers/runtime/worker.cli.js]
  app:
    image: ${QABASONE_APP_IMAGE}
`)
	got, err := WorkerEntrypointsForImage(raw, "QABASONE_API_IMAGE")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"dist/modules/driver-app/operations.worker.cli.js", "dist/workers/runtime/worker.cli.js"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("entrypoints = %v, want %v", got, want)
	}
	bad := []byte(`services:
  api:
    image: ${QABASONE_API_IMAGE}
  new-pool:
    image: ${QABASONE_API_IMAGE}
    command: [sh, -c, "node missing.js"]
`)
	if _, err := WorkerEntrypointsForImage(bad, "QABASONE_API_IMAGE"); err == nil {
		t.Fatal("worker without a verifiable Node entrypoint accepted")
	}
}
