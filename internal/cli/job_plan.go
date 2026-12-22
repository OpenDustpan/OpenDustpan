package cli

// Job subcommand of the jobs API:
//
//	opendustpan job plan --namespace <ns> [--output json] <job-id>
//
// It is a client of
// GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/plan/summary. The
// command reads each page before it prints, so it never prints a part of a
// plan. The exit code is 0 on success and 1 on any refusal.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf16"

	"opendustpan.org/opendustpan/internal/ident"
	namespacedomain "opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// jobPlanCommand is the command path, as the errors name it.
	jobPlanCommand = "job plan"
	// jobPlanUsage is the flags and the operand of the command.
	jobPlanUsage = "--namespace <namespace> [--output json] <job-id>"
	// maxJobIDLength is the length of the longest job ID that the command
	// sends.
	maxJobIDLength = 64
	// jobPlanPageSize is the number of changes that the command asks for at one
	// time.
	jobPlanPageSize = 50
	// jobPlanMaxAnswer is the largest page that the command reads, in bytes.
	jobPlanMaxAnswer = 16 << 20
)

// errPlanAnswer reports an answer that does not hold the whole plan.
var errPlanAnswer = errors.New("the server answer does not hold the whole plan")

// jobPlanPage is one page of the summary of a plan, as the jobs API answers it.
type jobPlanPage struct {
	Binding        jobPlanBinding  `json:"planBinding"`
	Tool           string          `json:"tool"`
	Counts         jobPlanCounts   `json:"counts"`
	NeedsAttention int             `json:"needsAttention"`
	UnknownValues  int             `json:"unknownValues"`
	NotListed      jobPlanOmitted  `json:"notListed"`
	Changes        []jobPlanChange `json:"changes"`
	NextPageToken  string          `json:"nextPageToken"`
}

type jobPlanBinding struct {
	Plan          string `json:"plan"`
	DisplaySHA256 string `json:"displaySha256"`
	ApplySHA256   string `json:"applySha256"`
	StateVersion  string `json:"stateVersion"`
}

type jobPlanCounts struct {
	Create  int `json:"create"`
	Update  int `json:"update"`
	Replace int `json:"replace"`
	Delete  int `json:"delete"`
	Read    int `json:"read"`
	Forget  int `json:"forget"`
	Move    int `json:"move"`
	Import  int `json:"import"`
	Unknown int `json:"unknown"`
}

// jobPlanOmitted counts what the plan holds and the changes do not show. A nil
// count means that the plan does not tell.
type jobPlanOmitted struct {
	Outputs *int `json:"outputs"`
	Drift   *int `json:"drift"`
}

type jobPlanChange struct {
	Address        string         `json:"address"`
	Deposed        string         `json:"deposed"`
	Kind           string         `json:"kind"`
	ReplaceOrder   string         `json:"replaceOrder"`
	MovedFrom      string         `json:"movedFrom"`
	Importing      bool           `json:"importing"`
	ToolAction     string         `json:"toolAction"`
	NeedsAttention bool           `json:"needsAttention"`
	Values         []jobPlanValue `json:"values"`
	ValuesOmitted  int            `json:"valuesOmitted"`
}

type jobPlanValue struct {
	Path   string      `json:"path"`
	Before jobPlanSide `json:"before"`
	After  jobPlanSide `json:"after"`
}

type jobPlanSide struct {
	State  string          `json:"state"`
	Value  json.RawMessage `json:"value"`
	Reason string          `json:"reason"`
	Size   int             `json:"size"`
}

// JobPlanCommand answers the job plan row of the command table with run.
func JobPlanCommand(run RunFunc) Command {
	return Command{
		Path:     []string{commandJob, commandPlan},
		Synopsis: "Show what the stored plan of a job will change.",
		Settings: SettingsFor("server", "ca-file", "allow-tls12", "namespace", "output"),
		Run:      run,
	}
}

// jobPlanTarget is what the command line asks for.
type jobPlanTarget struct {
	conn      inventoryConn
	namespace string
	job       string
	json      bool
}

// parseJobPlan reads the command line and the token.
func parseJobPlan(args []string, stderr io.Writer) (jobPlanTarget, error) {
	var (
		none   jobPlanTarget
		server serverFlags
		ns     string
		output string
	)

	fs := flag.NewFlagSet(jobPlanCommand, flag.ContinueOnError)
	fs.SetOutput(stderr)

	tls12Err := server.register(fs)
	ByFlag("namespace").String(fs, &ns)
	ByFlag("output").String(fs, &output)

	if tls12Err != nil {
		return none, fmt.Errorf("read settings: %w", tls12Err)
	}

	if err := fs.Parse(args); err != nil {
		return none, fmt.Errorf("parse flags: %w", err)
	}

	if fs.NArg() != 1 || !ident.Valid(fs.Arg(0), maxJobIDLength) {
		return none, argumentError(jobPlanCommand, "one job ID after the flags", jobPlanUsage)
	}

	name, err := namespacedomain.ParseName(strings.TrimSpace(ns))
	if err != nil {
		return none, argumentError(jobPlanCommand, "a valid --namespace", jobPlanUsage)
	}

	if output != "" && output != "json" {
		return none, argumentError(jobPlanCommand, "--output json", jobPlanUsage)
	}

	base, err := server.checkServer(jobPlanCommand)
	if err != nil {
		return none, err
	}

	token, err := inventoryToken(jobPlanCommand)
	if err != nil {
		return none, err
	}

	return jobPlanTarget{
		conn:      inventoryConn{server: base, caFile: server.caFile, allowTLS12: server.allowTLS12, token: token},
		namespace: name.String(), job: fs.Arg(0), json: output == "json",
	}, nil
}

// JobPlan runs `opendustpan job plan` and prints the summary of the stored plan
// of one job.
func JobPlan(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	target, err := parseJobPlan(args, stderr)
	if err != nil {
		return err
	}

	plan, err := readJobPlan(ctx, target)
	if err != nil {
		return err
	}

	text := plan.text(target.job)

	if target.json {
		text, err = plan.document()
		if err != nil {
			return err
		}
	}

	return writeLine(stdout, jobPlanCommand, "%s", text)
}

// jobPlan is a whole plan: the first page, and the changes of each page.
type jobPlan struct {
	jobPlanPage

	// first and changes hold the answer of the server for --output json.
	first   map[string]json.RawMessage
	changes []json.RawMessage
}

// readJobPlan reads each page of the summary.
func readJobPlan(ctx context.Context, target jobPlanTarget) (*jobPlan, error) {
	var (
		plan  *jobPlan
		token string
	)

	size := jobPlanPageSize

	for {
		page, err := readJobPlanPage(ctx, target, size, token)

		// A page of large values can be above the limit. A page of one change
		// is below it.
		if errors.Is(err, ErrInventoryTooLarge) && size > 1 {
			size = 1

			continue
		}

		if err != nil {
			return nil, err
		}

		if plan == nil {
			plan = page
		} else if err = plan.add(page); err != nil {
			return nil, err
		}

		token = page.NextPageToken

		if token == "" {
			return plan, plan.checkWhole()
		}
	}
}

// readJobPlanPage reads one page of the summary.
func readJobPlanPage(ctx context.Context, target jobPlanTarget, size int, token string) (*jobPlan, error) {
	query := url.Values{"pageSize": {strconv.Itoa(size)}}
	if token != "" {
		query.Set("pageToken", token)
	}

	var raw json.RawMessage

	err := inventoryDo(ctx, target.conn, inventoryCall{
		command: jobPlanCommand, method: http.MethodGet,
		path: inventoryPath("namespaces", target.namespace, "jobs", target.job, "plan", "summary") + "?" +
			query.Encode(),
		body: nil, want: http.StatusOK, out: &raw, maxAnswer: jobPlanMaxAnswer,
	})
	if err != nil {
		return nil, err
	}

	var out jobPlan

	err = errors.Join(json.Unmarshal(raw, &out.jobPlanPage), json.Unmarshal(raw, &out.first))
	if err == nil {
		err = json.Unmarshal(out.first["changes"], &out.changes)
	}

	if err != nil || out.Binding.Plan == "" || len(out.changes) != len(out.Changes) {
		return nil, planAnswerError()
	}

	return &out, nil
}

func planAnswerError() error {
	return fmt.Errorf("%w: %s: %w: run opendustpan %s again", ErrInventoryRequest, jobPlanCommand, errPlanAnswer,
		jobPlanCommand)
}

// add adds the changes of the next page.
//
// Defense in depth: the server refuses the page token of another plan. The
// check of the binding stays so that the command never joins two plans.
func (p *jobPlan) add(next *jobPlan) error {
	if next.Binding != p.Binding || len(next.Changes) == 0 || len(p.Changes)+len(next.Changes) > p.Counts.total() {
		return planAnswerError()
	}

	p.Changes = append(p.Changes, next.Changes...)
	p.changes = append(p.changes, next.changes...)

	return nil
}

// checkWhole compares the changes with the counts of the plan, so that the
// command never hides that a change is missing.
func (p *jobPlan) checkWhole() error {
	if len(p.Changes) != p.Counts.total() {
		return planAnswerError()
	}

	return nil
}

func (c *jobPlanCounts) total() int {
	return c.Create + c.Update + c.Replace + c.Delete + c.Read + c.Forget + c.Move + c.Import + c.Unknown
}

// document returns the summary as one JSON object with all changes. A hidden
// character stays in the document as an escape of JSON.
func (p *jobPlan) document() (string, error) {
	changes, err := json.Marshal(p.changes)
	if err != nil {
		return "", planAnswerError()
	}

	p.first["changes"] = changes
	delete(p.first, "nextPageToken")

	raw, err := json.Marshal(p.first)
	if err != nil {
		return "", planAnswerError()
	}

	return visible(string(raw)) + "\n", nil
}

// text returns the summary for a person.
func (p *jobPlan) text(job string) string {
	var b strings.Builder

	fmt.Fprintf(&b, "Plan %s of job %s (%s)\n", visible(p.Binding.Plan), job, visible(p.Tool))
	fmt.Fprintf(&b, "SHA-256 of the readable plan: %s\n", visible(p.Binding.DisplaySHA256))
	fmt.Fprintf(&b, "Changes: %s\n", p.Counts.text())
	fmt.Fprintf(&b, "Changes that need attention: %d\n", p.NeedsAttention)
	fmt.Fprintf(&b, "Values that are unknown until the apply: %d\n", p.UnknownValues)

	if n := p.notStored(); n > 0 {
		fmt.Fprintf(&b, "Values that the plan does not hold, and that can also be unknown: %d\n", n)
	}

	fmt.Fprintf(&b, "Outputs that change (not listed): %s\n", countText(p.NotListed.Outputs))
	fmt.Fprintf(&b, "Resources with drift (not listed): %s\n", countText(p.NotListed.Drift))

	for i := range p.Changes {
		p.Changes[i].write(&b)
	}

	return b.String()
}

// notStored counts the listed values that the tool left out of the plan.
func (p *jobPlan) notStored() int {
	count := 0

	for i := range p.Changes {
		for j := range p.Changes[i].Values {
			if p.Changes[i].Values[j].After.Reason == "not-stored" {
				count++
			}
		}
	}

	return count
}

// countText returns the text of a count that the plan may not tell.
func countText(count *int) string {
	if count == nil {
		return "the plan does not tell"
	}

	return strconv.Itoa(*count)
}

// text returns the kinds that the plan has, each with its count.
func (c *jobPlanCounts) text() string {
	parts := make([]string, 0, 1)

	for _, kind := range []struct {
		name  string
		count int
	}{
		{"delete", c.Delete},
		{"replace", c.Replace},
		{"forget", c.Forget},
		{"move", c.Move},
		{"import", c.Import},
		{"unknown", c.Unknown},
		{"create", c.Create},
		{"update", c.Update},
		{"read", c.Read},
	} {
		if kind.count > 0 {
			parts = append(parts, strconv.Itoa(kind.count)+" "+kind.name)
		}
	}

	if len(parts) == 0 {
		return "none"
	}

	return strings.Join(parts, ", ")
}

// write adds the lines of one change. A change that needs attention starts with
// an exclamation mark.
func (c *jobPlanChange) write(b *strings.Builder) {
	mark := " "
	if c.NeedsAttention {
		mark = "!"
	}

	fmt.Fprintf(b, "\n%s %s %s%s\n", mark, visible(c.Kind), visible(c.Address), c.facts())

	for i := range c.Values {
		v := &c.Values[i]
		path := visible(v.Path)

		if path == "" {
			path = "(the whole resource)"
		}

		fmt.Fprintf(b, "    %s: %s -> %s\n", path, v.Before.text(), v.After.text())
	}

	if c.ValuesOmitted > 0 {
		fmt.Fprintf(b, "    %d more values are not listed\n", c.ValuesOmitted)
	}
}

// facts returns the other facts of a change, in parentheses.
func (c *jobPlanChange) facts() string {
	var facts []string

	for _, fact := range []struct{ name, value string }{
		{"", c.ReplaceOrder},
		{"moved from ", c.MovedFrom},
		{"old copy ", c.Deposed},
		{"the tool says ", c.ToolAction},
	} {
		if fact.value != "" {
			facts = append(facts, fact.name+visible(fact.value))
		}
	}

	if c.Importing {
		facts = append(facts, "also imports")
	}

	if len(facts) == 0 {
		return ""
	}

	return " (" + strings.Join(facts, ", ") + ")"
}

// text returns one side of a value. A state that the command does not know
// shows as its name, and never as a value.
func (s *jobPlanSide) text() string {
	switch s.State {
	case "value":
		return visible(string(s.Value))
	case "masked":
		return "(masked: " + visible(s.Reason) + ")"
	case "unknown":
		return "(unknown until the apply)"
	case "absent":
		return "(none)"
	case "omitted":
		return fmt.Sprintf("(too large to show: %d bytes)", s.Size)
	default:
		return "(" + visible(s.State) + ")"
	}
}

// visible returns s with each hidden character as an escape of JSON. A plan
// holds text from outside, and a hidden character could change what the
// terminal shows.
func visible(s string) string {
	var b strings.Builder

	for _, r := range s {
		switch {
		case !ident.IsHiddenRune(r):
			b.WriteRune(r)
		case r > 0xffff:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&b, `\u%04x\u%04x`, high, low)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}

	return b.String()
}
