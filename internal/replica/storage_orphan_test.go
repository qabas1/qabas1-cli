package replica

import (
	"context"
	"strings"
	"testing"

	"github.com/qabas1/qabas1-cli/internal/cluster"
)

func TestRemoveOrphanStorageRule(t *testing.T) {
	fx := newFixture(t, preflightOK)
	fx.eng.Cluster.Nodes = append(fx.eng.Cluster.Nodes, cluster.Node{Name: "dr1", WGIP: "10.66.0.2"})
	fx.writer.OnOut("mc replicate ls", `Rules:
Remote Bucket: 10.66.0.2:9000/qabasone
  Rule ID: keep
  Priority: 1

Remote Bucket: 10.66.0.3:9000/qabasone
  Rule ID: retired
  Priority: 3`)
	ctx := context.Background()
	for _, ip := range []string{"10.66.0.2", "10.66.0.1", "10.66.0.4", "10.67.0.3", ""} {
		if err := fx.eng.RemoveOrphanStorageRule(ctx, ip, "keep"); err == nil {
			t.Fatalf("accepted unsafe target %q", ip)
		}
	}
	if err := fx.eng.RemoveOrphanStorageRule(ctx, "10.66.0.3", "old-id"); err == nil || fx.writer.Ran("mc replicate rm") {
		t.Fatal("removed a changed or registered rule")
	}
	if err := fx.eng.RemoveOrphanStorageRule(ctx, "10.66.0.3", "retired"); err != nil {
		t.Fatal(err)
	}
	if !fx.writer.Ran("mc replicate rm") || !fx.writer.Ran("retired") || fx.writer.Ran("--all") || fx.writer.Ran("keep") {
		t.Fatalf("unexpected MinIO command: %v", fx.writer.Scripts)
	}
}

func TestOrphanRuleIDRejectsAmbiguousListing(t *testing.T) {
	const target = "10.66.0.3:9000/qabasone"
	rule := "Remote Bucket: " + target + "\n  Rule ID: abc\n"
	for _, listing := range []string{rule + rule, strings.Replace(rule, "abc", "bad;id", 1),
		strings.Replace(rule, target, "1"+target, 1), "Remote Bucket: " + target, "unknown format"} {
		if _, err := orphanRuleID(listing, target); err == nil {
			t.Fatalf("accepted %q", listing)
		}
	}
}
