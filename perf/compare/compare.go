// Package compare checks the measurements of the nightly performance job
// against the budgets kept in the repository, and keeps one issue open for each
// measurement that is over its budget.
//
// Every input is untrusted: the budgets file, the measurements, the reports of
// the suites and the list of open issues. The package rejects an input that is
// not valid and never changes it to make it valid.
package compare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// maxInput is the size limit of each input file.
const maxInput = 16 << 20

// ErrNoMeasurement means that a run produced no measurement. The job fails and
// no regression issue is filed.
var ErrNoMeasurement = errors.New("no measurement")

// Errors for an input that is not valid.
var (
	// ErrInvalidName means that a measurement or budget name is not on the allowlist.
	ErrInvalidName = errors.New("name is not valid")
	// ErrInvalidLabel means that a unit or a scope is not one that the adapters use.
	ErrInvalidLabel = errors.New("unit or scope is not valid")
	// ErrInvalidFigure means that a figure is not finite, or is negative where
	// the unit does not allow it.
	ErrInvalidFigure = errors.New("figure is negative or not finite")
	// ErrMissingField means that a report, a budget or a measurement lacks a
	// field that it must have.
	ErrMissingField = errors.New("field is missing")
	// ErrIssueAuthor means that the tracker gave an issue of another author.
	ErrIssueAuthor = errors.New("another author opened the issue")
	// ErrDuplicate means that a name or a JSON key appears twice.
	ErrDuplicate = errors.New("name appears twice")
	// ErrTrailingData means that a JSON input holds data after its value.
	ErrTrailingData = errors.New("data after the JSON value")
	// ErrTooLarge means that an input is over the size limit.
	ErrTooLarge = errors.New("input is over the size limit")
	// ErrUnitMismatch means that a budget names another unit or another scope
	// than its measurement.
	ErrUnitMismatch = errors.New("unit or scope of the budget differs from the measurement")
)

// IssuePrefix starts the exact title of each regression issue.
const IssuePrefix = "[nightly-perf] "

// Scopes. A scope is the suite that made the measurement.
const (
	scopeLoad   = "load"
	scopeSoak   = "soak"
	scopeFaults = "faults"
)

// Units.
const (
	unitMs             = "ms"
	unitBytes          = "bytes"
	unitPerMinute      = "per-minute"
	unitBytesPerMinute = "bytes-per-minute"
	unitRatio          = "ratio"
	unitSeconds        = "s"
	unitTests          = "tests"
)

// nameRE is the allowlist for a measurement name. A name goes into an issue
// title and a command argument, so it holds no space, no control character and
// no shell character.
var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Stats are the figures of one entry. Each figure is optional: a source sets
// only what it has, and a budget sets only what it limits.
type Stats struct {
	P50   *float64 `json:"p50,omitempty"`
	P95   *float64 `json:"p95,omitempty"`
	Max   *float64 `json:"max,omitempty"`
	Unit  string   `json:"unit"`
	Scope string   `json:"scope"`
}

// Budgets maps a measurement name to its upper limits.
type Budgets map[string]Stats

// Measurement is the figures that a suite gave for one name.
type Measurement struct {
	Name  string   `json:"name"`
	Unit  string   `json:"unit"`
	Scope string   `json:"scope"`
	P50   *float64 `json:"p50,omitempty"`
	P95   *float64 `json:"p95,omitempty"`
	Max   *float64 `json:"max,omitempty"`
}

// stats answers the figures of m without its name.
func (m Measurement) stats() Stats {
	return Stats{P50: m.P50, P95: m.P95, Max: m.Max, Unit: m.Unit, Scope: m.Scope}
}

// field is one optional figure with its name in the JSON files.
type field struct {
	name  string
	value *float64
}

// fields answers the three figures of s in a fixed order.
func (s Stats) fields() []field {
	return []field{{name: "p50", value: s.P50}, {name: "p95", value: s.P95}, {name: "max", value: s.Max}}
}

// Figure is one measured figure with its budget, if there is one.
type Figure struct {
	Name     string
	Field    string
	Measured float64
	// HasBudget is false for a record-only figure. Budget is then 0.
	HasBudget bool
	Budget    float64
	Unit      string
	Scope     string
}

// Over reports a breach: a figure above its budget, with zero tolerance.
func (f Figure) Over() bool {
	return f.HasBudget && f.Measured > f.Budget
}

// Result is the outcome of one comparison. Each list is sorted by name.
type Result struct {
	// Figures holds each measured figure.
	Figures []Figure
	// Breaches holds, for each measurement over budget, its figures over budget.
	Breaches map[string][]Figure
	// Checked lists the measurements with at least one figure that has a budget.
	Checked []string
	// Within lists the measurements that gave each figure of their budget, and
	// no figure is over it. Only these close an open issue.
	Within []string
	// RecordOnly lists the measurements with no budget entry.
	RecordOnly []string
	// Stale lists the budget entries, and the fields of a budget entry, that
	// the run did not produce.
	Stale []string
}

// readInput reads all of r and refuses an input over the size limit. A cut
// input could read as a shorter valid one.
func readInput(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxInput+1))
	if err != nil {
		return nil, fmt.Errorf("read input: %w", err)
	}

	if len(data) > maxInput {
		return nil, ErrTooLarge
	}

	return data, nil
}

// ParseBudgets reads the budgets file. It rejects an unknown field, data after
// the value, an entry with no figure, a bad name, unit or scope, and a figure
// that is negative or not finite.
func ParseBudgets(r io.Reader) (Budgets, error) {
	var budgets Budgets
	if err := decodeStrict(r, &budgets); err != nil {
		return nil, fmt.Errorf("read budgets: %w", err)
	}

	if budgets == nil {
		return nil, fmt.Errorf("read budgets: want an object, not null: %w", ErrMissingField)
	}

	if err := checkBudgets(budgets); err != nil {
		return nil, err
	}

	return budgets, nil
}

// ParseMeasurements reads the list of measurements of one suite. It rejects
// what ParseBudgets rejects, but a slope may be negative. An empty list is an
// error, so that the figures of another suite cannot hide it.
func ParseMeasurements(r io.Reader) ([]Measurement, error) {
	var ms []Measurement
	if err := decodeStrict(r, &ms); err != nil {
		return nil, fmt.Errorf("read measurements: %w", err)
	}

	if len(ms) == 0 {
		return nil, fmt.Errorf("read measurements: %w", ErrNoMeasurement)
	}

	for _, m := range ms {
		if err := checkEntry(m.Name, m.stats(), lowest(m.Unit)); err != nil {
			return nil, fmt.Errorf("measurement: %w", err)
		}
	}

	return ms, nil
}

func decodeStrict(r io.Reader, v any) error {
	data, err := readInput(r)
	if err != nil {
		return err
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("decode: %w", err)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ErrTrailingData
	}

	return uniqueKeys(json.NewDecoder(bytes.NewReader(data)))
}

// uniqueKeys refuses an object that holds a key twice. The JSON decoder takes
// the last value without an error, and it ignores the case of a field name. The
// caller decoded the value before, so its nesting is within the decoder limit.
func uniqueKeys(dec *json.Decoder) error {
	token, err := dec.Token()
	if err != nil {
		return fmt.Errorf("decode: %w", err)
	}

	open, ok := token.(json.Delim)
	if !ok {
		return nil
	}

	seen := map[string]bool{}

	for dec.More() {
		if open == '{' {
			key, err := dec.Token()
			if err != nil {
				return fmt.Errorf("decode: %w", err)
			}

			name := foldCase(fmt.Sprint(key))
			if seen[name] {
				return fmt.Errorf("key %q: %w", key, ErrDuplicate)
			}

			seen[name] = true
		}

		if err := uniqueKeys(dec); err != nil {
			return err
		}
	}

	// The end of the object or the list.
	if _, err := dec.Token(); err != nil {
		return fmt.Errorf("decode: %w", err)
	}

	return nil
}

// foldCase answers the same text for two names that strings.EqualFold holds
// equal, as the JSON decoder compares field names.
func foldCase(name string) string {
	return strings.Map(func(r rune) rune {
		smallest := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			smallest = min(smallest, next)
		}

		return smallest
	}, name)
}

func checkBudgets(budgets Budgets) error {
	for _, name := range slices.Sorted(maps.Keys(budgets)) {
		if err := checkEntry(name, budgets[name], 0); err != nil {
			return fmt.Errorf("budget: %w", err)
		}
	}

	return nil
}

// lowest answers the smallest valid measured figure of a unit. A slope is below
// 0 when the gauge goes down during the run. No other figure is negative.
func lowest(unit string) float64 {
	if unit == unitPerMinute || unit == unitBytesPerMinute {
		return -math.MaxFloat64
	}

	return 0
}

func validFigure(v, lowest float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= lowest
}

func knownLabels(unit, scope string) bool {
	units := []string{
		unitMs, unitBytes, unitPerMinute, unitBytesPerMinute, unitRatio, unitSeconds, unitTests,
	}

	return slices.Contains(units, unit) && slices.Contains([]string{scopeLoad, scopeSoak, scopeFaults}, scope)
}

// checkEntry checks the name, the labels and the figures of one entry. Each of
// them goes into an issue. No figure may be below lowest.
func checkEntry(name string, s Stats, lowest float64) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("%q: %w", name, ErrInvalidName)
	}

	if !knownLabels(s.Unit, s.Scope) {
		return fmt.Errorf("%q: unit %q, scope %q: %w", name, s.Unit, s.Scope, ErrInvalidLabel)
	}

	found := false

	for _, f := range s.fields() {
		if f.value == nil {
			continue
		}

		found = true

		if !validFigure(*f.value, lowest) {
			return fmt.Errorf("%q: %s: %w", name, f.name, ErrInvalidFigure)
		}
	}

	if !found {
		return fmt.Errorf("%q: want p50, p95 or max: %w", name, ErrMissingField)
	}

	return nil
}

// Evaluate compares each measurement with its budget. A figure above the
// budget figure of the same name is a breach, with zero tolerance. A figure
// with no budget is record-only. A budget that the run did not produce is
// stale. Each measurement is judged alone.
func Evaluate(budgets Budgets, ms []Measurement) (Result, error) {
	if len(ms) == 0 {
		return Result{}, ErrNoMeasurement
	}

	// Defense in depth: ParseBudgets checks the entries too. This check does
	// not rely on it, so a caller that builds Budgets in code cannot skip it.
	if err := checkBudgets(budgets); err != nil {
		return Result{}, err
	}

	res := Result{
		Figures: nil, Breaches: map[string][]Figure{}, Checked: nil, Within: nil, RecordOnly: nil, Stale: nil,
	}
	seen := map[string]bool{}

	sorted := slices.SortedFunc(slices.Values(ms), func(a, b Measurement) int {
		return strings.Compare(a.Name, b.Name)
	})
	for _, m := range sorted {
		// Defense in depth: ParseMeasurements checks the entry too. This check
		// does not rely on it, so an adapter that calls Evaluate cannot skip it.
		if err := checkEntry(m.Name, m.stats(), lowest(m.Unit)); err != nil {
			return Result{}, fmt.Errorf("measurement: %w", err)
		}

		if seen[m.Name] {
			return Result{}, fmt.Errorf("%q: %w", m.Name, ErrDuplicate)
		}

		seen[m.Name] = true

		if err := res.add(m, budgets); err != nil {
			return Result{}, err
		}
	}

	for name := range budgets {
		if !seen[name] {
			res.Stale = append(res.Stale, name)
		}
	}

	slices.Sort(res.Stale)

	return res, nil
}

// add judges one measurement and puts it in the lists of the result.
func (r *Result) add(m Measurement, budgets Budgets) error {
	budget, ok := budgets[m.Name]
	if !ok {
		r.RecordOnly = append(r.RecordOnly, m.Name)
		budget.Unit, budget.Scope = m.Unit, m.Scope
	}

	if budget.Unit != m.Unit || budget.Scope != m.Scope {
		return fmt.Errorf("%q: budget %s of %s, measurement %s of %s: %w",
			m.Name, budget.Unit, budget.Scope, m.Unit, m.Scope, ErrUnitMismatch)
	}

	measured := m.stats().fields()
	limited, stale := 0, 0

	for i, limit := range budget.fields() {
		if limit.value != nil {
			limited++
		}

		if f := measured[i]; f.value != nil {
			r.judge(m, f.name, *f.value, limit.value)
		} else if limit.value != nil {
			stale++

			r.Stale = append(r.Stale, m.Name+" ("+f.name+")")
		}
	}

	if limited > stale {
		r.Checked = append(r.Checked, m.Name)
	}

	if limited > 0 && stale == 0 && len(r.Breaches[m.Name]) == 0 {
		r.Within = append(r.Within, m.Name)
	}

	return nil
}

// judge records one measured figure and its breach. A nil limit means that the
// figure has no budget.
func (r *Result) judge(m Measurement, name string, measured float64, limit *float64) {
	fig := Figure{
		Name: m.Name, Field: name, Measured: measured, HasBudget: false, Budget: 0, Unit: m.Unit, Scope: m.Scope,
	}
	if limit != nil {
		fig.HasBudget, fig.Budget = true, *limit
	}

	r.Figures = append(r.Figures, fig)

	if fig.Over() {
		r.Breaches[m.Name] = append(r.Breaches[m.Name], fig)
	}
}

// Table renders one run as Markdown: the breaches with the command that shows
// the run, the budgets that the run did not measure, and each measured figure. A
// person copies the first budgets from the last table or from the measurements
// file.
func Table(res Result, runID string) string {
	var b strings.Builder

	if len(res.Breaches) == 0 {
		b.WriteString("No measurement is over its budget.\n")
	} else {
		b.WriteString("Over budget:\n\n" + tableHead)

		for _, name := range slices.Sorted(maps.Keys(res.Breaches)) {
			writeRows(&b, res.Breaches[name], runID)
		}

		fmt.Fprintf(&b, "\nShow the run: `gh run view %s`\n", cell(runID))
	}

	if len(res.Stale) > 0 {
		b.WriteString("\nBudgets with no measurement:\n\n")

		for _, name := range res.Stale {
			b.WriteString("- " + name + "\n")
		}
	}

	b.WriteString("\nMeasured values:\n\n" + tableHead)
	writeRows(&b, res.Figures, runID)

	return b.String()
}

// tableHead starts each table of figures.
const tableHead = "| Measurement | Figure | Measured | Budget | Unit | Scope | Run |\n" +
	"| --- | --- | --- | --- | --- | --- | --- |\n"

// writeRows writes one table row for each figure.
func writeRows(b *strings.Builder, figures []Figure, runID string) {
	for _, f := range figures {
		budget := "none"
		if f.HasBudget {
			budget = number(f.Budget)
		}

		fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s | %s |\n",
			f.Name, f.Field, number(f.Measured), budget, f.Unit, f.Scope, cell(runID))
	}
}

// number writes v with all its digits and no exponent, so that a person can
// copy it into the budgets file.
func number(v float64) string {
	const bits = 64

	return strconv.FormatFloat(v, 'f', -1, bits)
}

// cell keeps only the characters of a run id that cannot end a table cell, a
// code span or a command. Defense in depth: the command refuses such a run id
// too. This filter does not rely on it, so a new caller cannot skip it.
func cell(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || strings.ContainsRune("-_.", r) {
			return r
		}

		return -1
	}, s)
}

// IssueAuthor is the login of the app that opens the regression issues, in the
// form that the REST API of GitHub gives for an app. A user name has no bracket.
const IssueAuthor = "github-actions[bot]"

// issueAuthorType is the account type of an app. A user account has another one.
const issueAuthorType = "Bot"

// Issue is one open issue of the tracker.
type Issue struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Author Author `json:"user"`
}

// Author is the account that opened an issue.
type Author struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// Issues is the port to the issue tracker. Each method returns an error when
// the tracker call fails.
type Issues interface {
	// Find returns the open issues that may have this title. It may return
	// others too: the filter of a tracker is only the first check. It returns an
	// error when the tracker may have more issues than the answer.
	Find(ctx context.Context, title string) ([]Issue, error)
	// Open creates an issue.
	Open(ctx context.Context, title, body string) error
	// Comment adds a comment to an issue.
	Comment(ctx context.Context, number int, body string) error
	// Close closes an issue with a comment.
	Close(ctx context.Context, number int, body string) error
}

// Sync keeps one issue for each measurement that is over its budget. A new
// breach opens an issue, a repeat breach adds a comment and a recovery closes
// the issue. A record-only measurement and a stale budget touch no issue. A
// failed call does not stop the report of the other breaches, but after a
// failed call Sync closes no issue (fail closed).
func Sync(ctx context.Context, issues Issues, res Result, runID string) error {
	var failed []error

	for _, name := range slices.Sorted(maps.Keys(res.Breaches)) {
		if err := report(ctx, issues, name, issueBody(name, res.Breaches[name], runID)); err != nil {
			failed = append(failed, err)
		}
	}

	if len(failed) > 0 {
		return errors.Join(failed...)
	}

	for _, name := range res.Within {
		title := IssuePrefix + name

		number, found, err := findExact(ctx, issues, title)
		if err != nil {
			return err
		}

		if !found {
			continue
		}

		body := fmt.Sprintf("Recovered: %s is within its budget in run %s.\n", name, cell(runID))
		if err := issues.Close(ctx, number, body); err != nil {
			return fmt.Errorf("close issue %q: %w", title, err)
		}
	}

	return nil
}

// report opens the issue of a measurement, or adds a comment to the open one.
func report(ctx context.Context, issues Issues, name, body string) error {
	title := IssuePrefix + name

	number, found, err := findExact(ctx, issues, title)
	if err != nil {
		return err
	}

	if found {
		if err := issues.Comment(ctx, number, body); err != nil {
			return fmt.Errorf("comment on issue %q: %w", title, err)
		}

		return nil
	}

	if err := issues.Open(ctx, title, body); err != nil {
		return fmt.Errorf("open issue %q: %w", title, err)
	}

	return nil
}

// findExact returns the first open issue that the nightly job opened with
// exactly this title. A title that differs in case, spaces or extra text is
// another issue.
//
// Defense in depth: the list of the tracker holds only the issues of the job.
// This check does not rely on that. An issue of another author means that the
// filter failed. Then the job cannot know its own issues, so it stops, and it
// does not open a duplicate each night.
func findExact(ctx context.Context, issues Issues, title string) (int, bool, error) {
	candidates, err := issues.Find(ctx, title)
	if err != nil {
		return 0, false, fmt.Errorf("find issue %q: %w", title, err)
	}

	for _, issue := range candidates {
		if issue.Title != title {
			continue
		}

		if issue.Author != (Author{Login: IssueAuthor, Type: issueAuthorType}) {
			return 0, false, fmt.Errorf("issue %d with the title %q: %w", issue.Number, title, ErrIssueAuthor)
		}

		return issue.Number, true, nil
	}

	return 0, false, nil
}

// issueBody holds only the name, numbers, labels and run id that checkEntry
// and cell let through.
func issueBody(name string, breaches []Figure, runID string) string {
	var b strings.Builder

	fmt.Fprintf(&b, "%s is over its budget in run %s.\n\n%s", name, cell(runID), tableHead)
	writeRows(&b, breaches, runID)
	fmt.Fprintf(&b, "\nShow the run: `gh run view %s`\n", cell(runID))

	return b.String()
}
