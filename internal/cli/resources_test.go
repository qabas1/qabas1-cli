package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestResourceFlags(t *testing.T) {
	got := resourceFlags(30, true, "api", "qabasone", 4, 8, 9, 10)
	want := []string{"--interval", "30", "--watch", "--service", "api", "--project", "qabasone", "--throttle-threshold", "4", "--cpu-pressure-threshold", "8", "--memory-pressure-threshold", "9", "--io-pressure-threshold", "10"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resource flags = %#v, want %#v", got, want)
	}
}

func TestResourceSettingsFromEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("QABAS_RESOURCE_SAMPLE_INTERVAL=30\nQABAS_RESOURCE_THROTTLE_THRESHOLD=7.5\nQABAS_RESOURCE_CPU_PRESSURE_THRESHOLD=bad\nOTHER_SECRET=hidden\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := resourceSettings(path)
	if got.interval != 30 || got.throttle != 7.5 || got.cpuPressure != 10 || got.memoryPressure != 10 || got.ioPressure != 10 {
		t.Fatalf("resource settings = %+v", got)
	}
}
