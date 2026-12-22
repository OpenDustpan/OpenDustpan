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
// -issues it also opens, updates and closes issues through the REST API of
// GitHub, with the token in GITHUB_TOKEN and the repository in GITHUB_REPOSITORY.
//
// The exit status is 0 when no measurement is over its budget, and 1 when at
// least one is, after the issue calls. It is 2 for each other failure: an input
// that is not valid, a run with no measurement, or a failed GitHub call. The error
// of a failed GitHub call names the number of breaches.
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
	"os/signal"
	"path/filepath"
	"regexp"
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
)

// runIDRE is the allowlist for a run id. The id goes into issues and into a
// command that a person copies.
var runIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	app := command{in: os.Stdin, out: os.Stdout, errOut: os.Stderr, issues: githubFromEnvironment}
	err := app.run(ctx, os.Args[1:])

	stop()

	if err == nil {
		return
	}

	fmt.Fprintln(os.Stderr, "perfcompare:", err)
	os.Exit(exitStatus(err))
}

// exitStatus answers the exit status for an error of run.
func exitStatus(err error) int {
	if errors.Is(err, errOverBudget) {
		return statusOverBudget
	}

	return statusFailed
}

// command is perfcompare with its streams.
type command struct {
	in          io.Reader
	out, errOut io.Writer
	// issues makes the client of the issue tracker. Only a run with -issues
	// calls it.
	issues func() (*github, error)
}

func (c command) run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage
	}

	switch args[0] {
	case "extract-load":
		return extract(compare.ExtractLoad, c.in, c.out)
	case "extract-soak":
		return extract(compare.ExtractSoak, c.in, c.out)
	case "extract-faults":
		return extract(compare.ExtractFaults, c.in, c.out)
	case "check":
		return c.check(ctx, args[1:])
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

func (c command) check(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	flags.SetOutput(c.errOut)

	budgetsPath := flags.String("budgets", "perf/budgets.json", "read the budgets from `path`")
	runID := flags.String("run-id", "", "the `id` of the workflow run")
	withIssues := flags.Bool("issues", false, "open, update and close issues on GitHub")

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

	if err := writeSummary(c.out, c.errOut, res, total, *runID); err != nil {
		return err
	}

	if *withIssues {
		if err := c.sync(ctx, res, *runID); err != nil {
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

func (c command) sync(ctx context.Context, res compare.Result, runID string) error {
	client, err := c.issues()
	if err != nil {
		return err
	}
	defer client.client.CloseIdleConnections()

	if err := compare.Sync(ctx, client, res, runID); err != nil {
		return fmt.Errorf("sync issues: %w", err)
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
