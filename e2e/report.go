//go:build e2e

package e2e

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	reportDirEnv   = "E2E_REPORT_DIR"
	defaultReports = "report"
	summaryFile    = "summary.md"
	fullFile       = "full.md"
	reportExt      = ".json"
	// GitHub accepts at most 1024 KiB in a job summary.
	summaryLimit = 900 * 1024
	// maxFailureLines bounds how many failure lines summary.md keeps per run.
	maxFailureLines = 40
)

// ReportChecksEnv names the variable that selects where the report checks
// run: the summary, the route coverage and the CLI contracts. Each check
// reads the reports of all runs, so it must run after all tests that write a
// report.
const ReportChecksEnv = "E2E_REPORT_CHECKS"

// The values of ReportChecksEnv.
const (
	// ReportChecksAtEnd (the variable is empty) runs the checks when TestCLIs
	// ends, in the same go test run.
	ReportChecksAtEnd = ""
	// ReportChecksLater runs no check. A shard of the suite sets it: the
	// other shards write reports too, so the checks run after all shards.
	ReportChecksLater = "later"
	// ReportChecksOnly runs the checks in TestReportChecks, on the reports
	// that are in the report directory already.
	ReportChecksOnly = "only"
)

// errReportChecks is the error of a value of ReportChecksEnv that is not
// known.
var errReportChecks = errors.New("unknown value")

// ReportChecks returns the value of ReportChecksEnv. A value that is not
// known is an error, so that a typing error does not skip the checks.
func ReportChecks() (string, error) {
	return ParseReportChecks(os.Getenv(ReportChecksEnv))
}

// ParseReportChecks returns mode when it is a value of ReportChecksEnv, and
// an error when it is not.
func ParseReportChecks(mode string) (string, error) {
	switch mode {
	case ReportChecksAtEnd, ReportChecksLater, ReportChecksOnly:
		return mode, nil
	default:
		return "", fmt.Errorf("%s=%q: %w, want %q, %q or empty",
			ReportChecksEnv, mode, errReportChecks, ReportChecksLater, ReportChecksOnly)
	}
}

// Run is everything recorded for one CLI version on one store.
type Run struct {
	Tool           string       `json:"tool"`
	Label          string       `json:"label"`
	Store          Store        `json:"store"`
	Blobs          string       `json:"blobs"`
	Version        string       `json:"version"`
	ChecksumSource string       `json:"checksumSource"`
	Steps          []StepResult `json:"steps"`
	Requests       []Entry      `json:"requests"`
	// Skipped lists the scenarios that did not run in this mode, each with the
	// contract lines it would have produced.
	Skipped []SkippedScenario `json:"skipped,omitempty"`
}

// Gap is one contract line that a skipped scenario would have produced: a
// status of a route.
type Gap struct {
	Route  string `json:"route"`
	Status int    `json:"status"`
}

// Line returns the text that Contract.Missing gives when the status is gone.
func (g Gap) Line() string {
	return g.Route + ": " + fmt.Sprintf(statusGoneFormat, g.Status)
}

// SkippedScenario records a scenario that did not run in this mode, why, and
// the contract lines that only it produces.
type SkippedScenario struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
	Gaps   []Gap  `json:"gaps,omitempty"`
}

// ReportDir returns where reports are written.
func ReportDir() string {
	if dir := os.Getenv(reportDirEnv); dir != "" {
		return dir
	}

	return defaultReports
}

// NewRun collects the results of a finished scenario run.
func NewRun(env *Env) Run {
	cli := env.Install()

	return Run{
		Tool:           cli.Tool,
		Label:          cli.Label,
		Store:          env.Store(),
		Blobs:          env.BlobName(),
		Version:        cli.Version,
		ChecksumSource: cli.ChecksumSource,
		Steps:          env.Steps(),
		Requests:       env.Recorder.Entries(),
		Skipped:        env.Skipped(),
	}
}

// NotRun is the report of a version and store whose scenario could not run:
// the CLI did not install, the store is not configured, or the platform does
// not support it (skipped). It names the selected blob store, so a skipped S3
// run still shows what was selected.
func NotRun(tool, label string, store Store, reason string, skipped bool) Run {
	blobs, err := BlobStoreName()
	if err != nil {
		blobs = ""
	}

	return Run{
		Tool:           tool,
		Label:          label,
		Store:          store,
		Blobs:          blobs,
		Version:        "",
		ChecksumSource: "",
		Steps: []StepResult{{
			Name:     "install",
			Command:  tool + " " + label,
			Failure:  reason,
			Stderr:   "",
			ExitCode: 0,
			Passed:   false,
			Skipped:  skipped,
		}},
		Requests: nil,
		Skipped:  nil,
	}
}

// WriteRun saves run as <dir>/<tool>-<label>-<store>-v<version>.json, with
// -<blobs> before the version when the run used no directory store. The label
// is part of the name so that "latest" and the same version pinned do not
// overwrite each other, and the store is part of it so runs on SQLite and
// PostgreSQL do not overwrite each other.
func WriteRun(dir string, run Run) error {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("create report dir: %w", err)
	}

	data, err := json.MarshalIndent(run, "", "  ")
	if err != nil {
		return fmt.Errorf("encode report: %w", err)
	}

	base := run.Tool + "-" + strings.ReplaceAll(run.Label, "/", "_") + "-" + string(run.Store)
	if run.Blobs != "" && run.Blobs != blobFS {
		base += "-" + run.Blobs
	}

	name := filepath.Join(dir, base+"-v"+run.Version+reportExt)
	if err := writeFileAtomic(name, append(data, '\n')); err != nil {
		return fmt.Errorf("write report: %w", err)
	}

	return nil
}

// writeFileAtomic writes data to a temporary file in the directory of name and
// renames it to name. A reader, or a second writer of the same name, sees a
// whole file and never a part of one. The temporary name does not end in
// reportExt, so WriteSummary never reads it.
func writeFileAtomic(name string, data []byte) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(name), ".report-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary file: %w", err)
	}

	defer func() {
		if err != nil {
			ignoreErr(func() error { return os.Remove(tmp.Name()) })
		}
	}()

	if _, err = tmp.Write(data); err != nil {
		ignoreErr(tmp.Close)

		return fmt.Errorf("write temporary file: %w", err)
	}

	if err = tmp.Chmod(fileMode); err != nil {
		ignoreErr(tmp.Close)

		return fmt.Errorf("set mode: %w", err)
	}

	if err = tmp.Close(); err != nil {
		return fmt.Errorf("close temporary file: %w", err)
	}

	if err = os.Rename(tmp.Name(), name); err != nil {
		return fmt.Errorf("rename report: %w", err)
	}

	return nil
}

// ClearReports removes reports from earlier runs so the summary is not stale.
func ClearReports(dir string) error {
	old, err := filepath.Glob(filepath.Join(dir, "*"+reportExt))
	if err != nil {
		return fmt.Errorf("list old reports: %w", err)
	}

	for _, name := range append(old, filepath.Join(dir, summaryFile), filepath.Join(dir, fullFile)) {
		if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove old report: %w", err)
		}
	}

	return nil
}

// WriteSummary reads every run in dir and writes full.md with the full
// report and summary.md with the short report. It returns nothing when dir
// has no runs.
func WriteSummary(dir string) error {
	names, err := filepath.Glob(filepath.Join(dir, "*"+reportExt))
	if err != nil {
		return fmt.Errorf("list reports: %w", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open report dir: %w", err)
	}

	defer ignoreErr(root.Close)

	runs := make([]Run, 0, len(names))

	for _, name := range names {
		data, err := root.ReadFile(filepath.Base(name))
		if err != nil {
			return fmt.Errorf("read report: %w", err)
		}

		var run Run
		if err := json.Unmarshal(data, &run); err != nil {
			return fmt.Errorf("decode %s: %w", name, err)
		}

		runs = append(runs, run)
	}

	if len(runs) == 0 {
		return nil
	}

	slices.SortFunc(runs, func(a, b Run) int {
		return cmp.Or(
			cmp.Compare(a.Tool, b.Tool),
			cmp.Compare(a.Store, b.Store),
			slices.Compare(semver(b.Version), semver(a.Version)),
		)
	})

	if err := os.WriteFile(filepath.Join(dir, fullFile), []byte(render(runs)), fileMode); err != nil {
		return fmt.Errorf("write full report: %w", err)
	}

	short := renderSummary(runs)
	if len(short) >= summaryLimit {
		short = cutSummary(short)
	}

	if err := os.WriteFile(filepath.Join(dir, summaryFile), []byte(short), fileMode); err != nil {
		return fmt.Errorf("write summary: %w", err)
	}

	return nil
}

// cutSummary cuts short to strictly below the limit on a line boundary and
// ends it with a line that names full.md. It reserves room for the notice
// before cutting.
func cutSummary(short string) string {
	note := "\nTruncated to 900 KiB, see full.md for the full report.\n"
	keep := summaryLimit - len(note) - 1
	if keep <= 0 {
		return note
	}

	cut := short[:min(keep, len(short))]
	if i := strings.LastIndexByte(cut, '\n'); i >= 0 {
		cut = cut[:i+1]
	}

	return cut + note
}

func render(runs []Run) string {
	var b strings.Builder

	b.WriteString("# End-to-end report\n")

	for _, tool := range []string{ToolPulumi, ToolTofu} {
		var mine []Run

		for i := range runs {
			if runs[i].Tool == tool {
				mine = append(mine, runs[i])
			}
		}

		if len(mine) > 0 {
			fmt.Fprintf(&b, "\n# %s\n\n", toolTitle(tool))
			renderTool(&b, mine)
		}
	}

	return b.String()
}

func renderSummary(runs []Run) string {
	var b strings.Builder

	b.WriteString("# End-to-end report\n")

	// Tables first, then failures, so a cut keeps every table.
	for _, tool := range []string{ToolPulumi, ToolTofu} {
		mine := runsForTool(runs, tool)
		if len(mine) > 0 {
			fmt.Fprintf(&b, "\n# %s\n\n", toolTitle(tool))
			renderSteps(&b, mine)
			renderMatrix(&b, mine)
		}
	}

	for _, tool := range []string{ToolPulumi, ToolTofu} {
		mine := runsForTool(runs, tool)
		for i := range mine {
			fmt.Fprintf(&b, "\n## Failures: %s\n\n", versionTitle(mine[i]))
			b.WriteString(truncateFailures(failures(mine[i])))
		}

		for i := range mine {
			fmt.Fprintf(
				&b,
				"\n## Request log: %s\n\nSee full.md for the request log.\n",
				versionTitle(mine[i]),
			)
		}
	}

	return b.String()
}

func runsForTool(runs []Run, tool string) []Run {
	var mine []Run

	for i := range runs {
		if runs[i].Tool == tool {
			mine = append(mine, runs[i])
		}
	}

	return mine
}

// truncateFailures keeps the first maxFailureLines lines of text and ends it
// with a line that says how many lines were cut and names full.md. When the
// cut falls inside a fenced block, it closes the fence before the notice.
func truncateFailures(text string) string {
	trimmed := strings.TrimSuffix(text, "\n")
	lines := strings.Split(trimmed, "\n")
	if len(lines) <= maxFailureLines {
		return text
	}

	kept := strings.Join(lines[:maxFailureLines], "\n") + "\n"
	if strings.Count(kept, "```")%2 == 1 {
		kept += "  ```\n"
	}

	return fmt.Sprintf("%sCut %d lines, see full.md.\n", kept, len(lines)-maxFailureLines)
}

func toolTitle(tool string) string {
	if tool == ToolTofu {
		return "OpenTofu"
	}

	return "Pulumi CLI"
}

func renderTool(b *strings.Builder, runs []Run) {
	renderSteps(b, runs)
	renderMatrix(b, runs)

	for i := range runs {
		fmt.Fprintf(b, "\n## Failures: %s\n\n", versionTitle(runs[i]))
		b.WriteString(failures(runs[i]))
	}

	for i := range runs {
		fmt.Fprintf(
			b,
			"\n## Request log: %s\n\n| # | Step | Request | Status | Accept |\n|---|---|---|---|---|\n",
			versionTitle(runs[i]),
		)

		for j := range runs[i].Requests {
			e := &runs[i].Requests[j]
			target := e.Path
			if e.Query != "" {
				target += "?" + e.Query
			}

			fmt.Fprintf(b, "| %d | %s | `%s %s` | %d | `%s` |\n", e.Seq, e.Step, e.Method, target, e.Status, e.Accept)
		}
	}
}

func renderSteps(b *strings.Builder, runs []Run) {
	b.WriteString("## Steps\n\n| Step |")

	for i := range runs {
		fmt.Fprintf(b, " %s |", versionTitle(runs[i]))
	}

	b.WriteString("\n|---|" + strings.Repeat("---|", len(runs)) + "\n")

	for _, name := range stepNames(runs) {
		fmt.Fprintf(b, "| `%s` |", name)

		for i := range runs {
			fmt.Fprintf(b, " %s |", stepCell(runs[i], name))
		}

		b.WriteString("\n")
	}
}

func renderMatrix(b *strings.Builder, runs []Run) {
	b.WriteString("\n## Requests the CLI made\n\n")
	b.WriteString("Cells list the status codes returned. " +
		"4xx and 5xx mean the server does not yet do what the CLI expects.\n\n")
	b.WriteString("| Request |")

	for i := range runs {
		fmt.Fprintf(b, " %s |", versionTitle(runs[i]))
	}

	b.WriteString("\n|---|" + strings.Repeat("---|", len(runs)) + "\n")

	for _, key := range requestKeys(runs) {
		fmt.Fprintf(b, "| `%s` |", key)

		for i := range runs {
			fmt.Fprintf(b, " %s |", statusCell(runs[i], key))
		}

		b.WriteString("\n")
	}
}

func versionTitle(r Run) string {
	var base string

	switch {
	case r.Version == "":
		base = r.Label + " (not run)"
	case r.Label == Latest:
		base = "v" + r.Version + " (latest)"
	default:
		base = "v" + r.Version
	}

	if r.Store == "" {
		return base
	}

	base += " on " + string(r.Store)

	if r.Blobs != "" && r.Blobs != blobFS {
		base += " with " + r.Blobs
	}

	return base
}

func stepNames(runs []Run) []string {
	var names []string

	for i := range runs {
		for _, s := range runs[i].Steps {
			if !slices.Contains(names, s.Name) {
				names = append(names, s.Name)
			}
		}
	}

	return names
}

func stepCell(r Run, name string) string {
	for _, s := range r.Steps {
		if s.Name == name {
			switch {
			case s.Passed:
				return "pass"
			case s.Skipped:
				return "skipped"
			default:
				return "**FAIL**"
			}
		}
	}

	return "–"
}

func requestKey(e *Entry) string {
	return e.Method + " " + e.Path
}

func requestKeys(runs []Run) []string {
	var keys []string

	for i := range runs {
		for j := range runs[i].Requests {
			if k := requestKey(&runs[i].Requests[j]); !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}

	return keys
}

func statusCell(r Run, key string) string {
	var statuses []int

	for i := range r.Requests {
		if e := &r.Requests[i]; requestKey(e) == key && !slices.Contains(statuses, e.Status) {
			statuses = append(statuses, e.Status)
		}
	}

	if len(statuses) == 0 {
		return "–"
	}

	slices.Sort(statuses)

	parts := make([]string, len(statuses))
	for i, s := range statuses {
		parts[i] = strconv.Itoa(s)
	}

	return strings.Join(parts, ", ")
}

func failures(r Run) string {
	var b strings.Builder

	for _, s := range r.Steps {
		if s.Passed || s.Skipped {
			continue
		}

		fmt.Fprintf(&b, "- `%s`: %s", s.Command, s.Failure)

		if s.Stderr != "" {
			fmt.Fprintf(&b, "\n  ```\n  %s\n  ```", strings.ReplaceAll(strings.TrimSpace(s.Stderr), "\n", "\n  "))
		}

		b.WriteString("\n")
	}

	if b.Len() == 0 {
		return "None.\n"
	}

	return b.String()
}
