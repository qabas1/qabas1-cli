package dr

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/qabas1/qabas1-cli/internal/cluster"
	"github.com/qabas1/qabas1-cli/internal/lease"
	"github.com/qabas1/qabas1-cli/internal/nodeexec"
)

func TestObservedWriterStatus(t *testing.T) {
	now := time.Date(2026, 12, 30, 13, 2, 0, 0, time.UTC)
	valid := lease.Record{WriterNode: "hq", Epoch: 3, LeaseExpiresAt: now.Add(time.Minute)}
	expired := lease.Record{WriterNode: "hq", Epoch: 3, LeaseExpiresAt: now}
	for _, tc := range []struct {
		name, container, sql, sqlError, minio, state, authority, verdict string
		record                                                           lease.Record
	}{
		{"fenced incident", "running", "f|on|160004|3|0/9000000||||0||73|on", "", "healthy", "READ_ONLY", "expired", "READ_ONLY", expired},
		{"effective read only", "running", strings.TrimSuffix(writerRow, "off") + "on", "", "healthy", "READ_ONLY", "valid", "READ_ONLY", valid},
		{"stopped incident with ping", "exited", "", "container exited", "exited", "STOPPED", "expired", "STOPPED", expired},
		{"cold start", "running", "", "the database system is starting up", "starting", "STARTING", "valid", "STARTING", valid},
		{"expired local lease", "running", writerRow, "", "healthy", "AUTHORITY_UNKNOWN", "expired", "AUTHORITY_UNKNOWN", expired},
		{"permission denied with ping", "", "", "permission denied", "", "UNKNOWN", "unknown", "UNKNOWN", lease.Record{}},
		{"recovering standby", "running", standbyRow, "", "healthy", "RECOVERY", "valid", "RECOVERY", valid},
		{"healthy primary", "running", writerRow, "", "healthy", "WRITABLE", "valid", "HEALTHY", valid},
		{"degraded MinIO", "running", writerRow, "", "unhealthy", "WRITABLE", "valid", "DEGRADED", valid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hq := nodeexec.NewFake("hq").OnOut(".State.Status}}' qabas1-postgres", tc.container).
				OnOut("qabas1-minio", tc.minio).OnOut("cat --", string(lease.Render(tc.record)))
			if tc.sqlError == "" {
				hq.OnOut("pg_is_in_recovery()", tc.sql)
			} else {
				hq.On("pg_is_in_recovery()", nodeexec.Result{ExitCode: 2, Stderr: tc.sqlError})
			}
			dr1 := nodeexec.NewFake("dr1").OnOut("ping -c", "hq=1")
			e := newDR(t, map[string]*nodeexec.Fake{"hq": hq, "dr1": dr1}, nil)
			e.Cluster.LeaseMode = cluster.LeaseModeLocalOnly
			e.Cluster.Witnesses = nil
			e.Now = func() time.Time { return now }
			f := e.Status(context.Background())
			if f.WriterStatus.State != tc.state || f.WriterStatus.Authority != tc.authority || f.VerdictCode != tc.verdict {
				t.Fatalf("writer status %+v, verdict %s", f.WriterStatus, f.VerdictCode)
			}
			if len(f.WriterSeenBy) != 1 || f.WriterSeenBy[0] != "dr1" {
				t.Fatalf("expected distinct WireGuard observation, got %v", f.WriterSeenBy)
			}
			payload, err := json.Marshal(f)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(payload), `"writerStatus":{"state":"`+tc.state+`"`) ||
				!strings.Contains(string(payload), `"verdictCode":"`+tc.verdict+`"`) {
				t.Fatalf("unexpected status JSON: %s", payload)
			}
			if tc.state == "UNKNOWN" && f.WriterStatus.SQLReady != nil {
				t.Fatal("permission failure must leave SQL readiness unknown")
			}
		})
	}
}
