package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/qabas1/qabas1-cli/internal/output"
)

func TestReplicaProgressPlainOutput(t *testing.T) {
	var buf bytes.Buffer
	printer := &output.Printer{Out: &buf, Err: &buf}
	if err := replicaProgress(printer)(context.Background(), "waiting for API", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); !strings.Contains(got, "waiting for API ...") || !strings.Contains(got, "done: waiting for API") || strings.Contains(got, "\x1b[") {
		t.Fatalf("unexpected plain progress output: %q", got)
	}
}

func TestReplicaProgressPreservesError(t *testing.T) {
	var buf bytes.Buffer
	printer := &output.Printer{Out: &buf, Err: &buf}
	want := errors.New("compose failed")
	if got := replicaProgress(printer)(context.Background(), "starting services", func() error { return want }); got != want {
		t.Fatalf("error = %v, want %v", got, want)
	}
	if !strings.Contains(buf.String(), "failed: starting services") {
		t.Fatalf("failure missing from progress: %q", buf.String())
	}
}
