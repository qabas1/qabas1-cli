package dr

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qabas1/qabas1-cli/internal/cluster"
	"github.com/qabas1/qabas1-cli/internal/lease"
	"github.com/qabas1/qabas1-cli/internal/nodeexec"
	"github.com/qabas1/qabas1-cli/internal/replica"
)

// ctxExec behaves like nodeexec.Local: it fails once ctx is done, and scripts that
// contain hang block until then (a peer behind a dead tunnel).
type ctxExec struct {
	*nodeexec.Fake
	hang string
}

type renewalProbeExec struct {
	nodeexec.Executor
	onReady func()
}

func (x renewalProbeExec) Run(ctx context.Context, script string, stdin io.Reader) (nodeexec.Result, error) {
	if script == demotionStateScript {
		x.onReady()
	}
	return x.Executor.Run(ctx, script, stdin)
}

func (c ctxExec) Run(ctx context.Context, script string, stdin io.Reader) (nodeexec.Result, error) {
	if c.hang != "" && strings.Contains(script, c.hang) {
		<-ctx.Done()
		return nodeexec.Result{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nodeexec.Result{}, err
	}
	return c.Fake.Run(ctx, script, stdin)
}

// leaseWriter is hq as the renewing writer (system identifier 73) with the shared
// replication password present, so peers are probed.
func leaseWriter(t *testing.T, hq *nodeexec.Fake, hang string) *Engine {
	t.Helper()
	hq.OnOut("docker inspect -f", "running\n")
	hq.OnOut("FROM pg_settings WHERE name", "off|default|||73|3")
	hq.OnOut(demotionStateScript, "clear")
	e := newDR(t, nil, nil)
	e.Self = "hq"
	for _, name := range []string{"a", "b", "c"} {
		e.Witnesses = append(e.Witnesses, &lease.FileWitness{Label: name, Path: filepath.Join(e.Paths.StateDir, name+".json")})
	}
	e.Connect = func(_ context.Context, n cluster.Node) (nodeexec.Executor, error) {
		return ctxExec{Fake: hq, hang: hang}, nil
	}
	if _, err := cluster.EnsureSecret(e.Paths, cluster.SharedScope, cluster.SecretReplicationPassword); err != nil {
		t.Fatal(err)
	}
	return e
}

func shortProbes(t *testing.T, d time.Duration) {
	old := probeTimeout
	probeTimeout = d
	t.Cleanup(func() { probeTimeout = old })
}

func TestRenewFailsClosedOnHungPeerProbe(t *testing.T) {
	shortProbes(t, time.Second)
	hq := nodeexec.NewFake("hq").OnOut("pg_is_in_recovery()", writerRow)
	e := leaseWriter(t, hq, "host=10.66.0.2 ")
	// The caller's budget runs out while the probe hangs: the writer fences.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err := e.Renew(ctx)
	if err != nil || res.Renewed || !res.Fenced {
		t.Fatalf("hung peer must fence: %+v %v", res, err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("renew took %v", time.Since(start))
	}
	if !strings.Contains(hq.Files[e.Layout("hq").WriterFile()], `"writerNode": "hq"`) || !hq.Ran("default_transaction_read_only = on") || !hq.Ran("docker stop -t 2 qabas1-postgres qabas1-minio") {
		t.Fatal("writer was not fenced")
	}
	if len(res.Warnings) == 0 {
		t.Fatal("unknown promotable peer should produce a warning")
	}
}

func TestRenewFailsClosedWithoutWitnessQuorum(t *testing.T) {
	hq := nodeexec.NewFake("hq").OnOut("pg_is_in_recovery()", writerRow)
	e := leaseWriter(t, hq, "")
	e.Witnesses = nil
	res, err := e.Renew(context.Background())
	if err != nil || res.Renewed || !res.Fenced || !strings.Contains(res.Reason, "three independent") {
		t.Fatalf("missing witnesses must fence: %+v %v", res, err)
	}
	if hq.Ran("host=10.66.0.") {
		t.Fatal("must fail before peer probes")
	}
}

func TestRenewStoppedPostgresExpiresLeaseWithoutDemotion(t *testing.T) {
	hq := nodeexec.NewFake("hq").OnOut("docker inspect -f", "exited\n")
	e := leaseWriter(t, hq, "")
	res, err := e.Renew(context.Background())
	if err != nil || !res.Fenced || !strings.Contains(res.Reason, "container exited") {
		t.Fatalf("stopped writer must have a causal failure: %+v %v", res, err)
	}
	if hq.Ran("pg_is_in_recovery()") || hq.Ran("default_transaction_read_only = on") || hq.Ran("docker stop -t 2 qabas1-postgres") || hq.Ran("qabas.DEMOTED") {
		t.Fatal("stopped PostgreSQL container must not receive SQL, stop, or demotion operations")
	}
	if !hq.Ran("docker stop -t 2 qabas1-minio") {
		t.Fatal("strict fencing must stop MinIO even when PostgreSQL is already stopped")
	}
	if !strings.Contains(hq.Files[e.Layout("hq").WriterFile()], `"writerNode": "hq"`) {
		t.Fatal("local API lease was not expired")
	}
}

func TestRenewLocalOnlyRequiresExplicitMode(t *testing.T) {
	hq := nodeexec.NewFake("hq").OnOut("pg_is_in_recovery()", writerRow)
	e := leaseWriter(t, hq, "")
	enrollLocalWriter(t, e)
	res, err := e.Renew(context.Background())
	if err != nil || !res.Renewed || !res.Outcome.LocalOnly || !res.Outcome.Granted {
		t.Fatalf("explicit local-only renewal: %+v %v", res, err)
	}
	if hq.Ran("host=10.66.0.") {
		t.Fatal("local-only renewal probed non-voting peers")
	}
	e.Cluster.LeaseMode = ""
	res, err = e.Renew(context.Background())
	if err != nil || res.Renewed || !res.Fenced || !strings.Contains(res.Reason, "lease policy invalid") {
		t.Fatalf("legacy implicit mode must fence: %+v %v", res, err)
	}
}

func enrollLocalWriter(t *testing.T, e *Engine) {
	t.Helper()
	e.Witnesses = nil
	e.Cluster.Witnesses = nil
	e.Cluster.LeaseMode = cluster.LeaseModeLocalOnly
	e.DurabilityProof = nil
	if err := cluster.Save(e.Paths, e.Cluster); err != nil {
		t.Fatal(err)
	}
	l := e.Layout(e.Self)
	if err := lease.WriteFile(l.WriterFile(), lease.Record{WriterNode: e.Self, Epoch: e.Cluster.Epoch, LeaseExpiresAt: e.now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.NodeEnvFile(), []byte("QABAS_NODE="+e.Self+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

type flakyWriterProbe struct {
	nodeexec.Executor
	failOn string
	failed bool
}

func (x *flakyWriterProbe) Run(ctx context.Context, script string, stdin io.Reader) (nodeexec.Result, error) {
	if !x.failed && strings.Contains(script, x.failOn) {
		x.failed = true
		return nodeexec.Result{ExitCode: 1, Stderr: "temporary probe failure"}, nil
	}
	return x.Executor.Run(ctx, script, stdin)
}

func TestLocalOnlyRenewRetriesTransientProbeBeforeExpiring(t *testing.T) {
	for _, probe := range []string{"docker inspect -f", "psql"} {
		t.Run(probe, func(t *testing.T) {
			hq := nodeexec.NewFake("hq").OnOut("pg_is_in_recovery()", writerRow)
			e := leaseWriter(t, hq, "")
			enrollLocalWriter(t, e)
			path := e.Layout(e.Self).WriterFile()
			if err := lease.WriteFile(path, lease.Record{WriterNode: e.Self, Epoch: e.Cluster.Epoch, LeaseExpiresAt: e.now().Add(time.Minute)}); err != nil {
				t.Fatal(err)
			}
			x := &flakyWriterProbe{Executor: hq, failOn: probe}
			e.Connect = func(context.Context, cluster.Node) (nodeexec.Executor, error) { return x, nil }
			res, err := e.Renew(context.Background())
			if err != nil || !res.Renewed || res.FenceAttempted || len(res.Warnings) != 1 {
				t.Fatalf("expected recovery within one renewal: %+v, %v", res, err)
			}
			var record lease.Record
			if err := json.Unmarshal([]byte(hq.Files[path]), &record); err != nil || !record.Valid(e.now()) {
				t.Fatalf("expected valid writer lease: %+v, %v", record, err)
			}
			if strings.Count(strings.Join(hq.Scripts, "\n"), "mv -f ") != 1 || !hq.Ran(demotionStateScript) {
				t.Fatalf("expected full readiness check and a single lease write: %v", hq.Scripts)
			}
		})
	}
}

func TestLocalOnlyRenewRetainsServicesDuringStartup(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(*nodeexec.Fake)
		hang      string
	}{
		{"postgres starting", func(f *nodeexec.Fake) {
			f.On("pg_is_in_recovery()", nodeexec.Result{ExitCode: 2, Stderr: "57P03: the database system is starting up"})
		}, ""},
		{"compose recreation", func(f *nodeexec.Fake) {
			f.OnOut("docker inspect -f", "restarting")
		}, ""},
		{"docker inspect deadline", func(*nodeexec.Fake) {}, "docker inspect -f"},
		{"administrator read-only", func(f *nodeexec.Fake) {
			f.OnOut("pg_is_in_recovery()", strings.TrimSuffix(writerRow, "off")+"on")
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hq := nodeexec.NewFake("hq")
			tc.configure(hq)
			e := leaseWriter(t, hq, tc.hang)
			enrollLocalWriter(t, e)
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			res, err := e.Renew(ctx)
			if err != nil || res.Renewed || res.FenceAttempted {
				t.Fatalf("startup should expire the API lease without fencing data services: %+v, %v", res, err)
			}
			var expired lease.Record
			if err := json.Unmarshal([]byte(hq.Files[e.Layout(e.Self).WriterFile()]), &expired); err != nil ||
				expired.Valid(e.now()) || expired.WriterNode != e.Self || expired.Epoch != e.Cluster.Epoch {
				t.Fatalf("API lease not expired with original writer/epoch: %+v, %v", expired, err)
			}
			if hq.Ran("ALTER SYSTEM") || hq.Ran("docker stop") {
				t.Fatal("startup or read-only policy triggered a persistent fence")
			}
			e.Reconnect(e.Self)
			fresh := nodeexec.NewFake("hq").OnOut("docker inspect -f", "running").
				OnOut("pg_is_in_recovery()", writerRow).OnOut(demotionStateScript, "clear")
			e.Connect = func(context.Context, cluster.Node) (nodeexec.Executor, error) { return fresh, nil }
			for i := 0; i < 3; i++ {
				res, err := e.Renew(context.Background())
				if err != nil || !res.Renewed || res.FenceAttempted {
					t.Fatalf("post-startup renewal %d: %+v, %v", i+1, res, err)
				}
			}
		})
	}
}

func TestLocalOnlyRenewFencesConflictingEpochAndRetainsJournal(t *testing.T) {
	hq := nodeexec.NewFake("hq").OnOut("pg_is_in_recovery()", writerRow)
	e := leaseWriter(t, hq, "")
	enrollLocalWriter(t, e)
	path := e.Layout(e.Self).WriterFile()
	if err := lease.WriteFile(path, lease.Record{WriterNode: e.Self, Epoch: e.Cluster.Epoch + 1}); err != nil {
		t.Fatal(err)
	}
	res, err := e.Renew(context.Background())
	if err != nil || !res.Fenced || res.Renewed {
		t.Fatalf("higher local epoch must fence: %+v, %v", res, err)
	}
	var expired lease.Record
	if err := json.Unmarshal([]byte(hq.Files[path]), &expired); err != nil || expired.Epoch != e.Cluster.Epoch+1 || expired.Valid(e.now()) {
		t.Fatalf("fencing must preserve the conflicting epoch: %+v, %v", expired, err)
	}
	j, err := e.loadFenceJournal("")
	if err != nil || !j.LeaseExpired || !j.ReadOnlySet || !j.ServicesStopped || j.PreviousSetting == nil || j.PreviousSetting.SystemIdentifier != "73" {
		t.Fatalf("incomplete fence evidence: %+v, %v", j, err)
	}
	if err := lease.WriteFile(path, lease.Record{WriterNode: e.Self, Epoch: e.Cluster.Epoch}); err != nil {
		t.Fatal(err)
	}
	res, err = e.Renew(context.Background())
	if err != nil || res.Renewed || !strings.Contains(res.Reason, "fence journal") {
		t.Fatalf("a rewritten lease must not clear the recorded fence: %+v, %v", res, err)
	}
	count := 0
	for _, cmd := range hq.Log {
		if strings.Contains(cmd, "ALTER SYSTEM") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected one persistent fence mutation, got %d", count)
	}
}

func TestFenceJournalDoesNotRetryAnUnconfirmedSettingMutation(t *testing.T) {
	hq := nodeexec.NewFake("hq").On("ALTER SYSTEM", nodeexec.Result{ExitCode: 1, Stderr: "timed out"})
	e := leaseWriter(t, hq, "")
	e.Witnesses = nil
	res, err := e.Renew(context.Background())
	if err == nil || res.Renewed || !res.FenceAttempted {
		t.Fatalf("ambiguous mutation was treated as success: %+v, %v", res, err)
	}
	j, err := e.loadFenceJournal("")
	if err != nil || !j.ReadOnlyPending || j.ReadOnlySet || !j.LeaseExpired || !j.ServicesStopped {
		t.Fatalf("fence must record uncertain SQL mutation and completed steps: %+v, %v", j, err)
	}
	res, err = e.Renew(context.Background())
	if err == nil || res.Renewed || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("retry must keep the fence and report the uncertainty: %+v, %v", res, err)
	}
	count := 0
	for _, cmd := range hq.Log {
		if strings.Contains(cmd, "ALTER SYSTEM") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("uncertain SQL mutation repeated: count %d", count)
	}
}

func TestLocalOnlyRenewRechecksEpochAfterReadinessProbe(t *testing.T) {
	hq := nodeexec.NewFake("hq").OnOut("pg_is_in_recovery()", writerRow)
	e := leaseWriter(t, hq, "")
	enrollLocalWriter(t, e)
	e.Connect = func(context.Context, cluster.Node) (nodeexec.Executor, error) {
		return renewalProbeExec{Executor: hq, onReady: func() {
			path := e.Layout(e.Self).WriterFile()
			if err := lease.WriteFile(path, lease.Record{WriterNode: e.Self, Epoch: e.Cluster.Epoch + 1}); err != nil {
				t.Fatal(err)
			}
		}}, nil
	}
	res, err := e.Renew(context.Background())
	if err != nil || res.Renewed || !res.Fenced || !strings.Contains(res.Reason, "changed before renewal") {
		t.Fatalf("authority changed during the probes: %+v, %v", res, err)
	}
}

func TestRenewFailsClosedWithoutDurabilityProof(t *testing.T) {
	hq := nodeexec.NewFake("hq").OnOut("pg_is_in_recovery()", writerRow)
	e := leaseWriter(t, hq, "")
	e.DurabilityProof = nil
	res, err := e.Renew(context.Background())
	if err != nil || res.Renewed || !res.Fenced || !strings.Contains(res.Reason, "durability proof unavailable") {
		t.Fatalf("missing durability proof must fence: %+v %v", res, err)
	}
}

func TestTimerInstallationIncludesReadOnlyCheck(t *testing.T) {
	hq := nodeexec.NewFake("hq")
	e := leaseWriter(t, hq, "")
	if err := e.InstallTimer(context.Background(), "hq", "/usr/bin/qabas"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(hq.Files["/etc/systemd/system/"+CheckService], "dr check") || !strings.Contains(hq.Files["/etc/systemd/system/"+CheckTimer], "OnCalendar=*:0/5") {
		t.Fatal("check units missing")
	}
	if !hq.Ran("systemctl enable --now " + LeaseTimer + " " + CheckTimer) {
		t.Fatal("both timers must be enabled")
	}
	if err := e.StopTimer(context.Background(), "hq"); err != nil {
		t.Fatal(err)
	}
	if !hq.Ran("systemctl disable --now "+LeaseTimer) || !hq.Ran("systemctl disable --now "+CheckTimer) {
		t.Fatal("both timers must stop on writer transition")
	}
}

func TestPeerProbeQuotesConninfoForContainerShell(t *testing.T) {
	hq := nodeexec.NewFake("hq").OnOut("host=10.66.0.2 ", "t|73")
	probeWritable(context.Background(), hq, "10.66.0.2", "secret-password", "73")
	if len(hq.Scripts) != 1 {
		t.Fatalf("expected one probe, got %d", len(hq.Scripts))
	}
	inner := `read -r PGPASSWORD; export PGPASSWORD; exec psql -X -At ` +
		nodeexec.Quote("host=10.66.0.2 port=5432 dbname=postgres user=qabas_replica sslmode=require gssencmode=disable connect_timeout=2") +
		` -c ` + nodeexec.Quote(`SELECT pg_is_in_recovery(), (SELECT system_identifier FROM pg_control_system())`)
	want := `docker exec -i qabas1-postgres sh -c ` + nodeexec.Quote(inner)
	if hq.Scripts[0] != want {
		t.Fatalf("probe must pass the full conninfo and SQL as one shell argument:\n%s", hq.Scripts[0])
	}
	if strings.Contains(hq.Scripts[0], "secret-password") {
		t.Fatal("replication password leaked into process arguments")
	}
}

func TestPeerProbeMalformedResultIsUnknown(t *testing.T) {
	hq := nodeexec.NewFake("hq").OnOut("host=10.66.0.2 ", "invalid-row")
	writable, unknown := probeWritableResult(context.Background(), hq, "10.66.0.2", "secret-password", "73")
	if writable || !unknown {
		t.Fatalf("malformed peer result: writable=%v unknown=%v", writable, unknown)
	}
}

func TestCheckWarnsOnLocalOnlyLease(t *testing.T) {
	hq := nodeexec.NewFake("hq").OnOut("nsenter -t", "10.66.0.2 via 172.21.0.1 dev eth0 src 172.21.0.2\nconnected=172.21.0.2")
	e := leaseWriter(t, hq, "")
	e.Witnesses = nil
	r := e.Check(context.Background())
	if r.OK || len(r.Warnings) == 0 || !strings.Contains(r.Warnings[0], "three independent") {
		t.Fatalf("missing strict witness failure: %+v", r)
	}
}

func TestRenewProbesPeersInParallel(t *testing.T) {
	shortProbes(t, 300*time.Millisecond)
	hq := nodeexec.NewFake("hq").OnOut("pg_is_in_recovery()", writerRow)
	e := leaseWriter(t, hq, "host=10.66.0.")
	start := time.Now()
	res, err := e.Renew(context.Background())
	if err != nil || res.Renewed || !res.Fenced {
		t.Fatalf("unknown peers must fence: %+v %v", res, err)
	}
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Fatalf("three hung peers took %v; probes must run in parallel", d)
	}
}

func TestRenewFencesOnlyForSameCluster(t *testing.T) {
	foreign := nodeexec.NewFake("hq").OnOut("host=10.66.0.2 ", "f|99").OnOut("host=10.66.0.", "t|73").OnOut("pg_is_in_recovery()", writerRow)
	e := leaseWriter(t, foreign, "")
	res, err := e.Renew(context.Background())
	if err != nil || !res.Renewed || res.Fenced {
		t.Fatalf("a writable PostgreSQL of another cluster must not fence: %+v %v", res, err)
	}
	if foreign.Ran("default_transaction_read_only = on") {
		t.Fatal("fenced for a foreign database")
	}

	same := nodeexec.NewFake("hq").OnOut("host=10.66.0.2 ", "f|73").OnOut("host=10.66.0.", "t|73").OnOut("pg_is_in_recovery()", writerRow)
	e = leaseWriter(t, same, "")
	res, err = e.Renew(context.Background())
	if err != nil || !res.Fenced || !strings.Contains(res.Reason, "dr1") {
		t.Fatalf("a second writer of this cluster must fence: %+v %v", res, err)
	}
}

func TestRenewSkipsUnprovisionedNodes(t *testing.T) {
	for _, phase := range []replica.Phase{replica.PhaseStack, replica.PhaseInvited} {
		hq := nodeexec.NewFake("hq").OnOut("host=10.66.0.3 ", "f|73").OnOut("host=10.66.0.", "t|73").OnOut("pg_is_in_recovery()", writerRow)
		e := leaseWriter(t, hq, "")
		if err := replica.SaveState(e.Paths, &replica.State{Node: "dr2", Phase: phase}); err != nil {
			t.Fatal(err)
		}
		res, err := e.Renew(context.Background())
		if err != nil || !res.Renewed || res.Fenced {
			t.Fatalf("%s: node still provisioning must not fence: %+v %v", phase, res, err)
		}
		if hq.Ran("host=10.66.0.3 ") {
			t.Fatalf("%s: unprovisioned node was probed", phase)
		}
		if !hq.Ran("host=10.66.0.2 ") {
			t.Fatalf("%s: provisioned peers must still be probed", phase)
		}
	}
}
