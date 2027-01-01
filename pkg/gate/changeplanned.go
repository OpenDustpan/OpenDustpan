package gate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
)

// schemaOf returns the version of the fact schema of point. The minor version 1
// of the points of a change has the flag change.available, and holds the changed
// paths in the group paths.
func schemaOf(point DecisionPoint) SchemaVersion {
	minor := 0
	if slices.Contains([]DecisionPoint{PointChangePropose, PointChangePlanned, PointChangeApply}, point) {
		minor = 1
	}

	return SchemaVersion{Subject: string(point), Major: 1, Minor: minor}
}

// evaluatePlanned evaluates the gates of change.planned for each unit of c
// and writes the decision record. policy is the approver policy of the
// installation, read once for the call.
//
// An approval outcome is no refusal here: the decision has the result
// awaiting-approval and the requirements, and the caller puts the change into
// the approval wait. The requirements are those of the approval rules that
// the gates name. The caller adds those of the approval defaults.
//
// When the facts of a unit cannot be made, no gate decides, and the refusal
// names a record with the result error and the cause.
func (s *Service) evaluatePlanned(ctx context.Context, c Change, policy ApproverPolicy) (Decision, error) {
	if err := checkPlannedChange(c); err != nil {
		return Decision{}, err
	}

	run, err := s.newPlannedRun(ctx, c, policy)
	if err != nil {
		return Decision{}, s.refuseWithoutFacts(ctx, c, err)
	}

	rec := run.record()

	if err := run.store(ctx, rec); err != nil {
		return Decision{}, err
	}

	if run.refusal != nil {
		run.refusal.Record = rec.ID

		return Decision{}, run.refusal
	}

	return Decision{
		Record: rec.ID, Result: rec.Result, Requirements: slices.Clone(rec.Requirements), Warnings: run.warnings,
		AutoApply: false, Basis: "", Revision: "", subjectID: "",
	}, nil
}

// checkPlannedChange checks c before any read of the configuration, by
// allowlist. It returns ErrInvalid, and ErrUnavailable for a break-glass and
// for a holder, which this version does not support at change.planned.
//
// Defense in depth: the caller builds c from the records of the server. This
// check does not rely on that, so that a new caller cannot give the gates a
// fact that no schema knows, or write a record in another namespace.
func checkPlannedChange(c Change) error {
	switch {
	case !sameNamespaceFence(c.Fence, c.Namespace):
		return fmt.Errorf("%w: the fence is not the fence of namespace %q", ErrInvalid, c.Namespace)
	case c.Ref.ID == "" || (c.Ref.Kind != ChangeJob && c.Ref.Kind != ChangeChangeOrder):
		return fmt.Errorf("%w: a planned change is a job or a change order with an ID", ErrInvalid)
	case c.State != nil || c.PlanLock || c.PathSets != nil:
		return fmt.Errorf("%w: a planned change sets no state change, plan lock or path sets", ErrInvalid)
	case c.BreakGlass != "":
		return fmt.Errorf("%w: a break-glass at %s is not implemented in this version", ErrUnavailable, c.Point)
	case len(c.Holders) != 0:
		// The gates of a blueprint version or a profile are not in the
		// configuration that this version reads. So a change with a holder is
		// refused: an evaluation without those gates would allow it.
		return fmt.Errorf("%w: the gates of %s are not read in this version", ErrUnavailable, c.Holders[0])
	}

	if err := checkPlannedValues(c); err != nil {
		return err
	}

	return checkPlannedUnits(c)
}

// checkPlannedUnits checks that each unit of c is in its namespace and occurs
// once.
func checkPlannedUnits(c Change) error {
	seen := make(map[string]bool, len(c.Units))

	for i := range c.Units {
		name := c.Units[i].String()

		if c.Units[i].Namespace() != c.Namespace {
			return fmt.Errorf("%w: the unit %s is not in namespace %q", ErrInvalid, name, c.Namespace)
		}

		if seen[name] {
			return fmt.Errorf("%w: the change names the unit %s twice", ErrInvalid, name)
		}

		seen[name] = true
	}

	return nil
}

// checkPlannedValues checks the values of c that become facts with a closed
// set of values.
func checkPlannedValues(c Change) error {
	switch {
	case c.Subject.ID == "":
		return fmt.Errorf("%w: the change names no subject", ErrInvalid)
	case !slices.Contains([]OperationKind{
		OperationApply, OperationDestroy, OperationRefresh, OperationImport,
	}, c.Operation):
		return fmt.Errorf("%w: the operation %q has no plan", ErrInvalid, c.Operation)
	case !slices.Contains([]SourceKind{
		SourceAPI, SourceCLI, SourceForge, SourceSelfService, SourceAgent, SourceSchedule, SourceTrigger,
	}, c.Source.Kind):
		return fmt.Errorf("%w: unknown source kind %q", ErrInvalid, c.Source.Kind)
	case !slices.Contains([]PrincipalKind{PrincipalPerson, PrincipalService, PrincipalAgent}, c.Subject.Kind):
		return fmt.Errorf("%w: unknown principal kind %q", ErrInvalid, c.Subject.Kind)
	case c.Subject.Credential == CredentialServer && c.Subject.Kind != PrincipalService:
		return fmt.Errorf("%w: only a service can use the server credential", ErrInvalid)
	case !slices.Contains([]CredentialKind{
		CredentialSession, CredentialAccessToken, CredentialJobToken, CredentialTrustToken, CredentialServer,
	}, c.Subject.Credential):
		return fmt.Errorf("%w: unknown credential kind %q", ErrInvalid, c.Subject.Credential)
	default:
		return nil
	}
}

// newPlannedRun reads the configuration, produces the facts and asks the
// engine. The configuration is one snapshot for each unit of the change, so
// the facts, the gates and the record name the same versions.
func (s *Service) newPlannedRun(ctx context.Context, c Change, policy ApproverPolicy) (*gateRun, error) {
	units, scopes, err := s.plannedUnits(ctx, c)
	if err != nil {
		return nil, err
	}

	cfg, err := s.snapshot(ctx, scopes)
	if err != nil {
		return nil, &factsError{
			unit: eachUnit, cause: CauseGatesUnread,
			err: fmt.Errorf("%w: gate configuration: %w", ErrUnavailable, err),
		}
	}

	run := &gateRun{
		svc: s, change: c, units: units, cfg: cfg, invalid: nil,
		engine:   engineRun{gateErrs: nil, unitErrs: nil, answers: nil, fault: nil},
		gates:    slices.DeleteFunc(slices.Clone(cfg.Gates), func(g Gate) bool { return g.DecisionPoint != c.Point }),
		requires: nil, ruleScopes: nil, warnings: nil, result: ResultAllow, refusal: nil, policy: policy,
		onlyErrors: false, basis: "", revision: "",
	}

	for i := range run.units {
		warnings, factErr := s.plannedFacts(ctx, c, i, &run.units[i], cfg.PathSets)
		if factErr != nil {
			return nil, factErr
		}

		run.warnings = append(run.warnings, warnings...)
	}

	run.ask(ctx, run.schemaOfGate)

	return run, nil
}

// plannedUnits returns the units of c with the scopes that hold for each one and
// the facts that the service fills itself, and every such scope once.
func (s *Service) plannedUnits(ctx context.Context, c Change) ([]unitEval, []Scope, error) {
	units := make([]unitEval, 0, len(c.Units))

	var scopes []Scope

	for i := range c.Units {
		u := c.Units[i]

		coll, err := s.collectionOf(ctx, u)
		if err != nil {
			return nil, nil, &factsError{unit: i, cause: unitCause(err), err: err}
		}

		chain, err := UnitChain(u, coll)
		if err != nil {
			return nil, nil, &factsError{unit: i, cause: CauseOther, err: err}
		}

		// A unit that the source does not know fails closed: the gates never
		// see it as a unit with no collection and no labels.
		known, err := s.labelsOfKnown(ctx, u)
		if err != nil {
			return nil, nil, &factsError{unit: i, cause: unitCause(err), err: err}
		}

		id, err := s.stableIDOf(ctx, u)
		if err != nil {
			return nil, nil, &factsError{unit: i, cause: unitCause(err), err: err}
		}

		scopes = addScopes(scopes, chain)

		var f Facts

		f.Schema = schemaOf(c.Point)
		f.Principal = PrincipalFacts{Kind: c.Subject.Kind, Credential: c.Subject.Credential}
		f.Source = c.Source
		f.Unit = UnitFacts{Tool: u.Tool(), Collection: coll.String(), Labels: known}
		f.Operation = OperationFacts{Kind: c.Operation}
		units = append(units, unitEval{unit: u, id: id, scopes: chain, facts: f, doc: nil, pathSets: nil})
	}

	return units, scopes, nil
}

// plannedFacts fills the facts, the document and the path sets of the unit u
// at index i of c. It returns a warning for each group whose producer failed.
func (s *Service) plannedFacts(
	ctx context.Context, c Change, i int, u *unitEval, sets []PathSet,
) ([]string, error) {
	held, err := pathSetsOf(sets, u.scopes)
	if err != nil {
		return nil, &factsError{unit: i, cause: CausePathSets, err: fmt.Errorf("path sets of %s: %w", u.unit, err)}
	}

	u.pathSets = held

	f := &u.facts

	var warnings []string

	for _, g := range GroupsOf(c.Point) {
		if filledByService(g) {
			continue
		}

		warning, groupErr := s.produceGroup(ctx, producerChange(c, held), i, g, f)
		if groupErr != nil {
			return nil, groupErr
		}

		if warning != "" {
			warnings = append(warnings, warning)
		}
	}

	// The engine reads one entry for each path set, also when the paths are not
	// known.
	if !f.Paths.Available {
		f.Paths.Touches, f.Paths.Only = noPaths(held), noPaths(held)
	}

	doc, err := fitDocument(f)
	if err != nil {
		return nil, &factsError{
			unit: i, cause: documentCause(err), err: fmt.Errorf("fact document of %s: %w", u.unit, err),
		}
	}

	u.doc = doc

	// A gate that reads an emptied set does not match, and nothing else would
	// show that to a person who reads the decision.
	for _, path := range f.Document.Truncated {
		warnings = append(warnings, fmt.Sprintf(
			"the fact %s of %s is empty: the fact document was above %d bytes", path, u.unit, MaxFactDocumentBytes,
		))
	}

	return warnings, nil
}

// filledByService reports whether the service fills the group g itself, so no
// producer can give it.
func filledByService(g Group) bool {
	return slices.Contains([]Group{
		GroupPrincipal, GroupSource, GroupUnit, GroupOperation, GroupDocument, GroupState,
	}, g)
}

// producerChange returns the copy of c that one producer gets, with the path
// sets of its unit. A producer that writes into it changes neither the record,
// nor the groups that the engine reads, nor the input of another producer.
func producerChange(c Change, sets []PathSet) Change {
	c.Units = slices.Clone(c.Units)
	c.PathSets = slices.Clone(sets)
	c.Subject.GroupIDs = slices.Clone(c.Subject.GroupIDs)

	if c.Subject.Job != nil {
		job := *c.Subject.Job
		job.Units = slices.Clone(job.Units)
		c.Subject.Job = &job
	}

	for i := range c.PathSets {
		c.PathSets[i].Globs = slices.Clone(c.PathSets[i].Globs)
	}

	return c
}

// produceGroup sets the group g of f from its producer. A group with a flag
// whose producer is missing or fails keeps its zero value, so it is not
// available, and a failure gives a warning. A group with no flag then fails
// the evaluation: nothing in the document could say that its value is not
// known. The names of the external checks are the exception: a server with no
// producer runs no check, so each of its sets is empty. The log has the cause
// of a failure, and no error and no warning has it.
func (s *Service) produceGroup(ctx context.Context, c Change, i int, g Group, f *Facts) (string, error) {
	at := slices.IndexFunc(s.producers, func(p Producer) bool { return p != nil && p.Group() == g })
	if at < 0 {
		// Defense in depth: each group of the points of a change but the external
		// checks has a flag now. This check stays, so that a new group with no flag
		// cannot reach a gate with a value that nobody made.
		if !g.HasAvailable() && g != GroupExternalChecks {
			return "", &factsError{
				unit: i, cause: CauseNoProducer,
				err: fmt.Errorf("%w: this server has no producer of the facts %s", ErrUnavailable, g),
			}
		}

		return "", nil
	}

	var made Facts

	err := s.producers[at].Produce(ctx, c, i, &made)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", fmt.Errorf("facts %s: %w", g, ctxErr)
	}

	if err == nil && g == GroupPaths {
		err = checkPathFacts(made.Paths, c.PathSets)
	}

	if err == nil {
		setGroup(f, g, &made)

		return "", nil
	}

	s.log.WarnContext(ctx, "a producer of gate facts failed",
		slog.String("group", string(g)), slog.String("change", cleanText(c.Ref.ID)),
		slog.String("error", cleanText(err.Error())))

	if !g.HasAvailable() {
		return "", &factsError{
			unit: i, cause: CauseProducerFailed,
			err: fmt.Errorf("%w: the producer of the facts %s failed", ErrUnavailable, g),
		}
	}

	cause := "the producer failed"
	if errors.Is(err, ErrFactsNoAnswer) {
		cause = fmt.Sprintf("the %s storage did not answer", g)
	}

	return fmt.Sprintf("%s.* facts of %s are not available: %s", g, c.Units[i], cause), nil
}

// producedGroup is one group of facts that a producer made.
type producedGroup struct {
	// known is false for a group whose producer did not set its flag.
	known bool
	// keep copies the group into the facts of the evaluation.
	keep func()
}

// setGroup copies the group g of made into f, and nothing else. A group whose
// producer did not set the flag keeps its zero value in f, so no partial value
// of a producer stays. The service fills the groups that are not in the table.
func setGroup(f *Facts, g Group, made *Facts) {
	groups := map[Group]producedGroup{
		GroupChange:         {known: made.Change.Available, keep: func() { f.Change = made.Change }},
		GroupExternalChecks: {known: true, keep: func() { f.ExternalChecks = made.ExternalChecks }},
		GroupPlan:           {known: made.Plan.Available, keep: func() { f.Plan = made.Plan }},
		GroupCost:           {known: made.Cost.Available, keep: func() { f.Cost = made.Cost }},
		GroupBudget:         {known: made.Budget.Available, keep: func() { f.Budget = made.Budget }},
		GroupDrift:          {known: made.Drift.Available, keep: func() { f.Drift = made.Drift }},
		GroupResourcePolicy: {
			known: made.ResourcePolicy.Available, keep: func() { f.ResourcePolicy = made.ResourcePolicy },
		},
		GroupQuota:      {known: made.Quota.Available, keep: func() { f.Quota = made.Quota }},
		GroupDependents: {known: made.Dependents.Available, keep: func() { f.Dependents = made.Dependents }},
		GroupPaths:      {known: made.Paths.Available, keep: func() { f.Paths = made.Paths }},
	}

	if p, ok := groups[g]; ok && p.known {
		p.keep()
	}
}

// noPaths returns a path record with false for each set.
func noPaths(sets []PathSet) map[ID]bool {
	out := make(map[ID]bool, len(sets))
	for i := range sets {
		out[sets[i].ID] = false
	}

	return out
}

// errPathFacts reports path facts that do not match the path sets of a unit.
var errPathFacts = errors.New("the path facts do not have one entry for each path set of the unit")

// checkPathFacts returns errPathFacts when p is available and one of its
// records lacks a set of sets or has another one. A gate would read a missing
// entry as an engine error and an extra one never, so both mean that the
// producer matched other path sets than those of the evaluation.
func checkPathFacts(p PathFacts, sets []PathSet) error {
	if !p.Available {
		return nil
	}

	for _, rec := range []map[ID]bool{p.Touches, p.Only} {
		if len(rec) != len(sets) {
			return errPathFacts
		}

		for i := range sets {
			if _, ok := rec[sets[i].ID]; !ok {
				return errPathFacts
			}
		}
	}

	return nil
}

// pathSetsOf returns the path sets of the scopes, ordered by ID. It returns
// ErrRuleFailed for two sets with one ID, because a gate names a set by its ID
// only.
//
// Defense in depth: the store refuses a new path set with the ID of one in a
// wider scope. This check does not rely on it: a unit that joins a collection,
// or a restored row, can still give one unit two sets with one ID.
func pathSetsOf(sets []PathSet, scopes []Scope) ([]PathSet, error) {
	out := make([]PathSet, 0, len(sets))

	for i := range sets {
		if slices.Contains(scopes, sets[i].Scope) {
			set := sets[i]
			set.Globs = slices.Clone(set.Globs)
			out = append(out, set)
		}
	}

	slices.SortFunc(out, func(a, b PathSet) int { return cmp.Compare(a.ID, b.ID) })

	for i := 1; i < len(out); i++ {
		if out[i].ID == out[i-1].ID {
			return nil, fmt.Errorf("%w: %s and %s each have a path set with the ID %s: delete one of them",
				ErrRuleFailed, out[i-1].Scope, out[i].Scope, out[i].ID)
		}
	}

	return out, nil
}

// pathSetVersions returns each path set of the units once, for the record.
func pathSetVersions(units []unitEval) []PathSetVersion {
	var out []PathSetVersion

	for i := range units {
		for j := range units[i].pathSets {
			set := &units[i].pathSets[j]

			v := PathSetVersion{Scope: set.Scope, ID: set.ID, Version: set.Version}
			if !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}

	return out
}

// schemaOfPathSets returns the schema of point for a unit or a gate that sees
// the path sets sets.
func schemaOfPathSets(point DecisionPoint, sets []PathSet) Schema {
	ids := make([]ID, 0, len(sets))
	for i := range sets {
		ids = append(ids, sets[i].ID)
	}

	return Schema{Version: schemaOf(point), PathSets: ids}
}

// schemaOfGate returns the schema of the gate g: the path sets of its own
// scope and of each wider scope. So a gate that names a path set of a
// narrower scope is not valid for any unit.
func (r *gateRun) schemaOfGate(g *Gate) Schema {
	for i := range r.units {
		u := &r.units[i]

		at := slices.Index(u.scopes, g.Scope)
		if at < 0 {
			continue
		}

		wider := u.scopes[:at+1]
		seen := slices.DeleteFunc(slices.Clone(u.pathSets), func(p PathSet) bool {
			return !slices.Contains(wider, p.Scope)
		})

		return schemaOfPathSets(r.change.Point, seen)
	}

	return schemaOfPathSets(r.change.Point, nil)
}

// factSet is a set of strings that fitDocument can empty.
type factSet struct {
	path   string
	values *[]string
}

// size returns the length of the members of the set.
func (s factSet) size() int {
	n := 0
	for _, v := range *s.values {
		n += len(v)
	}

	return n
}

// fitDocument returns the JSON form of f as a map. Above MaxFactDocumentBytes
// it empties the largest set of strings, and the next one, until the document
// fits, and names each emptied set in document.truncated. The counts and the
// path facts stay. It returns ErrLimit for a document that does not fit with
// each set empty.
func fitDocument(f *Facts) (map[string]any, error) {
	sets := []factSet{
		{path: "change.inputKeys", values: &f.Change.InputKeys},
		{path: "change.secretKeys", values: &f.Change.SecretKeys},
		{path: "paths.changed", values: &f.Paths.Changed},
		{path: "plan.resourceTypes", values: &f.Plan.ResourceTypes},
		{path: "dependents.units", values: &f.Dependents.Units},
	}

	slices.SortStableFunc(sets, func(a, b factSet) int { return cmp.Compare(b.size(), a.size()) })

	for {
		raw, err := json.Marshal(f)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
		}

		if len(raw) <= MaxFactDocumentBytes {
			var doc map[string]any
			if err = json.Unmarshal(raw, &doc); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
			}

			return doc, nil
		}

		if len(sets) == 0 || len(*sets[0].values) == 0 {
			return nil, fmt.Errorf("%w: the document is %d bytes, above %d", ErrLimit, len(raw), MaxFactDocumentBytes)
		}

		*sets[0].values = nil
		f.Document.Truncated = append(f.Document.Truncated, sets[0].path)
		sets = sets[1:]
	}
}
