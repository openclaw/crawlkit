package scheduler

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSchedulerPipeHelperProcess(t *testing.T) {
	mode := os.Getenv("CRAWLKIT_TEST_PIPE_MODE")
	if mode == "" {
		return
	}
	release := os.Getenv("CRAWLKIT_TEST_PIPE_RELEASE")
	if mode == "hold" {
		if err := os.WriteFile(release+".started", nil, 0o600); err != nil {
			os.Exit(2)
		}
		if err := waitForPipeMarker(release, time.Now().Add(20*time.Second)); err != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(release+".released", nil, 0o600); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	exe, err := os.Executable()
	if err != nil {
		os.Exit(2)
	}
	child := exec.Command(exe, "-test.run=^TestSchedulerPipeHelperProcess$")
	child.Env = append(os.Environ(), "CRAWLKIT_TEST_PIPE_MODE=hold")
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	if err := child.Start(); err != nil {
		os.Exit(3)
	}
	fmt.Println(`{"id":"synthetic","display_name":"Synthetic"}`)
	if mode == "wait" {
		if err := child.Wait(); err != nil {
			os.Exit(4)
		}
	}
	os.Exit(0)
}

func waitForPipeMarker(path string, deadline time.Time) error {
	for {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			return err
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("timed out waiting for %s", filepath.Base(path))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSchedulerBoundsInheritedOutputPipes(t *testing.T) {
	for _, name := range []string{"run", "discover", "run_canceled", "discover_canceled"} {
		t.Run(name, func(t *testing.T) {
			operation, cancelParent := strings.CutSuffix(name, "_canceled")
			if operation == "discover" && runtime.GOOS == "windows" {
				t.Skip("POSIX executable wrapper")
			}
			dir := t.TempDir()
			release := filepath.Join(dir, "release")
			mode := "parent"
			if cancelParent {
				mode = "wait"
			}
			t.Setenv("CRAWLKIT_TEST_PIPE_MODE", mode)
			t.Setenv("CRAWLKIT_TEST_PIPE_RELEASE", release)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			wrapper := filepath.Join(dir, "synthetic")
			if operation == "discover" {
				script := "#!/bin/sh\nexec '" + strings.ReplaceAll(exe, "'", "'\\''") + "' -test.run='^TestSchedulerPipeHelperProcess$'\n"
				if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan string, 1)
			finished := make(chan struct{})
			started := false
			t.Cleanup(func() {
				deadline := time.Now().Add(5 * time.Second)
				cancel()
				if err := os.WriteFile(release, nil, 0o600); err != nil {
					t.Error(err)
				}
				select {
				case <-finished:
				case <-time.After(time.Until(deadline)):
					t.Error("helper command failed to stop during cleanup")
				}
				if started {
					if err := waitForPipeMarker(release+".released", deadline); err != nil {
						t.Error(err)
					}
				}
			})
			go func() {
				defer close(finished)
				if operation == "run" {
					record := runCommand(ctx, time.Now, dir, "synthetic", "", []string{exe, "-test.run=^TestSchedulerPipeHelperProcess$"}, "", nil, 1024)
					done <- record.Error
				} else {
					done <- discoverOne(ctx, wrapper).Error
				}
			}()
			if err := waitForPipeMarker(release+".started", time.Now().Add(30*time.Second)); err != nil {
				t.Fatal(err)
			}
			started = true
			if cancelParent {
				select {
				case message := <-done:
					t.Fatalf("helper returned before cancellation: %q", message)
				default:
				}
				cancel()
			}
			select {
			case message := <-done:
				drainError := strings.Contains(message, exec.ErrWaitDelay.Error())
				if cancelParent {
					if message == "" || drainError {
						t.Fatalf("expected a canceled command to fail before pipe cleanup, got %q", message)
					}
				} else if !drainError {
					t.Fatalf("expected output-drain error, got %q", message)
				}
			case <-time.After(8 * time.Second):
				t.Fatal("scheduler waited for a descendant to release its output pipes")
			}
		})
	}
}
