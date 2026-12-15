//go:build unix

package remote

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestPreservationRejectsFIFOWithoutWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(path, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	sources := []PreservationSource{{Name: "archive", Path: path}}
	plan := func(ctx context.Context) (PreservationManifest, error) {
		return PlanPreservation(ctx, "gitcrawl", "example", sources, 3)
	}
	m, err := plan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Options{
		Endpoint: "https://remote.test", TokenProvider: StaticToken("test"),
		HTTPClient: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			t.Error("unexpected request for FIFO input")
			return nil, errors.New("unexpected request")
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"plan", "upload", "canceled upload"} {
		t.Run(op, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if op == "canceled upload" {
				cancel()
			}
			done := make(chan error, 1)
			go func() {
				if op == "plan" {
					_, err := plan(ctx)
					done <- err
				} else {
					_, err := client.UploadPreservation(ctx, m, sources)
					done <- err
				}
			}()
			select {
			case err := <-done:
				if err == nil || (op == "canceled upload" && !errors.Is(err, context.Canceled)) {
					t.Errorf("%s returned %v", op, err)
				}
			case <-time.After(time.Second):
				// Release a regressed reader so the test leaves no blocked goroutine.
				writer, err := os.OpenFile(path, os.O_WRONLY|unix.O_NONBLOCK, 0)
				if err == nil {
					writer.Close()
				}
				t.Fatal("blocked waiting for a FIFO writer")
			}
		})
	}
}
