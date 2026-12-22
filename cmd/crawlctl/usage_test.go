package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestSubcommandHelp(t *testing.T) {
	for command, hint := range map[string]string{
		"init": "-repo", "discover": "-app", "run": "JOB", "status": "--config",
		"logs": "--tail", "install": "-dry-run", "uninstall": "-backend", "preservation": "inspect",
	} {
		for _, help := range []string{"-h", "--help"} {
			t.Run(command+"/"+help, func(t *testing.T) {
				var out bytes.Buffer
				a := app{stdout: &out, stderr: io.Discard}
				err := a.run(t.Context(), []string{"--config", filepath.Join(t.TempDir(), "missing.toml"), command, help})
				if err != nil && !errors.Is(err, flag.ErrHelp) {
					t.Fatal(err)
				}
				if !strings.Contains(out.String(), command) || !strings.Contains(out.String(), hint) {
					t.Fatalf("help = %q, want %s and %s", out.String(), command, hint)
				}
			})
		}
	}
}
