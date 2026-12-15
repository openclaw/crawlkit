package output

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"testing"
)

func TestResolveJSONFlagWins(t *testing.T) {
	got, err := Resolve("text", true)
	if err != nil {
		t.Fatal(err)
	}
	if got != JSON {
		t.Fatalf("format = %q", got)
	}
}

func TestWriteJSON(t *testing.T) {
	var buf bytes.Buffer
	if err := Write(&buf, JSON, "status", map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte(`"ok": true`)) {
		t.Fatalf("json output = %s", buf.String())
	}
}

func TestWriteLogRejectsAmbiguousLabels(t *testing.T) {
	var buf bytes.Buffer
	if err := Write(&buf, Log, "status.ok-1", map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("status.ok-1=")) {
		t.Fatalf("log output = %s", buf.String())
	}
	for _, label := range []string{"bad\nlabel", "bad=label"} {
		if err := Write(&buf, Log, label, map[string]any{"ok": true}); !IsUsage(err) {
			t.Fatalf("Write label %q error = %v, want usage error", label, err)
		}
	}
}

func TestUsageError(t *testing.T) {
	_, err := Resolve("xml", false)
	if !IsUsage(err) {
		t.Fatalf("expected usage error, got %v", err)
	}
}

func TestIsUsageRecognizesPointerAndValue(t *testing.T) {
	cause := errors.New("missing argument")
	for _, err := range []error{UsageError{cause}, &UsageError{cause}} {
		wrapped := fmt.Errorf("command: %w", err)
		if !IsUsage(wrapped) || !IsUsage(errors.Join(cause, wrapped)) || !errors.Is(wrapped, cause) {
			t.Errorf("lost usage classification or cause for %T", err)
		}
	}
	if IsUsage(cause) || IsUsage(nil) {
		t.Fatal("classified unrelated or absent error as a usage failure")
	}
}

type reportedUsage struct{}

func (reportedUsage) Error() string { return "reported usage" }
func (reportedUsage) As(target any) bool {
	value, ok := target.(*UsageError)
	if ok {
		*value = UsageError{}
	}
	return ok
}

func TestIsUsageStopsAtFirstMatchingNode(t *testing.T) {
	for _, first := range []error{UsageError{}, &UsageError{}, reportedUsage{}} {
		err := errors.Join(first, (*fs.PathError)(nil))
		if !IsUsage(err) {
			t.Fatalf("missed usage classification for %T", first)
		}
	}
}
