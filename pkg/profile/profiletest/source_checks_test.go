package profiletest_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

const (
	unitReads   = identity.ActionUnitRead
	outputReads = identity.ActionUnitReadOutputs

	// networkRef and appRef are the sources that the tests make.
	networkRef = "opentofu:acme/network"
	appRef     = "pulumi:acme/app/dev"
)

var errUnitsDown = errors.New("the inventory is down")

// memUnits finds the units of m for the profile service. A non-nil err is
// the answer of each call.
type memUnits struct {
	m   *mem
	err error
}

func (u memUnits) Unit(_ context.Context, ref identity.Object) (identity.Object, error) {
	return u.find(func(unit *memUnit) bool {
		return unit.object.String() == ref.String() && !unit.deleted
	})
}

func (u memUnits) StoredUnit(_ context.Context, stored identity.Object) (identity.Object, error) {
	return u.find(func(unit *memUnit) bool {
		o := unit.object

		return o.UnitID() == stored.UnitID() && o.Namespace() == stored.Namespace() && o.Tool() == stored.Tool()
	})
}

func (u memUnits) find(match func(*memUnit) bool) (identity.Object, error) {
	if u.err != nil {
		return identity.Object{}, u.err
	}

	u.m.mu.Lock()
	defer u.m.mu.Unlock()

	for id := range u.m.units {
		if unit := u.m.units[id]; unit != nil && match(unit) {
			return unit.object, nil
		}
	}

	return identity.Object{}, profile.ErrUnknownObject
}

// brokenActionAuthz answers errAuthorizerDown for one action.
type brokenActionAuthz struct {
	grantsFunc

	action identity.Action
}

func (b brokenActionAuthz) Authorize(
	ctx context.Context, p identity.Principal, a identity.Action, o identity.Object,
) error {
	if a == b.action {
		return errAuthorizerDown
	}

	return b.grantsFunc.Authorize(ctx, p, a, o)
}

// sourceFixture has a profile "app" with no block, two sources and the author
// "author", who holds the profile actions and no action on a source.
type sourceFixture struct {
	openFixture

	network, app identity.Object
}

func newSourceFixture(t *testing.T) sourceFixture {
	t.Helper()

	fx := newOpenFixture(t)
	fx.grants["author"] = []identity.Action{read, write, open}
	createOpenProfile(t, fx, "app", importDoc())

	f := sourceFixture{
		openFixture: fx,
		network:     fx.m.newUnit(t, "acme", "opentofu", "network"),
		app:         fx.m.newUnit(t, "acme", "pulumi", "app/dev"),
	}
	f.build(t, grantsFunc(fx.grants), f.units(nil))

	return f
}

// units is the option of a finder over the units of the store. A non-nil err
// is the answer of each call.
func (f *sourceFixture) units(err error) profile.Option {
	return profile.WithUnits(memUnits{m: f.m, err: err})
}

// build makes the service again, over the authorizer and the option units. A
// nil option is a server with no finder.
func (f *sourceFixture) build(t *testing.T, authz identity.Authorizer, units profile.Option) {
	t.Helper()

	svc, err := profile.NewService(profile.Config{
		Store: f.m, Namespaces: memNamespaces{m: f.m}, Sealer: scopedSealer{}, Audit: memAudit{m: f.m},
		Authorizer: authz, Sessions: memSessions{m: f.m}, Evaluator: stubEvaluator{}, Notifier: nil, Now: openNow,
		Retention: 0, Logger: nil,
	}, units)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	f.svc = svc
}

// allow gives the author the actions on the object ref alone.
func (f *sourceFixture) allow(ref string, actions ...identity.Action) {
	f.grants["author "+ref] = actions
}

func (f *sourceFixture) latest(t *testing.T) profile.Profile {
	t.Helper()

	p, err := f.m.Get(t.Context(), f.ns, profile.RefByName("app"))
	if err != nil {
		t.Fatalf("get app: %v", err)
	}

	return p
}

// storeRevision writes doc with units as the next revision of app, with no
// check of the service.
func (f *sourceFixture) storeRevision(t *testing.T, doc string, units ...profile.UnitRead) int {
	t.Helper()

	p := f.latest(t)
	e := auditTemplate()
	e.At, e.Namespace, e.Subject = epochTime(), f.ns, "admin"
	e.Action, e.Object = "profile:write", string(p.ID)

	r := profile.Revision{
		Profile: p.ID, Number: p.Latest + 1, Document: []byte(doc), SHA256: "", Author: "admin",
		CreatedAt: epochTime(), Reason: "", Reads: nil, Units: units, Retracted: nil,
	}

	_, err := f.m.Save(t.Context(), profile.Anchor{Namespace: f.ns, ID: p.ID, Latest: p.Latest}, r,
		f.m.namespaces[f.ns].Fence(), []audit.Entry{e})
	if err != nil {
		t.Fatalf("store revision %d: %v", r.Number, err)
	}

	return r.Number
}

// sourceEnd is the expected end of a write: its error, and the outcome and the
// source of its audit entry. No error means that the write succeeds.
type sourceEnd struct {
	err     error
	outcome audit.Outcome
	source  string
}

// check checks that the last write failed as want says and wrote one audit
// entry after the first before entries.
func (f *sourceFixture) check(t *testing.T, err error, before int, want sourceEnd) {
	t.Helper()

	if !errors.Is(err, want.err) {
		t.Fatalf("error = %v, want %v", err, want.err)
	}

	if n := len(f.m.entries[f.ns]); n != before+1 {
		t.Fatalf("audit entries = %d, want %d", n, before+1)
	}

	e := lastEntry(t, f.openFixture)
	named := slices.ContainsFunc(
		e.Changes,
		func(c audit.Change) bool { return c.Key == "source" && c.New == want.source },
	)

	if e.Outcome != want.outcome || e.Action != string(outputReads) || e.Subject != "author" || !named {
		t.Errorf("entry = %+v, want %s on %s with the outcome %s", e, outputReads, want.source, want.outcome)
	}
}

const bothSources = `{ net: { unit: "opentofu:acme/network", outputs: [a] }, App: { unit: "pulumi:acme/app/dev", outputs: [b] } }`

// TestSaveUnitOutputs sends a block to a create and to a save, with a check of
// the author on each source.
func TestSaveUnitOutputs(t *testing.T) {
	t.Parallel()

	doc := unitsOf(bothSources)

	for name, tc := range map[string]struct {
		setup func(t *testing.T, f *sourceFixture)
		want  sourceEnd
	}{
		"each source": {setup: nil, want: sourceEnd{err: nil, outcome: "", source: ""}},
		"no unit:read-outputs on one source": {
			setup: func(_ *testing.T, f *sourceFixture) { f.allow(networkRef, unitReads) },
			want:  sourceEnd{err: identity.ErrDenied, outcome: audit.OutcomeDenied, source: networkRef},
		},
		"a source that the author cannot see": {
			setup: func(_ *testing.T, f *sourceFixture) { f.allow(networkRef) },
			want:  sourceEnd{err: profile.ErrUnknownObject, outcome: audit.OutcomeDenied, source: networkRef},
		},
		"a source that does not exist": {
			setup: func(t *testing.T, f *sourceFixture) { t.Helper(); f.m.purgeUnit(t, f.network) },
			want:  sourceEnd{err: profile.ErrUnknownObject, outcome: audit.OutcomeDenied, source: networkRef},
		},
		"an inventory that fails": {
			setup: func(t *testing.T, f *sourceFixture) {
				t.Helper()
				f.build(t, grantsFunc(f.grants), f.units(errUnitsDown))
			},
			want: sourceEnd{err: errUnitsDown, outcome: audit.OutcomeFailure, source: appRef},
		},
		"a check of unit:read-outputs that fails": {
			setup: func(t *testing.T, f *sourceFixture) {
				t.Helper()
				f.build(t, brokenActionAuthz{grantsFunc: f.grants, action: outputReads}, f.units(nil))
			},
			want: sourceEnd{err: errAuthorizerDown, outcome: audit.OutcomeFailure, source: appRef},
		},
		"a check of unit:read-outputs that fails, on a source that the author cannot see": {
			setup: func(t *testing.T, f *sourceFixture) {
				t.Helper()
				f.allow(appRef)
				f.build(t, brokenActionAuthz{grantsFunc: f.grants, action: outputReads}, f.units(nil))
			},
			want: sourceEnd{err: errAuthorizerDown, outcome: audit.OutcomeFailure, source: appRef},
		},
		"a check of unit:read that fails": {
			setup: func(t *testing.T, f *sourceFixture) {
				t.Helper()
				f.allow(appRef)
				f.build(t, brokenActionAuthz{grantsFunc: f.grants, action: unitReads}, f.units(nil))
			},
			want: sourceEnd{err: errAuthorizerDown, outcome: audit.OutcomeFailure, source: appRef},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newSourceFixture(t)
			f.allow(networkRef, unitReads, outputReads)
			f.allow(appRef, unitReads, outputReads)

			if tc.setup != nil {
				tc.setup(t, &f)
			}

			f.checkCreate(t, doc, tc.want)
			f.checkSave(t, doc, tc.want)
		})
	}
}

// checkCreate sends doc to a create of the author.
func (f *sourceFixture) checkCreate(t *testing.T, doc string, want sourceEnd) {
	t.Helper()

	before := len(f.m.entries[f.ns])
	_, r, err := f.svc.Create(t.Context(), openActor("author"), f.ns, newProfileInput("new", doc, ""))

	if want.err == nil {
		f.wantSources(t, r, err)

		return
	}

	f.check(t, err, before, want)

	if _, err = f.m.Get(t.Context(), f.ns, profile.RefByName("new")); !errors.Is(err, profile.ErrNotFound) {
		t.Errorf("profile after a refused create: %v, want ErrNotFound", err)
	}
}

// checkSave sends doc to a save of the author.
func (f *sourceFixture) checkSave(t *testing.T, doc string, want sourceEnd) {
	t.Helper()

	before := len(f.m.entries[f.ns])
	r, err := saveAs(t, f.openFixture, "author", "app", doc)

	if want.err == nil {
		f.wantSources(t, r, err)

		return
	}

	f.check(t, err, before, want)

	if p := f.latest(t); p.Latest != 1 {
		t.Errorf("newest revision after a refused save = %d, want 1", p.Latest)
	}
}

// wantSources checks that r and the stored revision have both sources, in the
// order of the bytes of the key.
func (f *sourceFixture) wantSources(t *testing.T, r profile.Revision, err error) {
	t.Helper()

	if err != nil {
		t.Fatalf("write with both sources: %v", err)
	}

	want := []profile.UnitRead{
		{Block: "net", Key: "App", Unit: f.app}, {Block: "net", Key: "net", Unit: f.network},
	}

	stored, err := f.m.Revision(t.Context(), f.ns, r.Profile, profile.At{Number: r.Number, Tag: ""})
	if err != nil || !slices.Equal(r.Units, want) || !slices.Equal(stored.Units, want) {
		t.Errorf("sources = %+v, stored %+v, %v, want %+v", r.Units, stored.Units, err, want)
	}
}

// TestSaveUnitOutputsHidesASource compares the answer and the audit entry for
// a source that does not exist with those for one that the author cannot see.
func TestSaveUnitOutputsHidesASource(t *testing.T) {
	t.Parallel()

	texts, entries := make([]string, 0, 2), make([]string, 0, 2)

	for _, gone := range []bool{false, true} {
		f := newSourceFixture(t)
		if gone {
			f.m.purgeUnit(t, f.network)
		}

		_, err := saveAs(t, f.openFixture, "author", "app", unitReadOf(goodUnit, "[a]"))
		if !errors.Is(err, profile.ErrUnknownObject) || errors.Is(err, identity.ErrDenied) {
			t.Fatalf("save with gone = %t: %v, want ErrUnknownObject only", gone, err)
		}

		e := lastEntry(t, f.openFixture)
		texts, entries = append(texts, err.Error()), append(entries, string(e.Outcome)+e.Action)
	}

	if texts[0] != texts[1] || entries[0] != entries[1] {
		t.Errorf("answers = %q, entries = %q, want no difference", texts, entries)
	}
}

// TestUnitOutputsRefusalAnswersTheFaultOfItsEntry refuses a save and a rollback of a
// block that reads a source, while the audit store is down. The answer is the fault
// with no text of the refusal, and the server logs and counts the lost entry.
func TestUnitOutputsRefusalAnswersTheFaultOfItsEntry(t *testing.T) {
	t.Parallel()

	f := newSourceFixture(t)
	old := f.storeRevision(t, unitReadOf(goodUnit, "[a]"), profile.UnitRead{Block: "net", Key: "core", Unit: f.network})
	newest := f.storeRevision(t, importDoc())

	logs, lost := &syncBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}, &atomic.Int64{}
	f.svc = rebuildOpenService(t, f.openFixture, func(c *profile.Config) {
		c.Logger = slog.New(slog.NewTextHandler(logs, nil))
	}, profile.WithUnits(memUnits{m: f.m, err: nil}), profile.WithLostRefusalCount(func() { lost.Add(1) }))

	refuse := func() [2]error {
		_, save := saveAs(t, f.openFixture, "author", "app", unitReadOf(goodUnit, "[a]"))
		_, rollback := f.rollback(t, newest, old)

		return [2]error{save, rollback}
	}

	// The save names a source that nobody can see, and the rollback has a stored one
	// that the caller cannot read.
	sentinels, want := [2]error{profile.ErrUnknownObject, identity.ErrDenied}, refuse()

	f.m.failAppend = true

	for i, got := range refuse() {
		if !errors.Is(want[i], sentinels[i]) || got == nil || errors.Is(got, sentinels[i]) ||
			!errors.Is(got, errAppend) || strings.Contains(got.Error(), want[i].Error()) {
			t.Errorf("answer %d = %v, want only the fault of the audit store", i, got)
		}
	}

	if n := lost.Load(); n != 2 {
		t.Errorf("lost entries = %d, want 2", n)
	}

	checkWarning(t, logs.String())
}

// vanishingNamespace is a finder that finds no unit and deletes the namespace.
type vanishingNamespace struct{ memUnits }

func (v vanishingNamespace) Unit(ctx context.Context, ref identity.Object) (identity.Object, error) {
	v.m.mu.Lock()
	delete(v.m.namespaces, ref.Namespace())
	v.m.mu.Unlock()

	return v.memUnits.Unit(ctx, ref)
}

// TestUnitOutputsRefusalAnswersTheFaultOfItsFence shows the same for a namespace that
// goes away before the entry.
func TestUnitOutputsRefusalAnswersTheFaultOfItsFence(t *testing.T) {
	t.Parallel()

	f := newSourceFixture(t)
	f.m.purgeUnit(t, f.network)
	f.build(t, grantsFunc(f.grants), profile.WithUnits(vanishingNamespace{memUnits{m: f.m, err: nil}}))

	_, err := saveAs(t, f.openFixture, "author", "app", unitReadOf(goodUnit, "[a]"))
	if err == nil || errors.Is(err, profile.ErrUnknownObject) || !errors.Is(err, namespace.ErrNotFound) {
		t.Errorf("error = %v, want the fault of the missing namespace, not the refusal", err)
	}
}

// TestUnitOutputsWithoutAPort shows that a server that finds no stack and no
// workspace refuses a save and a rollback of a block.
func TestUnitOutputsWithoutAPort(t *testing.T) {
	t.Parallel()

	f := newSourceFixture(t)
	f.allow(networkRef, unitReads, outputReads)
	old := f.storeRevision(t, unitReadOf(goodUnit, "[a]"), profile.UnitRead{Block: "net", Key: "core", Unit: f.network})
	newest := f.storeRevision(t, importDoc())
	f.build(t, grantsFunc(f.grants), nil)

	before := len(f.m.entries[f.ns])

	_, err := saveAs(t, f.openFixture, "author", "app", unitReadOf(goodUnit, "[a]"))
	if !errors.Is(err, profile.ErrProvider) || len(f.m.entries[f.ns]) != before+1 {
		t.Errorf("save error = %v with %d entries, want ErrProvider with 1", err, len(f.m.entries[f.ns])-before)
	}

	_, err = f.rollback(t, newest, old)
	if !errors.Is(err, profile.ErrProvider) || len(f.m.entries[f.ns]) != before+2 {
		t.Errorf("rollback error = %v with %d entries, want ErrProvider with 2", err, len(f.m.entries[f.ns])-before)
	}

	if e := lastEntry(t, f.openFixture); e.Outcome != audit.OutcomeFailure ||
		e.Action != string(identity.ActionUnitReadOutputs) {
		t.Errorf("entry = %s %s, want a failure of unit:read-outputs", e.Action, e.Outcome)
	}

	if _, err := saveAs(t, f.openFixture, "author", "app", importDoc()); err != nil {
		t.Errorf("save with no block: %v", err)
	}
}

func (f *sourceFixture) rollback(t *testing.T, base, to int) (profile.Revision, error) {
	t.Helper()

	_, r, err := f.svc.Rollback(t.Context(), openActor("author"),
		profile.Target{Namespace: f.ns, Ref: profile.RefByName("app")}, base, to)

	return r, err
}

// renameNetwork gives the source network another name. Its ID stays.
func (f *sourceFixture) renameNetwork(t *testing.T) {
	t.Helper()

	renamed, err := identity.UnitObject("opentofu", "acme", "renamed")
	if err != nil {
		t.Fatalf("unit reference: %v", err)
	}

	unit := f.m.units[f.network.UnitID()]
	if unit == nil {
		t.Fatalf("the store has no unit %s", f.network)
	}

	unit.object = renamed.WithUnitID(f.network.UnitID())
}

// TestRollbackUnitOutputs rolls back to a revision with one stored source. The
// check uses the stable ID of the source, and never the name in the text.
func TestRollbackUnitOutputs(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		setup   func(t *testing.T, f *sourceFixture)
		want    error
		outcome audit.Outcome
	}{
		"a source that the person can read": {
			setup: func(_ *testing.T, f *sourceFixture) { f.allow(networkRef, outputReads) },
			want:  nil, outcome: "",
		},
		"no unit:read-outputs": {
			setup: func(_ *testing.T, f *sourceFixture) { f.allow(networkRef, unitReads) },
			want:  identity.ErrDenied, outcome: audit.OutcomeDenied,
		},
		"a source that the person cannot see": {
			setup: nil, want: identity.ErrDenied, outcome: audit.OutcomeDenied,
		},
		"a source that was made again": {
			setup: func(t *testing.T, f *sourceFixture) {
				t.Helper()
				f.m.purgeUnit(t, f.network)
				f.m.newUnit(t, "acme", "opentofu", "network")
			},
			want: nil, outcome: "",
		},
		"a deleted source that the person can read": {
			setup: func(t *testing.T, f *sourceFixture) {
				t.Helper()
				f.allow(networkRef, outputReads)
				f.m.deleteUnit(t, f.network)
			},
			want: nil, outcome: "",
		},
		"a deleted source with no unit:read-outputs": {
			// A restore brings it back with its ID.
			setup: func(t *testing.T, f *sourceFixture) { t.Helper(); f.m.deleteUnit(t, f.network) },
			want:  identity.ErrDenied, outcome: audit.OutcomeDenied,
		},
		"a source with a new name": {
			// The person can read the old name, and not the unit that had it.
			setup: func(t *testing.T, f *sourceFixture) {
				t.Helper()
				f.allow(networkRef, outputReads)
				f.renameNetwork(t)
			},
			want: identity.ErrDenied, outcome: audit.OutcomeDenied,
		},
		"an inventory that fails": {
			setup: func(t *testing.T, f *sourceFixture) {
				t.Helper()
				f.allow(networkRef, outputReads)
				f.build(t, grantsFunc(f.grants), f.units(errUnitsDown))
			},
			want: errUnitsDown, outcome: audit.OutcomeFailure,
		},
		"a check that fails": {
			setup: func(t *testing.T, f *sourceFixture) {
				t.Helper()
				f.build(t, brokenActionAuthz{grantsFunc: f.grants, action: outputReads}, f.units(nil))
			},
			want: errAuthorizerDown, outcome: audit.OutcomeFailure,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newSourceFixture(t)
			source := profile.UnitRead{Block: "net", Key: "core", Unit: f.network}
			old := f.storeRevision(t, unitReadOf(goodUnit, "[a]"), source)
			newest := f.storeRevision(t, importDoc())

			if tc.setup != nil {
				tc.setup(t, &f)
			}

			before := len(f.m.entries[f.ns])
			r, err := f.rollback(t, newest, old)

			if tc.want == nil {
				if err != nil || !slices.Equal(r.Units, []profile.UnitRead{source}) {
					t.Errorf("Rollback = %+v, %v, want the source %+v", r.Units, err, source)
				}

				return
			}

			f.check(t, err, before, sourceEnd{err: tc.want, outcome: tc.outcome, source: networkRef})

			if p := f.latest(t); p.Latest != newest {
				t.Errorf("newest revision after a refused rollback = %d, want %d", p.Latest, newest)
			}
		})
	}
}

// checkStoredEntry checks that the last entry says that the text of revision number is
// not valid.
func checkStoredEntry(t *testing.T, f openFixture, name string, number int) {
	t.Helper()

	e := lastEntry(t, f)
	if e.Version != strconv.Itoa(number) || e.Reason != "refused: the document or one of its reads is not valid" {
		t.Errorf("%s: entry with version %q and reason %q, want revision %d", name, e.Version, e.Reason, number)
	}
}

// TestRollbackRefusesATextWithNoSource rolls back to revisions whose stored
// sources are not those of the text, as a save of an older server wrote them.
func TestRollbackRefusesATextWithNoSource(t *testing.T) {
	t.Parallel()

	f := newSourceFixture(t)
	f.allow(networkRef, outputReads)
	f.allow(appRef, outputReads)

	core := profile.UnitRead{Block: "net", Key: "core", Unit: f.network}

	badText := map[string]bool{
		"units from an expression": true, "with from an expression": true, "units as a list": true,
		"no with": true, "a flag on the block": true, "use from an expression": true,
	}

	for name, tc := range map[string]struct {
		doc   string
		units []profile.UnitRead
	}{
		"another unit":             {unitReadOf(goodUnit, "[a]"), []profile.UnitRead{{Block: "net", Key: "core", Unit: f.app}}},
		"units from an expression": {blockOf("use: outputs/opendustpan", `with: { units: "${values.u}" }`), nil},
		"with from an expression":  {blockOf("use: outputs/opendustpan", `with: "${values.u}"`), nil},
		"units as a list":          {blockOf("use: outputs/opendustpan", "with: { units: [a] }"), nil},
		"no with":                  {blockOf("use: outputs/opendustpan"), nil},
		"a flag on the block": {
			blockOf("use: outputs/opendustpan", "allowUntrustedPreviews: true", "with: { units: "+bothSources+" }"), nil,
		},
		"use from an expression": {blockOf(`use: "${'outputs/opendustpan'}"`), nil},
		"no source":              {unitReadOf(goodUnit, "[a]"), nil},
		"one of two":             {unitsOf(bothSources), []profile.UnitRead{{Block: "net", Key: "net", Unit: f.network}}},
		"another key":            {unitReadOf(goodUnit, "[a]"), []profile.UnitRead{{Block: "net", Key: "Core", Unit: f.network}}},
		"another block":          {unitReadOf(goodUnit, "[a]"), []profile.UnitRead{{Block: "x", Key: "core", Unit: f.network}}},
		"no block":               {importDoc(), []profile.UnitRead{core}},
		"another provider":       {strings.ReplaceAll(unitReadOf(goodUnit, "[a]"), "outputs/", "login/"), []profile.UnitRead{core}},
	} {
		old := f.storeRevision(t, tc.doc, tc.units...)
		newest := f.storeRevision(t, importDoc())

		before := len(f.m.entries[f.ns])

		_, err := f.rollback(t, newest, old)
		if !errors.Is(err, profile.ErrInvalid) {
			t.Errorf("%s: rollback error = %v, want ErrInvalid", name, err)

			continue
		}

		// The caller did not send the text, so the refusal has an entry too.
		if badText[name] {
			checkStoredEntry(t, f.openFixture, name, old)

			n := len(f.m.entries[f.ns])
			if n != before+1 || !strings.Contains(err.Error(), "a rule for new documents") {
				t.Errorf("%s: %d new audit entries and the error %v, want one and the rule", name, n-before, err)
			}

			continue
		}

		if n := len(f.m.entries[f.ns]); n != before+1 || lastEntry(t, f.openFixture).Outcome != audit.OutcomeFailure {
			t.Errorf("%s: %d new audit entries, want one with the outcome failure", name, n-before)
		}
	}
}

// blockOf returns a document with one block of the lines.
func blockOf(lines ...string) string {
	return "schemaVersion: 1\nproviders:\n  net:\n    " + strings.Join(lines, "\n    ") + "\n"
}

// TestSaveRefusesAnExpressionInUse shows that a save finds each block that reads
// outputs: an expression in use would hide one.
func TestSaveRefusesAnExpressionInUse(t *testing.T) {
	t.Parallel()

	f := newSourceFixture(t)

	_, err := saveAs(t, f.openFixture, "author", "app", blockOf(`use: "${'outputs/opendustpan'}"`))
	if !errors.Is(err, profile.ErrInvalid) || !strings.Contains(err.Error(), "providers.net.use") {
		t.Errorf("save error = %v, want ErrInvalid with the path providers.net.use", err)
	}
}

// TestRollbackChecksEachSource denies one source of two at a time.
func TestRollbackChecksEachSource(t *testing.T) {
	t.Parallel()

	for denied, allowed := range map[string]string{networkRef: appRef, appRef: networkRef} {
		f := newSourceFixture(t)
		f.allow(allowed, outputReads)

		old := f.storeRevision(t, unitsOf(bothSources),
			profile.UnitRead{Block: "net", Key: "App", Unit: f.app},
			profile.UnitRead{Block: "net", Key: "net", Unit: f.network})
		newest := f.storeRevision(t, importDoc())

		before := len(f.m.entries[f.ns])
		_, err := f.rollback(t, newest, old)
		f.check(t, err, before, sourceEnd{err: identity.ErrDenied, outcome: audit.OutcomeDenied, source: denied})
	}
}
