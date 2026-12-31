package cli

import (
	"strings"
	"testing"
)

func TestReplicaRemoveMissingNode(t *testing.T) {
	scheduleFixture(t, "hq")
	err := runRoot(t, "replica", "rm", "laptop", "--force", "--dry-run", "-y")
	if err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("expected missing replica error before confirmation, got %v", err)
	}
	if err := runRoot(t, "replica", "rm", "laptop", "--orphan-slot", "--dry-run", "-y"); err != nil {
		t.Fatal(err)
	}
	if err := runRoot(t, "replica", "rm", "dr1", "--orphan-slot", "--dry-run", "-y"); err == nil {
		t.Fatal("registered replica accepted as orphan")
	}
}
