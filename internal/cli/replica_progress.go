package cli

import (
	"context"
	"fmt"
	"os"
	"time"

	"golang.org/x/term"

	"github.com/qabas1/qabas1-cli/internal/output"
)

// replicaProgress keeps long Compose and health waits visible without changing
// their buffered SSH execution or printing escape sequences into logs and JSON.
func replicaProgress(out *output.Printer) func(context.Context, string, func() error) error {
	return func(ctx context.Context, label string, work func() error) error {
		if out.Quiet || out.JSON {
			return work()
		}
		started := time.Now()
		file, terminal := out.Out.(*os.File)
		terminal = terminal && term.IsTerminal(int(file.Fd()))
		if !terminal {
			out.Printf("    %s ...\n", label)
		}
		done := make(chan struct{})
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			if terminal {
				frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
				ticker := time.NewTicker(120 * time.Millisecond)
				defer ticker.Stop()
				frame := 0
				for {
					select {
					case <-done:
						return
					case <-ticker.C:
						fmt.Fprintf(out.Out, "\r\x1b[2K    %s %s (%s)", frames[frame], label, time.Since(started).Round(time.Second))
						frame = (frame + 1) % len(frames)
					}
				}
			}
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-ticker.C:
					out.Printf("    still %s (%s)\n", label, time.Since(started).Round(time.Second))
				}
			}
		}()
		err := work()
		close(done)
		<-stopped
		if terminal {
			fmt.Fprint(out.Out, "\r\x1b[2K")
		}
		if err != nil {
			out.Printf("    failed: %s (%s)\n", label, time.Since(started).Round(time.Second))
		} else {
			out.Printf("    done: %s (%s)\n", label, time.Since(started).Round(time.Second))
		}
		return err
	}
}
