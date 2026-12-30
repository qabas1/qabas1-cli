package dr

import (
	"context"
	"testing"

	"github.com/qabas1/qabas1-cli/internal/nodeexec"
)

func TestStrictCheckDoesNotAuthorizePromotion(t *testing.T) {
	hq := nodeexec.NewFake("hq").
		OnOut("current_setting('fsync')", "on|on|FIRST 1 (qabas_dr1)").
		OnOut("FROM pg_stat_replication", "qabas_dr1|10.66.0.2|streaming|0/100|0/100|0|sync|12|0/100|0")
	e := leaseWriter(t, hq, "")
	e.DurabilityProof = nil
	check := e.Check(context.Background())
	if check.OK || check.StrictPromotion == nil || check.StrictPromotion.State != "UNAVAILABLE" ||
		check.StrictPromotion.DurabilityVerifier || check.StrictPromotion.ObjectAcknowledgment != "UNVERIFIED" ||
		check.StrictPromotion.OldWriterFencing != "UNVERIFIED" {
		t.Fatalf("strict readiness inferred from incomplete evidence: %+v", check)
	}
	pg := check.StrictPromotion.PostgreSQL
	if pg == nil || pg.FSync != "on" || pg.SynchronousStandbyNames != "FIRST 1 (qabas_dr1)" ||
		len(pg.Replication) != 1 || pg.Replication[0].SyncState != "sync" {
		t.Fatalf("PostgreSQL observations were dropped: %+v", pg)
	}
	if _, err := e.Grant(context.Background(), "dr1", e.Cluster.Epoch+1); err == nil || len(hq.Files) != 0 {
		t.Fatal("missing verifier allowed a writer grant")
	}
}

func TestStrictCheckReportsInconclusiveSQLWithoutCallingVerifier(t *testing.T) {
	hq := nodeexec.NewFake("hq").On("current_setting('fsync')", nodeexec.Result{ExitCode: 1, Stderr: "database not reachable"})
	e := leaseWriter(t, hq, "")
	e.DurabilityProof = func(context.Context, string) error {
		t.Fatal("read-only check invoked an operation-level verifier")
		return nil
	}
	check := e.Check(context.Background())
	if check.StrictPromotion == nil || check.StrictPromotion.State != "REQUIRES_OPERATION_PROOF" ||
		check.StrictPromotion.PostgreSQL != nil || check.StrictPromotion.PostgreSQLError == "" {
		t.Fatalf("expected actionable, inconclusive evidence: %+v", check)
	}
}
