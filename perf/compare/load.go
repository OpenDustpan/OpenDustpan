package compare

import (
	"encoding/json"
	"fmt"
	"io"
)

const bytesPerKiB = 1024

// The types below hold the fields of the load report that ExtractLoad maps.
// Each value is a pointer, so that an absent field is not read as 0.
type loadReport struct {
	Checkpoints      []loadCheckpoint `json:"checkpoints"`
	Imports          []loadImport     `json:"imports"`
	WorkspaceLocks   loadP50          `json:"workspaceLocks"`
	UpdateConflicts  loadP50          `json:"updateConflicts"`
	NamespaceUpdates loadP50          `json:"namespaceUpdates"`
	Database         loadDatabase     `json:"database"`
	Lists            loadLists        `json:"lists"`
	Journal          loadJournal      `json:"journal"`
	Access           loadAccess       `json:"access"`
}

type loadCheckpoint struct {
	SizeBytes           *int     `json:"sizeBytes"`
	FullMs              *float64 `json:"fullMs"`
	DeltaMs             *float64 `json:"deltaMs"`
	FullPeakAllocBytes  *float64 `json:"fullPeakAllocBytes"`
	DeltaPeakAllocBytes *float64 `json:"deltaPeakAllocBytes"`
}

type loadImport struct {
	SizeBytes      *int     `json:"sizeBytes"`
	ImportMs       *float64 `json:"importMs"`
	PeakAllocBytes *float64 `json:"peakAllocBytes"`
}

type loadP50 struct {
	P50Ms *float64 `json:"p50Ms"`
}

type loadDatabase struct {
	FirstP50Ms    *float64 `json:"firstP50Ms"`
	SecondP50Ms   *float64 `json:"secondP50Ms"`
	SecondPresent *bool    `json:"secondPresent"`
}

type loadLists struct {
	WorkspaceListP50Ms  *float64 `json:"workspaceListP50Ms"`
	WorkspaceListFullMs *float64 `json:"workspaceListFullMs"`
	InventoryMs         *float64 `json:"inventoryMs"`
}

type loadJournal struct {
	Supported *bool            `json:"supported"`
	Runs      []loadJournalRun `json:"runs"`
}

type loadJournalRun struct {
	EntriesPerBatch *int     `json:"entriesPerBatch"`
	AppendP50Ms     *float64 `json:"appendP50Ms"`
	AppendMaxMs     *float64 `json:"appendMaxMs"`
	CompleteMs      *float64 `json:"completeMs"`
	PeakAllocBytes  *float64 `json:"peakAllocBytes"`
}

type loadAccess struct {
	RunnerRoute loadRoute `json:"runnerRoute"`
	JobsRoute   loadRoute `json:"jobsRoute"`
}

type loadRoute struct {
	GateOffP50Ms     *float64 `json:"gateOffP50Ms"`
	GateNoListP50Ms  *float64 `json:"gateNoListP50Ms"`
	GateListP50Ms    *float64 `json:"gateListP50Ms"`
	GateRefusedP50Ms *float64 `json:"gateRefusedP50Ms"`
}

// loadBuilder collects the measurements of one load report and keeps the first
// error. A name is a fixed prefix and at most one integer: no text of the
// report goes into a name.
type loadBuilder struct {
	ms  []Measurement
	err error
}

func (b *loadBuilder) fail(field string, err error) {
	if b.err == nil {
		b.err = fmt.Errorf("load report: %s: %w", field, err)
	}
}

// count reads a required size or count of a row, which is part of a name.
func (b *loadBuilder) count(field string, v *int) int {
	switch {
	case v == nil:
		b.fail(field, ErrMissingField)

		return 0
	case *v <= 0:
		b.fail(field, ErrInvalidFigure)

		return 0
	default:
		return *v
	}
}

// kib reads a size and rounds it to whole KiB. The sizes of the harness vary
// by a few bytes, and a budget name must stay the same from run to run.
func (b *loadBuilder) kib(field string, v *int) int {
	n := b.count(field, v)
	k := n / bytesPerKiB

	if n%bytesPerKiB >= bytesPerKiB/2 {
		k++
	}

	return k
}

// present checks a flag that must be true. The nightly run always measures the
// part that the flag stands for, so false means that the part is missing.
func (b *loadBuilder) present(field string, v *bool) {
	if v == nil || !*v {
		b.fail(field+" is not true", ErrMissingField)
	}
}

func (b *loadBuilder) check(field string, v *float64) {
	switch {
	case v == nil:
		b.fail(field, ErrMissingField)
	// The harness gives 0 for a median without samples, so 0 is no measurement.
	case !validFigure(*v, 0) || *v == 0:
		b.fail(field, ErrInvalidFigure)
	default:
	}
}

// median adds a measurement of one median, in milliseconds.
func (b *loadBuilder) median(name, field string, v *float64) {
	b.check(field, v)
	b.ms = append(b.ms, Measurement{Name: name, Unit: unitMs, Scope: scopeLoad, P50: v, P95: nil, Max: nil})
}

// single adds a measurement of one timing or one stated maximum.
func (b *loadBuilder) single(name, field, unit string, v *float64) {
	b.check(field, v)
	b.ms = append(b.ms, Measurement{Name: name, Unit: unit, Scope: scopeLoad, P50: nil, P95: nil, Max: v})
}

// ExtractLoad turns the report of the load harness into measurements. A median
// goes into p50, and a single timing or a stated maximum goes into max. The
// report has no 95th percentile, so no measurement has one. A mapped field that
// the report lacks is an error. Other fields are ignored.
func ExtractLoad(r io.Reader) ([]Measurement, error) {
	data, err := readInput(r)
	if err != nil {
		return nil, fmt.Errorf("load report: %w", err)
	}

	var rep loadReport
	if err := json.Unmarshal(data, &rep); err != nil {
		return nil, fmt.Errorf("decode load report: %w", err)
	}

	b := &loadBuilder{ms: nil, err: nil}
	b.bodies(rep)
	b.median("load.workspace-lock.attempt", "workspaceLocks.p50Ms", rep.WorkspaceLocks.P50Ms)
	b.median("load.update-conflict.start", "updateConflicts.p50Ms", rep.UpdateConflicts.P50Ms)
	b.median("load.namespace-update.start", "namespaceUpdates.p50Ms", rep.NamespaceUpdates.P50Ms)
	b.median("load.database.first", "database.firstP50Ms", rep.Database.FirstP50Ms)

	b.present("database.secondPresent", rep.Database.SecondPresent)
	b.median("load.database.second", "database.secondP50Ms", rep.Database.SecondP50Ms)
	b.median("load.list.workspace-page", "lists.workspaceListP50Ms", rep.Lists.WorkspaceListP50Ms)
	b.single("load.list.workspace-walk", "lists.workspaceListFullMs", unitMs, rep.Lists.WorkspaceListFullMs)
	b.single("load.list.inventory", "lists.inventoryMs", unitMs, rep.Lists.InventoryMs)
	b.journal(rep.Journal)
	b.route("load.access.runner", "access.runnerRoute", rep.Access.RunnerRoute)
	b.route("load.access.jobs", "access.jobsRoute", rep.Access.JobsRoute)

	if b.err != nil {
		return nil, b.err
	}

	return b.ms, nil
}

// bodies adds the checkpoint saves and the stack imports, one set for each
// body size.
func (b *loadBuilder) bodies(rep loadReport) {
	if len(rep.Checkpoints) == 0 {
		b.fail("checkpoints", ErrMissingField)
	}

	for _, c := range rep.Checkpoints {
		k := b.kib("checkpoints[].sizeBytes", c.SizeBytes)
		b.single(fmt.Sprintf("load.checkpoint.full.%dk", k), "checkpoints[].fullMs", unitMs, c.FullMs)
		b.single(fmt.Sprintf("load.checkpoint.delta.%dk", k), "checkpoints[].deltaMs", unitMs, c.DeltaMs)
		b.single(fmt.Sprintf("load.checkpoint.full-alloc.%dk", k),
			"checkpoints[].fullPeakAllocBytes", unitBytes, c.FullPeakAllocBytes)
		b.single(fmt.Sprintf("load.checkpoint.delta-alloc.%dk", k),
			"checkpoints[].deltaPeakAllocBytes", unitBytes, c.DeltaPeakAllocBytes)
	}

	if len(rep.Imports) == 0 {
		b.fail("imports", ErrMissingField)
	}

	for _, i := range rep.Imports {
		k := b.kib("imports[].sizeBytes", i.SizeBytes)
		b.single(fmt.Sprintf("load.import.%dk", k), "imports[].importMs", unitMs, i.ImportMs)
		b.single(fmt.Sprintf("load.import-alloc.%dk", k), "imports[].peakAllocBytes", unitBytes, i.PeakAllocBytes)
	}
}

// journal adds the journaled updates.
func (b *loadBuilder) journal(journal loadJournal) {
	b.present("journal.supported", journal.Supported)

	if len(journal.Runs) == 0 {
		b.fail("journal.runs", ErrMissingField)
	}

	for _, run := range journal.Runs {
		n := b.count("journal.runs[].entriesPerBatch", run.EntriesPerBatch)
		b.check("journal.runs[].appendP50Ms", run.AppendP50Ms)
		b.check("journal.runs[].appendMaxMs", run.AppendMaxMs)
		b.ms = append(b.ms, Measurement{
			Name: fmt.Sprintf("load.journal.append.%d", n), Unit: unitMs, Scope: scopeLoad,
			P50: run.AppendP50Ms, P95: nil, Max: run.AppendMaxMs,
		})
		b.single(fmt.Sprintf("load.journal.complete.%d", n), "journal.runs[].completeMs", unitMs, run.CompleteMs)
		b.single(fmt.Sprintf("load.journal.alloc.%d", n),
			"journal.runs[].peakAllocBytes", unitBytes, run.PeakAllocBytes)
	}
}

// route adds the four states of one route behind the IP allowlist.
func (b *loadBuilder) route(name, field string, route loadRoute) {
	b.median(name+".gate-off", field+".gateOffP50Ms", route.GateOffP50Ms)
	b.median(name+".gate-no-list", field+".gateNoListP50Ms", route.GateNoListP50Ms)
	b.median(name+".gate-list", field+".gateListP50Ms", route.GateListP50Ms)
	b.median(name+".gate-refused", field+".gateRefusedP50Ms", route.GateRefusedP50Ms)
}
