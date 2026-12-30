package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/qabas1/qabas1-cli/internal/dr"
	"github.com/qabas1/qabas1-cli/internal/pgctl"
	"github.com/qabas1/qabas1-cli/internal/replica"
	"github.com/spf13/cobra"
)

func TestPrintFactsWriterIncidentSnapshots(t *testing.T) {
	for _, tc := range []struct {
		state, container, detail string
		postgres                 *pgctl.Status
	}{
		{"READ_ONLY", "running", "effective read-only: true, default read-only: true", &pgctl.Status{TxReadOnly: true, EffectiveReadOnly: true}},
		{"STOPPED", "exited", "Writer PostgreSQL [STOPPED], container exited", nil},
	} {
		t.Run(tc.state, func(t *testing.T) {
			var out bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&out)
			printFacts(cmd, nil, dr.Facts{
				Self: "dr1", Writer: "hq", LeaseLocalOnly: true,
				WriterReachable: tc.postgres != nil,
				WriterStatus:    dr.WriterStatus{State: tc.state, Container: tc.container, Authority: "expired", MinIO: "exited"},
				VerdictCode:     tc.state,
				Nodes:           []replica.NodeStatus{{Name: "hq", Reachable: true, Postgres: tc.postgres}},
			})
			got := out.String()
			if !strings.Contains(got, tc.detail) || !strings.Contains(got, "Verdict ["+tc.state+"]") ||
				strings.Contains(got, "HEALTHY") || strings.Contains(got, "writable at") {
				t.Fatalf("unexpected human status:\n%s", got)
			}
		})
	}
}
