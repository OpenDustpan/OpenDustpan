package main_test

import (
	"errors"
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

	faults := func(result, log string) []string {
		return []string{database, "TOXIPROXY_URL=x", "FAKE_STATUS=0", "FAKE_REPORT=" + result, "FAKE_LOG=" + log}
	}

	const (
		crash = "a data race, a panic or a fatal error"
		// serverLog is the start of the server output, as testing.TB.Logf writes it.
		serverLog = "    binary.go:634: server binary output:\n"
	)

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
		{"load, harness fails", "load", []string{database, "FAKE_REPORT=exit"}, "the load harness failed"},
		{"load, no report", "load", []string{database, "FAKE_REPORT=none"}, "the load suite wrote no report"},
		{"load, bad report", "load", []string{database, "FAKE_REPORT=bad"}, "the adapter cannot read the load report"},
		{"load, no database", "load", nil, "set DUSTPAN_TEST_POSTGRES_URL"},
		{"load, bad units", "load", []string{database, "PERF_LOAD_UNITS=5; id"}, "PERF_LOAD_UNITS must be"},
		{"soak", "soak", soak("0", "PASS", ""), ""},
		{"soak, own rule fails", "soak", soak("2", "FAIL", "--- FAIL: TestSoak"), ""},
		{"soak, other failure", "soak", soak("2", "PASS", "found unexpected goroutines"), "not because of its own rule"},
		{"soak, race", "soak", soak("2", "FAIL", "WARNING: DATA RACE"), crash},
		{"soak, race in the summary", "soak", soak("2", "FAIL", "    testing.go:1712: race detected during execution of test"), crash},
		{"soak, panic of the test", "soak", soak("2", "FAIL", "panic: x"), crash},
		{"soak, panic of the server", "soak", soak("2", "FAIL", serverLog+"        panic: boom\n        \n        goroutine 1 [running]:"), crash},
		{"soak, fatal error of the server", "soak", soak("2", "FAIL", serverLog+"        fatal error: all goroutines are asleep"), crash},
		{"soak, recovered panic", "soak", soak("0", "PASS", serverLog+"        2026/01/02 15:04:05 http: panic serving 127.0.0.1:1: x"), crash},
		{"soak, recovered step panic", "soak", soak("0", "PASS", serverLog+`        {"level":"ERROR","msg":"durable operation step panicked"}`), crash},
		{"soak, the word panic in a log line", "soak", soak("0", "PASS", serverLog+`        {"msg":"no panic: x"}`), ""},
		{"soak, no report", "soak", soak("2", "", ""), "wrote no CSV"},
		{"soak, forged verdict", "soak", soak("0", "PASS <b>", ""), "has no verdict"},
		{"soak, no database", "soak", nil, "set DUSTPAN_TEST_POSTGRES_URL"},
		{"faults", "faults", faults("pass", ""), ""},
		{"faults, failed test", "faults", faults("fail", ""), ""},
		{"faults, race", "faults", faults("fail", `WARNING: DATA RACE\n`), crash},
		{"faults, panic of the server", "faults", faults("pass", `        panic: boom\n`), crash},
		{"faults, fatal error after a tab", "faults", faults("pass", `\tfatal error: x\n`), crash},
		{"faults, no server", "faults", []string{database, "TOXIPROXY_URL=x", "FAKE_STATUS=7"}, "does not answer"},
		{"faults, no URL", "faults", []string{database}, "set TOXIPROXY_URL"},
	} {
		out := filepath.Join(t.TempDir(), "with space")
		measurements := filepath.Join(out, tc.scope, "measurements.json")

		if err := os.MkdirAll(filepath.Dir(measurements), 0o700); err != nil {
			t.Fatal(err)
		}

		write(t, measurements, "old")
		seedReports(t, out)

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

// TestWrapperLoadS3 checks the arguments of the nightly run and refuses
// arbitrary arguments before the load harness starts.
func TestWrapperLoadS3(t *testing.T) {
	t.Parallel()

	c := newCommand(t)
	const script = "../../perf/run-load.sh"

	out := "PERF_OUT=" + t.TempDir()
	database := "DUSTPAN_TEST_POSTGRES_URL=x"
	cmd := exec.CommandContext(t.Context(), script, "--s3")
	got := c.exec(t, "", cmd, database, out, "PERF_LOAD_UNITS=50", "FAKE_REPORT=s3",
		"DUSTPAN_TEST_S3_ENDPOINT=x", "DUSTPAN_TEST_S3_BUCKET=x",
		"DUSTPAN_TEST_S3_ACCESS_KEY=x", "DUSTPAN_TEST_S3_SECRET_KEY=x")
	if got.status != 0 {
		t.Errorf("load on S3: exit %d: %s", got.status, got.stderr)
	}

	got = c.exec(t, "", exec.CommandContext(t.Context(), script, "--s3"), database, out)
	if got.status == 0 || !strings.Contains(got.stderr, "set DUSTPAN_TEST_S3_ENDPOINT") {
		t.Errorf("missing S3 settings: exit %d: %s", got.status, got.stderr)
	}

	got = c.exec(t, "", exec.CommandContext(t.Context(), script, "--s3", "-s3-probe=false"), database, out)
	if got.status == 0 || !strings.Contains(got.stderr, "usage:") {
		t.Errorf("extra flag: exit %d: %s", got.status, got.stderr)
	}
}

// seedReports writes valid reports of an earlier run. A wrapper that keeps them
// gives old figures when its suite writes none.
func seedReports(t *testing.T, out string) {
	t.Helper()

	reports := filepath.Join(out, "soak", "reports")
	if err := errors.Join(os.MkdirAll(reports, 0o700), os.MkdirAll(filepath.Join(out, "load"), 0o700)); err != nil {
		t.Fatal(err)
	}

	fixtures := os.DirFS("../../perf/compare/testdata")
	for name, path := range map[string]string{
		"soak.csv":  filepath.Join(reports, "soak-postgres-20250102-150405.csv"),
		"load.json": filepath.Join(out, "load", "load-report.json"),
	} {
		data, err := fs.ReadFile(fixtures, name)
		if err != nil {
			t.Fatal(err)
		}

		write(t, path, string(data))
	}

	write(t, filepath.Join(reports, "soak-postgres-20250102-150405.md"), "Overall: FAIL\n")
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
