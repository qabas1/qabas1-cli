package cli

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/qabas1/qabas1-cli/internal/nodeexec"
	"github.com/qabas1/qabas1-cli/internal/output"
	"github.com/qabas1/qabas1-cli/internal/redact"
)

type composeStreamFake struct {
	command string
	tty     bool
}

func (f *composeStreamFake) Node() string { return "laptop" }
func (f *composeStreamFake) Close() error { return nil }
func (f *composeStreamFake) Run(context.Context, string, io.Reader) (nodeexec.Result, error) {
	panic("buffered Run should not be used")
}
func (f *composeStreamFake) RunStream(_ context.Context, command string, _ io.Reader, out io.Writer, tty bool) (nodeexec.Result, error) {
	f.command, f.tty = command, tty
	_, _ = out.Write([]byte("api Pull"))
	_, _ = out.Write([]byte("ing\rPASSWORD=sec"))
	_, _ = out.Write([]byte("retvalue\napi Pulled\n"))
	return nodeexec.Result{}, nil
}

func TestReplicaComposeStreamsPlainProgressAndRedactsSplitOutput(t *testing.T) {
	redact.Reset()
	defer redact.Reset()
	redact.Register("secretvalue")
	var buf bytes.Buffer
	printer := &output.Printer{Out: &buf, Err: &buf}
	fake := &composeStreamFake{}
	err := replicaComposeStream(printer)(context.Background(), fake, "docker compose --project-name qabasone up -d")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fake.command, "docker compose --progress plain --project-name") || fake.tty {
		t.Fatalf("unexpected stream command: %q, tty=%v", fake.command, fake.tty)
	}
	if got := buf.String(); !strings.Contains(got, "api Pulled") || strings.Contains(got, "secretvalue") || !strings.Contains(got, "PASSWORD=[REDACTED]") {
		t.Fatalf("unexpected stream output: %q", got)
	}
}
