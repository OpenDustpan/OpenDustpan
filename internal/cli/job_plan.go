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
	"bytes"
	"context"
	stdjson "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/plansummary"
	namespacedomain "opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// jobPlanCommand is the command path, as the errors name it.
	jobPlanCommand = "job plan"
	// outputJSON is the value of --output for JSON.
	outputJSON = "json"
	// jobPlanUsage is the flags and the operand of the command.
	jobPlanUsage = "--namespace <namespace> [--output json] <job-id>"
	// maxJobIDLength is the length of the longest job ID that the command
	// sends.
	maxJobIDLength = 64
	// jobPlanPageSize is the number of changes that the command asks for at one
	// time.
	jobPlanPageSize = 200
	// jobPlanMaxValues is the most values that the server lists for a change.
	jobPlanMaxValues = 200
	// jobPlanMaxAnswer is the largest page that the command reads, in bytes.
	jobPlanMaxAnswer = 16 << 20
	// jobPlanMaxTotal is the most bytes of all pages together. A stored plan
	// has at most 64 MiB, and an escape of JSON can make a text longer.
	jobPlanMaxTotal = 256 << 20
)

// errPlanAnswer reports an answer that does not hold the whole plan.
var errPlanAnswer = errors.New("the server answer does not hold the whole plan")

// jobPlanPage is one page of the summary of a plan, as the jobs API answers it.
type jobPlanPage struct {
	Binding        jobPlanBinding  `json:"planBinding"`
	Tool           string          `json:"tool"`
	Revealed       bool            `json:"revealed"`
	CreatedAt      time.Time       `json:"createdAt"`
	ExpiresAt      *time.Time      `json:"expiresAt"`
	Counts         jobPlanCounts   `json:"counts"`
	NeedsAttention int             `json:"needsAttention"`
	UnknownValues  int             `json:"unknownValues"`
	NotListed      jobPlanOmitted  `json:"notListed"`
	Changes        []jobPlanChange `json:"-"`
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
	Type           string         `json:"type"`
	Deposed        string         `json:"deposed"`
	Kind           string         `json:"kind"`
	ReplaceOrder   string         `json:"replaceOrder"`
	MovedFrom      string         `json:"movedFrom"`
	Importing      bool           `json:"importing"`
	ToolAction     string         `json:"toolAction"`
	NeedsAttention bool           `json:"needsAttention"`
	Values         []jobPlanValue `json:"-"`
	UnknownValues  int            `json:"unknownValues"`
	ValuesOmitted  int            `json:"valuesOmitted"`
}

type jobPlanValue struct {
	Path   string      `json:"path"`
	Before jobPlanSide `json:"before"`
	After  jobPlanSide `json:"after"`
}

type jobPlanSide struct {
	State  string         `json:"state"`
	Value  jsontext.Value `json:"value"`
	Reason string         `json:"reason"`
	// HiddenPart says that the plan holds a part of an unknown value.
	HiddenPart bool `json:"hiddenPart"`
	Size       int  `json:"size"`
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
func parseJobPlan(ctx context.Context, args []string, stderr io.Writer) (jobPlanTarget, error) {
	var (
		none   jobPlanTarget
		server serverFlags
		ns     string
		output string
	)

	fs := flag.NewFlagSet(jobPlanCommand, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, err := fmt.Fprintf(stderr, "Usage: opendustpan %s %s\n"+
			"Set DUSTPAN_ADMIN_TOKEN to an access token with job:read-plans.\n", jobPlanCommand, jobPlanUsage)
		if err != nil {
			return
		}

		PrintDefaults(fs, JobPlanCommand(nil).Settings)
	}

	tls12Err := server.register(fs)
	ByFlag("namespace").String(fs, &ns)
	ByFlag("output").String(fs, &output)

	if tls12Err != nil {
		return none, fmt.Errorf("read settings: %w", tls12Err)
	}

	if err := Parse(fs, args); err != nil {
		return none, fmt.Errorf("parse flags: %w", err)
	}

	if fs.NArg() != 1 || !ident.Valid(fs.Arg(0), maxJobIDLength) {
		return none, argumentError(jobPlanCommand, "one job ID after the flags", jobPlanUsage)
	}

	name, err := namespacedomain.ParseName(strings.TrimSpace(ns))
	if err != nil {
		return none, argumentError(jobPlanCommand, "a valid --namespace", jobPlanUsage)
	}

	if output != "" && output != outputJSON {
		return none, argumentError(jobPlanCommand, "--output json", jobPlanUsage)
	}

	base, err := server.checkServer(jobPlanCommand)
	if err != nil {
		return none, err
	}

	token, err := inventoryToken(ctx, jobPlanCommand)
	if err != nil {
		return none, err
	}

	return jobPlanTarget{
		conn:      inventoryConn{server: base, caFile: server.caFile, allowTLS12: server.allowTLS12, token: token},
		namespace: name.String(), job: fs.Arg(0), json: output == outputJSON,
	}, nil
}

// JobPlan runs `opendustpan job plan` and prints the summary of the stored plan
// of one job.
func JobPlan(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	target, err := parseJobPlan(ctx, args, stderr)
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

	// fields and changes hold the answer of the server for --output json.
	fields  map[string]jsontext.Value
	changes []jsontext.Value
	// size is the length of the pages, in bytes.
	size int
}

// readJobPlan reads each page of the summary.
func readJobPlan(ctx context.Context, target jobPlanTarget) (*jobPlan, error) {
	plan, err := readJobPlanPage(ctx, target, "")
	if err != nil {
		return nil, err
	}

	for token := plan.NextPageToken; token != ""; {
		page, pageErr := readJobPlanPage(ctx, target, token)
		if pageErr != nil {
			return nil, pageErr
		}

		if addErr := plan.add(page); addErr != nil {
			return nil, addErr
		}

		token = page.NextPageToken
	}

	err = plan.checkWhole()
	if err != nil {
		return nil, err
	}

	return plan, nil
}

// readJobPlanPage reads one page of the summary.
func readJobPlanPage(ctx context.Context, target jobPlanTarget, token string) (*jobPlan, error) {
	query := url.Values{"pageSize": {strconv.Itoa(jobPlanPageSize)}}
	if token != "" {
		query.Set("pageToken", token)
	}

	var raw stdjson.RawMessage

	err := inventoryDo(ctx, target.conn, inventoryCall{
		command: jobPlanCommand, method: http.MethodGet,
		path: inventoryPath("namespaces", target.namespace, "jobs", target.job, "plan", "summary") + "?" +
			query.Encode(),
		body: nil, want: http.StatusOK, out: &raw, maxAnswer: jobPlanMaxAnswer,
	})
	if err != nil {
		return nil, err
	}

	return decodeJobPlanPage(raw)
}

// decodeJobPlanPage decodes one page and checks it alone. The names of fields
// match exactly and a repeated name is an error, so that the text and the JSON
// output read each field in the same way. It counts the changes and the values
// before it decodes them, because one byte of the answer can take hundreds of
// bytes of memory.
func decodeJobPlanPage(raw []byte) (*jobPlan, error) {
	var out jobPlan

	out.size = len(raw)

	err := errors.Join(json.Unmarshal(raw, &out.jobPlanPage), json.Unmarshal(raw, &out.fields))
	if err == nil {
		err = json.Unmarshal(out.fields["changes"], &out.changes)
	}

	if err != nil || out.Binding.Plan == "" || out.Revealed || len(out.changes) > jobPlanPageSize {
		return nil, planAnswerError()
	}

	out.Changes = make([]jobPlanChange, len(out.changes))

	for i := range out.changes {
		if !out.Changes[i].decode(out.changes[i]) || !out.Changes[i].valid() {
			return nil, planAnswerError()
		}
	}

	return &out, nil
}

// decode reads one change. It reports false when the text is not one change or
// holds more values than the server lists for a change.
func (c *jobPlanChange) decode(raw jsontext.Value) bool {
	var list struct {
		Values []jsontext.Value `json:"values"`
	}

	if json.Unmarshal(raw, c) != nil || json.Unmarshal(raw, &list) != nil || len(list.Values) > jobPlanMaxValues {
		return false
	}

	c.Values = make([]jobPlanValue, len(list.Values))

	for i := range list.Values {
		if json.Unmarshal(list.Values[i], &c.Values[i]) != nil {
			return false
		}
	}

	return true
}

func planAnswerError() error {
	return fmt.Errorf("%w: %s: %w: run opendustpan %s again", ErrInventoryRequest, jobPlanCommand, errPlanAnswer,
		jobPlanCommand)
}

// add adds the changes of the next page.
//
// Defense in depth: the server refuses the page token of another plan. The
// comparison of the pages stays so that the command never joins two plans.
func (p *jobPlan) add(next *jobPlan) error {
	p.size += next.size

	if !p.samePlan(next) || len(next.Changes) == 0 || p.size > jobPlanMaxTotal ||
		len(p.Changes)+len(next.Changes) > plansummary.MaxSummaryChanges {
		return planAnswerError()
	}

	p.Changes = append(p.Changes, next.Changes...)
	p.changes = append(p.changes, next.changes...)

	return nil
}

// samePlan reports whether each field that is about the whole plan is the same
// on both pages.
func (p *jobPlan) samePlan(next *jobPlan) bool {
	page := func(fields map[string]jsontext.Value) map[string]jsontext.Value {
		out := maps.Clone(fields)
		delete(out, "changes")
		delete(out, "nextPageToken")

		return out
	}

	return maps.EqualFunc(page(p.fields), page(next.fields), func(a, b jsontext.Value) bool {
		return bytes.Equal(a, b)
	})
}

// checkWhole compares the changes with the counts of the plan, so that the
// command never hides that a change is missing.
func (p *jobPlan) checkWhole() error {
	var (
		counts    jobPlanCounts
		attention int
		calm      bool
	)

	// The unknown values go down from the count of the plan, so that no sum
	// overflows.
	unknown := p.UnknownValues

	for i := range p.Changes {
		c := &p.Changes[i]
		if !counts.add(c.Kind) {
			return planAnswerError()
		}

		unknown -= c.UnknownValues
		if unknown < 0 {
			return planAnswerError()
		}

		if c.NeedsAttention {
			attention++
		}

		// A change that needs attention comes before each other change.
		if calm && c.NeedsAttention {
			return planAnswerError()
		}

		calm = calm || !c.NeedsAttention
	}

	if counts != p.Counts || attention != p.NeedsAttention || unknown != 0 {
		return planAnswerError()
	}

	return nil
}

// add counts one change. It reports false for a kind that this command does not
// know.
func (c *jobPlanCounts) add(kind string) bool {
	switch plansummary.ChangeKind(kind) {
	case plansummary.ChangeCreate:
		c.Create++
	case plansummary.ChangeUpdate:
		c.Update++
	case plansummary.ChangeReplace:
		c.Replace++
	case plansummary.ChangeDelete:
		c.Delete++
	case plansummary.ChangeRead:
		c.Read++
	case plansummary.ChangeForget:
		c.Forget++
	case plansummary.ChangeMove:
		c.Move++
	case plansummary.ChangeImport:
		c.Import++
	case plansummary.ChangeUnknown:
		c.Unknown++
	default:
		return false
	}

	return true
}

// valid reports whether c is a change that the command can show.
//
// Defense in depth: the server marks each change that needs attention. The
// second look at the kind stays so that a delete never prints with no mark.
func (c *jobPlanChange) valid() bool {
	var change plansummary.ResourceChange

	change.Kind, change.MovedFrom, change.Importing = plansummary.ChangeKind(c.Kind), c.MovedFrom, c.Importing

	if c.Address == "" || c.Kind == "" || c.UnknownValues < 0 || c.ValuesOmitted < 0 ||
		(change.NeedsAttention() && !c.NeedsAttention) {
		return false
	}

	for i := range c.Values {
		if !c.Values[i].Before.valid() || !c.Values[i].After.valid() {
			return false
		}
	}

	return true
}

// valid reports whether s has a state, and a value only with the state value.
func (s *jobPlanSide) valid() bool {
	return s.State != "" && (s.State == stateValue) == (len(s.Value) > 0)
}

// document returns the summary as one JSON object with all changes. A hidden
// character stays in the document as an escape of JSON.
func (p *jobPlan) document() (string, error) {
	changes, err := json.Marshal(p.changes)
	if err != nil {
		return "", planAnswerError()
	}

	p.fields["changes"] = changes
	delete(p.fields, "nextPageToken")

	raw, err := json.Marshal(p.fields, json.Deterministic(true))
	if err != nil {
		return "", planAnswerError()
	}

	return asciiJSON(string(raw)) + "\n", nil
}
