package main_test

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestWrappers runs the scripts of perf/ with fake go, make and curl commands.
// Each run starts with the measurements of an earlier run in place.
func TestWrappers(t *testing.T) {
	t.Parallel()

	c := newCommand(t)
	database := "DUSTPAN_TEST_POSTGRES_URL=x"
	soak := func(status, verdict, log string) []string {
		return []string{database, "FAKE_STATUS=" + status, "FAKE_VERDICT=" + verdict, "FAKE_LOG=" + log}
	}

	// Each script changes to the root of the repository.
	wrappers := map[string]func() *exec.Cmd{
		"load":   func() *exec.Cmd { return exec.CommandContext(t.Context(), "../../perf/run-load.sh") },
		"soak":   func() *exec.Cmd { return exec.CommandContext(t.Context(), "../../perf/run-soak.sh") },
		"faults": func() *exec.Cmd { return exec.CommandContext(t.Context(), "../../perf/run-toxiproxy.sh") },
	}

	for _, tc := range []struct {
		name, scope string
		env         []string
		// failure is a part of the message. Empty means that the run passes.
		failure string
	}{
		{"load", "load", []string{database}, ""},
		{"load with units", "load", []string{database, "PERF_LOAD_UNITS=50"}, ""},
		{"load, harness fails", "load", []string{database, "FAKE_LOAD_FAILS=1"}, "the load harness failed"},
		{"load, no database", "load", nil, "set DUSTPAN_TEST_POSTGRES_URL"},
		{"load, bad units", "load", []string{database, "PERF_LOAD_UNITS=5; id"}, "PERF_LOAD_UNITS must be"},
		{"soak", "soak", soak("0", "PASS", ""), ""},
		{"soak, own rule fails", "soak", soak("2", "FAIL", "--- FAIL: TestSoak"), ""},
		{"soak, other failure", "soak", soak("2", "PASS", "found unexpected goroutines"), "not because of its own rule"},
		{"soak, race and own rule", "soak", soak("2", "FAIL", "WARNING: DATA RACE"), "a data race or a panic"},
		{"soak, panic and own rule", "soak", soak("2", "FAIL", "panic: x"), "a data race or a panic"},
		{"soak, no report", "soak", soak("2", "", ""), "wrote no CSV"},
		{"soak, forged verdict", "soak", soak("0", "PASS <b>", ""), "has no verdict"},
		{"soak, no database", "soak", nil, "set DUSTPAN_TEST_POSTGRES_URL"},
		{"faults", "faults", []string{database, "TOXIPROXY_URL=x", "FAKE_STATUS=0"}, ""},
		{"faults, no server", "faults", []string{database, "TOXIPROXY_URL=x", "FAKE_STATUS=7"}, "does not answer"},
		{"faults, no URL", "faults", []string{database}, "set TOXIPROXY_URL"},
	} {
		out := filepath.Join(t.TempDir(), "with space")
		measurements := filepath.Join(out, tc.scope, "measurements.json")

		if err := os.MkdirAll(filepath.Dir(measurements), 0o700); err != nil {
			t.Fatal(err)
		}

		write(t, measurements, "old")

		got := c.exec(t, "", wrappers[tc.scope](), append(tc.env, "PERF_OUT="+out)...)
		if (got.status == 0) != (tc.failure == "") || !strings.Contains(got.stderr, tc.failure) {
			t.Errorf("%s: exit %d, want the failure %q\n%s", tc.name, got.status, tc.failure, got.stderr)
		}

		data, err := fs.ReadFile(os.DirFS(filepath.Dir(measurements)), filepath.Base(measurements))
		if tc.failure == "" && !strings.Contains(string(data), `"scope": "`+tc.scope+`"`) {
			t.Errorf("%s: measurements = %q, %v", tc.name, data, err)
		}

		if tc.failure != "" && !os.IsNotExist(err) {
			t.Errorf("%s: the measurements of the earlier run are still there: %v", tc.name, err)
		}
	}
}

// A directory that the wrapper cannot prepare stops it before the suite.
func TestWrapperOutputDirectory(t *testing.T) {
	t.Parallel()

	c := newCommand(t)
	file := write(t, filepath.Join(c.work, "file"), "")

	got := c.exec(t, "", exec.CommandContext(t.Context(), "../../perf/run-load.sh"),
		"DUSTPAN_TEST_POSTGRES_URL=x", "PERF_OUT="+file)
	if got.status == 0 || !strings.Contains(got.stderr, "perf: cannot prepare") {
		t.Errorf("exit %d: %s", got.status, got.stderr)
	}
}

// The real make gives a report directory with a space to the test as one value.
func TestMakeSoakQuotesTheDirectory(t *testing.T) {
	t.Parallel()

	c := newCommand(t)
	dir := filepath.Join(c.work, "with space")

	got := c.exec(
		t,
		"",
		exec.CommandContext(t.Context(), "/usr/bin/make", "-C", "../..", "soak"),
		"SOAK_REPORT_DIR="+dir,
	)

	// The fake go writes the variable that it got to this file.
	log, err := os.ReadFile(filepath.Join(c.work, "log"))
	if err != nil {
		t.Fatal(err)
	}

	if got.status != 0 || string(log) != dir {
		t.Errorf("exit %d, SOAK_REPORT_DIR = %q, want %q\n%s", got.status, log, dir, got.stderr)
	}
}
