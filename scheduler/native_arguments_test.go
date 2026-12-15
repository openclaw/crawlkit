package scheduler

import (
	"encoding/xml"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNativePlansRejectNULPaths(t *testing.T) {
	for _, backend := range []string{"cron", "launchd", "systemd", "windows"} {
		fields := []string{"executable", "config"}
		if backend == "cron" || backend == "launchd" {
			fields = append(fields, "logs")
		}
		for _, field := range fields {
			t.Run(backend+"/"+field, func(t *testing.T) {
				opts := InstallOptions{Backend: backend, Executable: "crawlctl", Paths: Paths{ConfigPath: "config.toml", LogDir: "logs"}}
				switch field {
				case "executable":
					opts.Executable += "\x00tail"
				case "config":
					opts.Paths.ConfigPath += "\x00tail"
				case "logs":
					opts.Paths.LogDir += "\x00tail"
				}
				plan, err := PlanInstall(opts)
				if err == nil || plan.Content != "" || len(plan.Command) != 0 || plan.Path != "" {
					t.Fatal("expected an error and no install plan for a path containing NUL")
				}
			})
		}
	}
}

func TestSystemdPlanPreservesLiteralArguments(t *testing.T) {
	plan, err := PlanInstall(InstallOptions{
		Backend: "systemd", Every: "1m", Executable: "/tmp/bin space-%n-${USER}/crawlctl",
		Paths: Paths{ConfigPath: "/tmp/literal-%n-${USER}-'quoted'/config.toml"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `ExecStart=@"/tmp/bin space-%%n-${USER}/crawlctl" "/tmp/bin space-%%n-$${USER}/crawlctl" "--config" "/tmp/literal-%%n-$${USER}-'quoted'/config.toml" "run"`
	if !strings.Contains(plan.Content, want) {
		t.Fatalf("systemd command must preserve literal arguments:\n%s", plan.Content)
	}
}

func TestSystemdInstallRejectsUnsupportedExecutablePaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PATH", t.TempDir())
	for _, character := range []string{"'", "\"", "\\", "\n", "\t", "\x00", "\x7f"} {
		_, err := Install(InstallOptions{Backend: "systemd", Every: "1m", Executable: "/tmp/bin" + character + "/crawlctl", Paths: Paths{ConfigPath: "/tmp/config.toml"}})
		if err == nil || !strings.Contains(err.Error(), "systemd executable path") {
			t.Fatalf("executable with %q: error = %v", character, err)
		}
	}
}

func TestSystemdPreviewPreservesForeignExecutablePaths(t *testing.T) {
	opts := InstallOptions{Backend: "systemd", Every: "1m", Executable: `C:\Program Files\crawlctl.exe`, Paths: Paths{ConfigPath: "/tmp/config.toml"}}
	if _, err := PlanInstall(opts); err != nil {
		t.Fatalf("portable plan: %v", err)
	}
	opts.DryRun = true
	if _, err := Install(opts); err != nil {
		t.Fatalf("portable preview: %v", err)
	}
}

func TestSystemdPlanEscapesControlCharacters(t *testing.T) {
	plan, err := PlanInstall(InstallOptions{
		Backend: "systemd", Every: "1m", Executable: "/tmp/bin/crawlctl",
		Paths: Paths{ConfigPath: "/tmp/tab\tline\nquote\"back\\slash/config.toml"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `"/tmp/tab\tline\nquote\"back\\slash/config.toml"`
	if !strings.Contains(plan.Content, want) {
		t.Fatalf("systemd command must escape control characters:\n%s", plan.Content)
	}
}

func TestSystemdInstallPlanAllowsLiteralGlobCharacters(t *testing.T) {
	plan, err := planInstall(InstallOptions{Backend: "systemd", Every: "1m", Executable: "/tmp/bin[*?]/crawlctl", Paths: Paths{ConfigPath: "/tmp/config.toml"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.Content, "bin[*?]/crawlctl") {
		t.Fatalf("literal executable was changed: %s", plan.Content)
	}
}

func TestWindowsPlanEnforcesMinuteRange(t *testing.T) {
	for _, tc := range []struct {
		every, modifier string
	}{
		{"1m", "1"},
		{"10m", "10"},
		{"1439m", "1439"},
		{"24h", ""},
		{"1441m", ""},
		{"100000m", ""},
	} {
		for _, installPreview := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/installPreview=%t", tc.every, installPreview), func(t *testing.T) {
				opts := InstallOptions{Backend: "windows", Every: tc.every, Executable: "crawlctl.exe", Paths: Paths{ConfigPath: "config.toml"}, DryRun: true}
				var plan InstallPlan
				var err error
				if installPreview {
					plan, err = Install(opts)
				} else {
					plan, err = PlanInstall(opts)
				}
				if tc.modifier == "" {
					if err == nil || !strings.Contains(err.Error(), "between 1m and 1439m") || len(plan.Command) != 0 {
						t.Fatalf("out-of-range plan = %+v, %v; want refusal without a command", plan, err)
					}
					return
				}
				if err != nil || !strings.Contains(strings.Join(plan.Command, " "), "/SC MINUTE /MO "+tc.modifier+" /TR ") {
					t.Fatalf("valid plan = %+v, %v; want minute modifier %s", plan, err, tc.modifier)
				}
			})
		}
	}
}

func TestLaunchdPlanPreservesPaths(t *testing.T) {
	for _, fragment := range []string{"&<>\"'", "\t\r\n", "\uFFFD", "\U0001F680", "\x00", "\v", "\x1f", "\uFFFE", "\uFFFF", "\xff"} {
		for _, field := range []string{"executable", "config", "logs"} {
			t.Run(fmt.Sprintf("%s/%x", field, fragment), func(t *testing.T) {
				opts := InstallOptions{Backend: "launchd", Executable: "/bin/crawlctl", Paths: Paths{ConfigPath: "/tmp/config.toml", LogDir: "/tmp/logs"}}
				switch field {
				case "executable":
					opts.Executable += fragment
				case "config":
					opts.Paths.ConfigPath += fragment
				case "logs":
					opts.Paths.LogDir += fragment
				}
				plan, err := PlanInstall(opts)
				switch fragment {
				case "\x00", "\v", "\x1f", "\uFFFE", "\uFFFF", "\xff":
					if err == nil || plan.Content != "" {
						t.Fatal("expected rejection of an unrepresentable plist path")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				var plist struct {
					Args    []string `xml:"dict>array>string"`
					Strings []string `xml:"dict>string"`
				}
				if err := xml.Unmarshal([]byte(plan.Content), &plist); err != nil {
					t.Fatal(err)
				}
				wantArgs := []string{opts.Executable, "--config", opts.Paths.ConfigPath, "run"}
				wantStrings := []string{"org.openclaw.crawlctl", filepath.Join(opts.Paths.LogDir, "crawlctl.launchd.out.log"), filepath.Join(opts.Paths.LogDir, "crawlctl.launchd.err.log")}
				if !slices.Equal(plist.Args, wantArgs) || !slices.Equal(plist.Strings, wantStrings) {
					t.Fatalf("decoded launchd paths = %q, %q; want %q, %q", plist.Args, plist.Strings, wantArgs, wantStrings)
				}
			})
		}
	}
}
