// Command perfcompare checks the measurements of the nightly performance job
// against perf/budgets.json and keeps one regression issue for each
// measurement that is over its budget.
//
//	perfcompare extract-load   <load-report.json   >measurements.json
//	perfcompare extract-soak   <soak.csv           >measurements.json
//	perfcompare extract-faults <go-test-json       >measurements.json
//	perfcompare check -budgets perf/budgets.json -run-id ID [-issues] measurements.json...
//
// The check command writes the summary of the run to standard output. With
// -issues it also opens, updates and closes issues through the gh command,
// which gets its access from GH_TOKEN.
//
// The exit status is 0 when no measurement is over its budget, and 1 when at
// least one is, after the issue calls. It is 2 for each other failure: an input
// that is not valid, a run with no measurement, or a failed gh call. The error
// of a failed gh call names the number of breaches.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"opendustpan.org/opendustpan/perf/compare"
)

// Exit statuses. The workflow reads them to tell a regression from a failure.
const (
	statusOverBudget = 1
	statusFailed     = 2
)

var (
	errUsage      = errors.New("use one of: extract-load, extract-soak, extract-faults, check")
	errCheckFlags = errors.New("check needs -run-id and at least one measurements file")
	errRunID      = errors.New("the run id must hold only letters, digits, dots, hyphens and underscores")
	errOverBudget = errors.New("over budget")
	errFullPage   = errors.New("the issue list is full, so an issue may be missing")
)

// runIDRE is the allowlist for a run id. The id goes into issues and into a
// command that a person copies.
var runIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)

	stop()

	if err == nil {
		return
	}

	fmt.Fprintln(os.Stderr, "perfcompare:", err)

	if errors.Is(err, errOverBudget) {
		os.Exit(statusOverBudget)
	}

	os.Exit(statusFailed)
}

func run(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}

	switch args[0] {
	case "extract-load":
		return extract(compare.ExtractLoad, in, out)
	case "extract-soak":
		return extract(compare.ExtractSoak, in, out)
	case "extract-faults":
		return extract(compare.ExtractFaults, in, out)
	case "check":
		return check(ctx, args[1:], out, errOut)
	default:
		return fmt.Errorf("unknown command %q: %w", args[0], errUsage)
	}
}

// extract writes the measurements of one report as JSON.
func extract(adapter func(io.Reader) ([]compare.Measurement, error), in io.Reader, out io.Writer) error {
	ms, err := adapter(in)
	if err != nil {
		return err
	}

	data, err := json.MarshalIndent(ms, "", "  ")
	if err != nil {
		return fmt.Errorf("encode measurements: %w", err)
	}

	if _, err := out.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("write measurements: %w", err)
	}

	return nil
}

// parseFile opens one input file and gives it to parse. The path comes from the
// command line; parse checks the content.
func parseFile[T any](path string, parse func(io.Reader) (T, error)) (T, error) {
	var zero T

	data, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	if err != nil {
		return zero, fmt.Errorf("read input %s: %w", path, err)
	}

	parsed, err := parse(bytes.NewReader(data))
	if err != nil {
		return zero, fmt.Errorf("%s: %w", path, err)
	}

	return parsed, nil
}

func check(ctx context.Context, args []string, out, errOut io.Writer) error {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	flags.SetOutput(errOut)

	budgetsPath := flags.String("budgets", "perf/budgets.json", "read the budgets from `path`")
	runID := flags.String("run-id", "", "the `id` of the workflow run")
	withIssues := flags.Bool("issues", false, "open, update and close issues through gh")

	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	if *runID == "" || flags.NArg() == 0 {
		return errCheckFlags
	}

	if !runIDRE.MatchString(*runID) {
		return errRunID
	}

	res, total, err := evaluate(*budgetsPath, flags.Args())
	if err != nil {
		return err
	}

	if err := writeSummary(out, errOut, res, total, *runID); err != nil {
		return err
	}

	if *withIssues {
		if err := compare.Sync(ctx, ghIssues{}, res, *runID); err != nil {
			return fmt.Errorf("%d of %d measurements are over budget, and the issues are not complete: %w",
				len(res.Breaches), total, err)
		}
	}

	if len(res.Breaches) > 0 {
		return fmt.Errorf("%d of %d measurements %w. Show the run with: gh run view %s",
			len(res.Breaches), total, errOverBudget, *runID)
	}

	return nil
}

// evaluate reads the input files and compares them. It also answers the number
// of measurements.
func evaluate(budgetsPath string, paths []string) (compare.Result, int, error) {
	budgets, err := parseFile(budgetsPath, compare.ParseBudgets)
	if err != nil {
		return compare.Result{}, 0, err
	}

	var all []compare.Measurement

	for _, path := range paths {
		ms, parseErr := parseFile(path, compare.ParseMeasurements)
		if parseErr != nil {
			return compare.Result{}, 0, parseErr
		}

		all = append(all, ms...)
	}

	res, err := compare.Evaluate(budgets, all)
	if err != nil {
		return compare.Result{}, 0, fmt.Errorf("compare: %w", err)
	}

	return res, len(all), nil
}

// writeSummary writes the Markdown summary to out and one warning for each
// stale budget to errOut.
func writeSummary(out, errOut io.Writer, res compare.Result, total int, runID string) error {
	var warnings strings.Builder
	for _, name := range res.Stale {
		fmt.Fprintf(&warnings, "warning: the run gave no measurement for budget %s\n", name)
	}

	if _, err := io.WriteString(errOut, warnings.String()); err != nil {
		return fmt.Errorf("write warnings: %w", err)
	}

	summary := fmt.Sprintf("%d measurements, %d with a budget, %d record-only.\n\n%s",
		total, total-len(res.RecordOnly), len(res.RecordOnly), compare.Table(res, runID))
	if _, err := io.WriteString(out, summary); err != nil {
		return fmt.Errorf("write summary: %w", err)
	}

	return nil
}

// ghIssues is the issue tracker port on the gh command.
type ghIssues struct{}

// gh runs one gh issue command with an argument list, never through a shell. A
// body goes to standard input.
func gh(ctx context.Context, stdin, verb string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext( //nolint:gosec // The program name is fixed, and there is no shell.
		ctx, "gh", append([]string{"issue", verb}, args...)...,
	)
	cmd.Stdin = strings.NewReader(stdin)

	out, err := cmd.Output()
	if err != nil {
		// The quotes keep a line of the answer from being read as a line of the log.
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			return nil, fmt.Errorf("gh issue %s: %w: %q", verb, err, exit.Stderr)
		}

		return nil, fmt.Errorf("gh issue %s: %w", verb, err)
	}

	return out, nil
}

// pageLimit is the largest number of issues that Find reads.
const pageLimit = 100

// Find runs the text search of the tracker over the issues that the workflow
// token opened. It also returns near matches. A full page is an error: the
// issue may be on the next one, and a second issue for it would be wrong.
func (ghIssues) Find(ctx context.Context, title string) ([]compare.Issue, error) {
	out, err := gh(ctx, "", "list", "--state", "open", "--app", "github-actions",
		"--search", `"`+title+`" in:title`, "--json", "number,title,author", "--limit", strconv.Itoa(pageLimit))
	if err != nil {
		return nil, err
	}

	var issues []compare.Issue
	if err := json.Unmarshal(out, &issues); err != nil {
		return nil, fmt.Errorf("decode gh issue list: %w", err)
	}

	if len(issues) >= pageLimit {
		return nil, errFullPage
	}

	return issues, nil
}

func (ghIssues) Open(ctx context.Context, title, body string) error {
	_, err := gh(ctx, body, "create", "--title", title, "--body-file", "-")

	return err
}

func (ghIssues) Comment(ctx context.Context, number int, body string) error {
	_, err := gh(ctx, body, "comment", strconv.Itoa(number), "--body-file", "-")

	return err
}

// Close adds the comment first, because gh issue close reads no comment from
// standard input.
func (g ghIssues) Close(ctx context.Context, number int, body string) error {
	if err := g.Comment(ctx, number, body); err != nil {
		return err
	}

	_, err := gh(ctx, "", "close", strconv.Itoa(number))

	return err
}
