package dr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qabas1/qabas1-cli/internal/cluster"
	"github.com/qabas1/qabas1-cli/internal/lease"
	"github.com/qabas1/qabas1-cli/internal/lock"
	"github.com/qabas1/qabas1-cli/internal/nodeexec"
)

type recoveryWriterFake struct {
	*nodeexec.Fake
	restored   bool
	failReload bool
	failRenew  bool
	leasePath  string
	timerTick  int
	verifying  bool
}

func (x *recoveryWriterFake) Run(ctx context.Context, script string, stdin io.Reader) (nodeexec.Result, error) {
	var sql string
	if stdin != nil {
		b, err := io.ReadAll(stdin)
		if err != nil {
			return nodeexec.Result{}, err
		}
		sql = string(b)
		stdin = strings.NewReader(sql)
	}
	switch {
	case x.failRenew && strings.Contains(script, "docker inspect -f"):
		return nodeexec.Result{ExitCode: 1, Stderr: "Docker became unavailable"}, nil
	case strings.Contains(script, "LastTriggerUSecMonotonic"):
		return nodeexec.Result{Stdout: strconv.Itoa(x.timerTick)}, nil
	case strings.Contains(script, "systemctl show --property=ActiveState,Result"):
		return nodeexec.Result{Stdout: "ActiveState=inactive\nResult=success"}, nil
	case x.verifying && strings.Contains(script, " /health/dr"):
		return nodeexec.Result{Stdout: `{"node":"hq","mode":"PRIMARY","readOnly":false}`}, nil
	case strings.Contains(script, " /health/ready"):
		return nodeexec.Result{Stdout: `{"data":{"ready":true}}`}, nil
	case strings.Contains(sql, "ALTER SYSTEM RESET"):
		x.restored = true
		if x.failReload {
			return nodeexec.Result{ExitCode: 1, Stderr: "interrupted after setting change"}, nil
		}
		return nodeexec.Result{Stdout: "t"}, nil
	case strings.Contains(sql, "FROM pg_settings WHERE name"):
		if x.restored {
			return nodeexec.Result{Stdout: "off|default|||73|3"}, nil
		}
		return nodeexec.Result{Stdout: "on|configuration file|/pg/postgresql.auto.conf|on|73|3"}, nil
	case strings.Contains(sql, "pg_is_in_recovery()") && strings.Contains(sql, "pg_control_checkpoint"):
		if x.restored {
			return nodeexec.Result{Stdout: writerRow}, nil
		}
		return nodeexec.Result{Stdout: "f|on|160004|3|0/9000000||||0||73|on"}, nil
	case strings.Contains(script, "QABAS_WRITER_STATE_FILE"):
		r, err := lease.ReadFile(x.leasePath)
		if err != nil {
			return nodeexec.Result{}, err
		}
		return nodeexec.Result{Stdout: fmt.Sprintf(`{"node":"hq","writerNode":"%s","epoch":%d,"leaseExpiresAt":%q}`, r.WriterNode, r.Epoch, r.LeaseExpiresAt.Format("2006-01-02T15:04:05.999999999Z07:00"))}, nil
	}
	return x.Fake.Run(ctx, script, stdin)
}

func recoveryFixture(t *testing.T, receiver string, sender string) (*Engine, *recoveryWriterFake) {
	t.Helper()
	e := newDR(t, nil, nil)
	e.Self = "hq"
	e.Paths.LockPath = filepath.Join(t.TempDir(), "operations.lock")
	e.Cluster.Nodes = e.Cluster.Nodes[:2]
	e.Cluster.Nodes[1].SSHHostKey = "SHA256:standby"
	enrollLocalWriter(t, e)
	slot := cluster.SlotName("dr1")
	hq := nodeexec.NewFake("hq").OnOut("docker ps --format", "qabas1-api-1\nqabas1-api-2").
		OnOut("/health/dr", `{"node":"hq","mode":"SYSTEM_READ_ONLY","readOnly":true}`).
		OnOut("FROM pg_stat_replication", sender).
		OnOut("FROM pg_replication_slots", slot+"|t|0/8000000|reserved|1|2|123").
		OnOut(demotionStateScript, "clear").
		OnOut("docker inspect -f", "running").
		OnOut("_prisma_migrations", "0|abcdef")
	registry, err := os.ReadFile(cluster.File(e.Paths))
	if err != nil {
		t.Fatal(err)
	}
	dr1 := nodeexec.NewFake("dr1").OnOut("cluster.yaml", string(registry)).
		OnOut("cat --", "QABAS_NODE=dr1\nQABAS_SITE_ROLE=standby").
		OnOut("SELECT slot_name, sender_host", receiver).
		OnOut("pg_is_in_recovery()", standbyRow).
		OnOut("_prisma_migrations", "0|abcdef")
	writer := &recoveryWriterFake{Fake: hq, leasePath: e.Layout("hq").WriterFile()}
	e.Connect = func(_ context.Context, n cluster.Node) (nodeexec.Executor, error) {
		if n.Name == "hq" {
			return writer, nil
		}
		return dr1, nil
	}
	if err := e.saveFenceJournal(fenceJournal{
		Writer: "hq", Epoch: e.Cluster.Epoch, At: e.now(), Reason: "authority unavailable",
		Initiator: "dr lease renew", LeaseExpired: true, ReadOnlyPending: true, ReadOnlySet: true,
		PreviousSetting: &readOnlySetting{Default: "off", Source: "default", SystemIdentifier: "73", Timeline: "3"},
	}); err != nil {
		t.Fatal(err)
	}
	return e, writer
}

const physicalSender = "qabas_dr1|10.66.0.2|streaming|0/9000000|0/9000000|0|async|123|0/9000000|0"
const walArchiver = "pg_receivewal|10.66.0.8|streaming|0/9000000||0|async|124|0/9000000|0"

func TestRecoverWriterDryRunAndApply(t *testing.T) {
	e, writer := recoveryFixture(t, cluster.SlotName("dr1")+"|10.66.0.1|3", physicalSender+"\n"+walArchiver)
	ctx := context.Background()
	before, err := os.ReadFile(e.fenceJournalPath())
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.RecoverWriter(ctx, false, "")
	after, readErr := os.ReadFile(e.fenceJournalPath())
	if err != nil || readErr != nil || string(before) != string(after) ||
		r.State != "ready" || len(r.Peers) != 1 || writer.restored {
		t.Fatalf("dry-run mutated state or refused valid evidence: %+v, %v, %v", r, err, readErr)
	}
	r, err = e.RecoverWriter(ctx, true, "hq")
	if err != nil || r.State != "awaiting-automatic-renewals" || !writer.restored || r.Archive == "" || !writer.Ran("ROLLBACK") {
		t.Fatalf("apply did not restore and renew: %+v, %v", r, err)
	}
	if _, err := os.Stat(e.fenceJournalPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("active fence still present: %v", err)
	}
}

func TestRecoverWriterRejectsUnverifiedStandby(t *testing.T) {
	receiver := cluster.SlotName("dr1") + "|10.66.0.1|3"
	for _, tc := range []struct{ name, receiver, sender string }{
		{"stopped or stale receiver", "", physicalSender},
		{"spoofed application name", receiver, strings.Replace(physicalSender, "|123|", "|333|", 1)},
		{"wrong source", strings.Replace(receiver, "10.66.0.1", "10.66.0.9", 1), physicalSender},
		{"archiver only", receiver, walArchiver},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, writer := recoveryFixture(t, tc.receiver, tc.sender)
			r, err := e.RecoverWriter(context.Background(), true, "hq")
			if err == nil || r.State != "refused" || writer.restored {
				t.Fatalf("ambiguous standby permitted recovery: %+v, %v", r, err)
			}
		})
	}
}

func TestRecoverWriterResumesAnInterruptedRestore(t *testing.T) {
	e, writer := recoveryFixture(t, cluster.SlotName("dr1")+"|10.66.0.1|3", physicalSender)
	writer.failReload = true
	r, err := e.RecoverWriter(context.Background(), true, "hq")
	if err == nil || r.State != "partial" || !writer.restored {
		t.Fatalf("interruption did not leave partial recovery: %+v, %v", r, err)
	}
	j, err := e.readFenceJournal()
	if err != nil || !j.RecoveryStarted {
		t.Fatalf("recovery intent not recorded: %+v, %v", j, err)
	}
	r, err = e.RecoverWriter(context.Background(), true, "hq")
	if err != nil || r.State != "awaiting-automatic-renewals" {
		t.Fatalf("could not resume recovery: %+v, %v", r, err)
	}
}

func TestVerifyWriterRecoveryRequiresThreeTimerRenewalsAndReplay(t *testing.T) {
	e, writer := recoveryFixture(t, cluster.SlotName("dr1")+"|10.66.0.1|3", physicalSender)
	ctx := context.Background()
	applied, err := e.RecoverWriter(ctx, true, "hq")
	if err != nil {
		t.Fatal(err)
	}
	j, err := readFenceJournalAt(applied.Archive)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate replay having advanced beyond the position captured before recovery.
	j.ReplayBeforeRecovery["dr1"] = "0/8000000"
	b, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(applied.Archive, b, 0o600); err != nil {
		t.Fatal(err)
	}
	writer.verifying = true
	tick := 0
	now := e.now()
	verify, err := e.verifyWriterRecovery(ctx, func() error {
		tick++
		// A fresh record with no corresponding timer invocation does not count.
		if tick > 1 {
			writer.timerTick++
		}
		if tick > 4 {
			return errors.New("verification never reached three renewals")
		}
		return lease.WriteFile(writer.leasePath, lease.Record{
			WriterNode: "hq", Epoch: e.Cluster.Epoch, LeaseExpiresAt: now.Add(time.Minute),
			RenewedAt: now.Add(time.Duration(tick) * time.Second),
		})
	})
	if err != nil || verify.State != "verified" || tick != 4 || verify.AutomaticRenewals != 3 {
		t.Fatalf("unexpected timer verification: %+v, %v, observations %d", verify, err, tick)
	}
}

func TestRecoveryApplyRespectsOperationsLock(t *testing.T) {
	e, writer := recoveryFixture(t, cluster.SlotName("dr1")+"|10.66.0.1|3", physicalSender)
	l, err := lock.Acquire(e.Paths.LockPath, lock.Info{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	report, err := e.RecoverWriter(context.Background(), true, "hq")
	if !errors.Is(err, lock.ErrBusy) || report.State != "refused" || writer.restored {
		t.Fatalf("recovery mutated state during another operation: %+v, %v", report, err)
	}
}

func TestRecoveryRenewalFailureRestoresFence(t *testing.T) {
	e, writer := recoveryFixture(t, cluster.SlotName("dr1")+"|10.66.0.1|3", physicalSender)
	writer.failRenew = true
	report, err := e.RecoverWriter(context.Background(), true, "hq")
	if err == nil || report.State != "partial" || !writer.Ran("docker stop") {
		t.Fatalf("failed renewal did not fail closed: %+v, %v", report, err)
	}
	j, err := e.readFenceJournal()
	if err != nil || !j.RecoveryStarted || !j.LeaseExpired {
		t.Fatalf("failed renewal lost the writer fence: %+v, %v", j, err)
	}
}
