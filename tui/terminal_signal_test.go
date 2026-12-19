//go:build darwin || linux

package tui

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

func TestRunRestoresTerminalOnSignal(t *testing.T) {
	const child = "CRAWLKIT_TEST_TERMINAL_SIGNAL_CHILD"
	if os.Getenv(child) == "1" {
		terminal := os.NewFile(3, "test-terminal")
		defer terminal.Close()
		err := Run(context.Background(), Options{
			Items: []Item{{Title: "signal fixture row"}},
			Stdin: terminal, Stdout: terminal,
		})
		if err != nil {
			t.Fatal(err)
		}
		return
	}

	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			master, slave, err := pty.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer master.Close()
			if err := pty.Setsize(slave, &pty.Winsize{Rows: 24, Cols: 80}); err != nil {
				slave.Close()
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunRestoresTerminalOnSignal$")
			cmd.Env = append(cmd.Environ(), child+"=1", "TERM=xterm-256color")
			cmd.ExtraFiles = []*os.File{slave}
			var diagnostic bytes.Buffer
			cmd.Stdout, cmd.Stderr = &diagnostic, &diagnostic
			err = cmd.Start()
			slave.Close()
			if err != nil {
				t.Fatal(err)
			}

			var output bytes.Buffer
			var sent bool
			var signalErr error
			buf := make([]byte, 4096)
			for {
				n, readErr := master.Read(buf)
				output.Write(buf[:n])
				if !sent && bytes.Contains(output.Bytes(), []byte("signal fixture row")) {
					sent = true
					signalErr = cmd.Process.Signal(sig)
				}
				if readErr != nil {
					if !errors.Is(readErr, io.EOF) && !errors.Is(readErr, syscall.EIO) {
						t.Errorf("read terminal: %v", readErr)
					}
					break
				}
			}
			waitErr := cmd.Wait()
			if ctx.Err() != nil {
				t.Fatalf("browser did not exit before the deadline (signal sent: %v)", sent)
			}
			if !sent || signalErr != nil || waitErr != nil {
				t.Fatalf("signal sent: %v, signal error: %v, exit: %v\n%s", sent, signalErr, waitErr, &diagnostic)
			}
			if !bytes.HasSuffix(output.Bytes(), []byte(terminalRestoreSequence)) {
				t.Error("browser exited without restoring terminal output")
			}
		})
	}
}
