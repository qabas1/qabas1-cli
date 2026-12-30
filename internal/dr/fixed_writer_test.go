package dr

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qabas1/qabas1-cli/internal/cluster"
	"github.com/qabas1/qabas1-cli/internal/lease"
	"github.com/qabas1/qabas1-cli/internal/nodeexec"
	"gopkg.in/yaml.v3"
)

func fixedWriterFixture(t *testing.T, hq *nodeexec.Fake) *Engine {
	t.Helper()
	e := newDR(t, map[string]*nodeexec.Fake{"hq": hq}, nil)
	e.Self = "hq"
	e.Cluster.SchemaVersion = cluster.FixedWriterSchema
	e.Cluster.LeaseMode = cluster.LeaseModeFixedWriter
	e.Cluster.Witnesses = nil
	credential := []byte(strings.Repeat("fixture-key:", 4))
	e.Cluster.FixedWriter = &cluster.FixedWriterPolicy{
		Node: "hq", Epoch: e.Cluster.Epoch, CredentialSHA256: fmt.Sprintf("%x", sha256.Sum256(credential)), SystemIdentifier: "73",
	}
	for i := range e.Cluster.Nodes {
		if e.Cluster.Nodes[i].Role == cluster.RoleStandby {
			e.Cluster.Nodes[i].Promotable = false
		}
	}
	registry, err := yaml.Marshal(e.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cluster.File(e.Paths), registry, 0o600); err != nil {
		t.Fatal(err)
	}
	credentialFile := cluster.FixedWriterCredentialPath(e.Paths)
	if err := os.MkdirAll(filepath.Dir(credentialFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentialFile, credential, 0o600); err != nil {
		t.Fatal(err)
	}
	layout := e.Layout("hq")
	if err := lease.WriteFile(layout.WriterFile(), lease.Record{WriterNode: "hq", Epoch: e.Cluster.Epoch, LeaseExpiresAt: e.now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.NodeEnvFile(), []byte("QABAS_NODE=hq\nQABAS_SITE_ROLE=primary\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestFixedWriterRefreshesWithoutPeersOrVotes(t *testing.T) {
	hq := nodeexec.NewFake("hq").OnOut("pg_is_in_recovery()", writerRow).OnOut(demotionStateScript, "clear")
	e := fixedWriterFixture(t, hq)
	for i := 0; i < 3; i++ {
		r, err := e.Renew(context.Background())
		if err != nil || !r.Renewed || r.FenceAttempted || !r.Record.Valid(e.now()) {
			t.Fatalf("fixed writer did not stay available: %+v, %v", r, err)
		}
	}
	if hq.Ran("host=10.66.0.") || hq.Ran("ALTER SYSTEM") || hq.Ran("docker stop") {
		t.Fatal("fixed-writer readiness used election or fencing actions")
	}
	if err := e.InstallTimer(context.Background(), "hq", "/usr/bin/qabas"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(hq.Files["/etc/systemd/system/"+LeaseService], "fixed-writer API readiness") {
		t.Fatal("fixed writer did not install observational timer")
	}
	cfg, err := RenderHAProxy(e.Cluster, RoutingOptions{Site: "branch", HealthHost: "api.example.test"})
	if err != nil || !strings.Contains(cfg, "server hq ") || strings.Contains(cfg, "server dr1 ") {
		t.Fatalf("routing did not isolate write ingress to HQ: %v\n%s", err, cfg)
	}
}

func TestFixedWriterRefusesConflictingIdentityWithoutServiceMutation(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		change       func(*testing.T, *Engine)
	}{
		{"credential absent on restored host", writerRow, func(t *testing.T, e *Engine) {
			if err := os.Remove(cluster.FixedWriterCredentialPath(e.Paths)); err != nil {
				t.Fatal(err)
			}
		}},
		{"running replica stale timer", writerRow, func(_ *testing.T, e *Engine) { e.Self = "dr1" }},
		{"different database", strings.Replace(writerRow, "|73|", "|99|", 1), func(*testing.T, *Engine) {}},
		{"database starting", "", func(*testing.T, *Engine) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hq := nodeexec.NewFake("hq").OnOut("pg_is_in_recovery()", tc.status).OnOut(demotionStateScript, "clear")
			e := fixedWriterFixture(t, hq)
			tc.change(t, e)
			r, err := e.Renew(context.Background())
			if err == nil || r.Renewed || r.FenceAttempted || len(hq.Files) != 0 || hq.Ran("ALTER SYSTEM") || hq.Ran("docker stop") {
				t.Fatalf("unverified fixed writer made a mutation: %+v, %v", r, err)
			}
		})
	}
}

func TestFixedWriterCannotTransitionOrChangePolicyInPlace(t *testing.T) {
	hq := nodeexec.NewFake("hq")
	e := fixedWriterFixture(t, hq)
	ctx := context.Background()
	_, promote := e.Promote(ctx, "dr1", PromoteOptions{BreakGlass: true, ConfirmName: "dr1"})
	_, grant := e.Grant(ctx, "dr1", e.Cluster.Epoch+1)
	_, switchErr := e.Switchover(ctx, "dr1", SwitchoverOptions{})
	_, failback := e.Failback(ctx, "dr1", SwitchoverOptions{}, RejoinOptions{})
	rejoin := e.Rejoin(ctx, "dr1", RejoinOptions{})
	if promote == nil || grant == nil || switchErr == nil || failback == nil || rejoin == nil || len(hq.Log) != 0 {
		t.Fatalf("fixed writer allowed a transition or ran external commands")
	}
	e.Cluster.Nodes[1].Promotable = true
	if err := cluster.Save(e.Paths, e.Cluster); err == nil {
		t.Fatal("replica became eligible")
	}
	e.Cluster.Nodes[1].Promotable = false
	e.Cluster.FixedWriter, e.Cluster.SchemaVersion, e.Cluster.LeaseMode = nil, cluster.SchemaVersion, cluster.LeaseModeLocalOnly
	if err := cluster.Save(e.Paths, e.Cluster); err == nil {
		t.Fatal("save removed fixed-writer policy")
	}
}
