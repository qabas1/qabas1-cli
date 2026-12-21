package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"golang.org/x/term"

	"github.com/qabas1/qabas1-cli/internal/nodeexec"
	"github.com/qabas1/qabas1-cli/internal/output"
	"github.com/qabas1/qabas1-cli/internal/redact"
)

// replicaComposeStream displays Compose's native per-service progress. SSH gets
// a PTY only for this command, so Compose can render its interactive status UI.
func replicaComposeStream(out *output.Printer) func(context.Context, nodeexec.Executor, string) error {
	return func(ctx context.Context, x nodeexec.Executor, command string) error {
		if out.Quiet || out.JSON {
			_, err := nodeexec.Output(ctx, x, command)
			return err
		}
		streamer, ok := x.(nodeexec.StreamExecutor)
		if !ok {
			_, err := nodeexec.Output(ctx, x, command)
			return err
		}
		file, terminal := out.Out.(*os.File)
		terminal = terminal && term.IsTerminal(int(file.Fd()))
		mode := "plain"
		if terminal {
			mode = "tty"
		}
		command = strings.Replace(command, "docker compose ", "docker compose --progress "+mode+" ", 1)
		writer := &composeRedactingWriter{out: out.Out}
		res, err := streamer.RunStream(ctx, command, nil, writer, terminal)
		writer.Flush()
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			return &nodeexec.ScriptError{Node: x.Node(), ExitCode: res.ExitCode, Stderr: res.Stderr}
		}
		return nil
	}
}

// Compose redraws lines with CR as well as LF. Buffer through each complete
// frame so a secret split across SSH writes is redacted before display.
type composeRedactingWriter struct {
	mu      sync.Mutex
	out     io.Writer
	pending []byte
}

func (w *composeRedactingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, b := range p {
		w.pending = append(w.pending, b)
		if b == '\r' || b == '\n' {
			if err := w.flushLocked(); err != nil {
				return 0, err
			}
		}
	}
	return len(p), nil
}

func (w *composeRedactingWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.flushLocked()
}

func (w *composeRedactingWriter) flushLocked() error {
	if len(w.pending) == 0 {
		return nil
	}
	_, err := fmt.Fprint(w.out, redact.String(string(w.pending)))
	w.pending = w.pending[:0]
	return err
}
