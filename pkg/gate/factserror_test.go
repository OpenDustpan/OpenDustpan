package gate_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// errReadDetail is the error of a store or of a unit source. No record may hold
// its text.
var errReadDetail = errors.New("secret detail of the read")

// failingUnits fails each read of the unit web.
type failingUnits struct{ swUnits }

func (u failingUnits) Unit(ctx context.Context, obj identity.Object) (gate.UnitInfo, error) {
	if strings.HasSuffix(obj.String(), "/web") {
		return gate.UnitInfo{Collection: "", Labels: nil}, errReadDetail
	}

	return u.swUnits.Unit(ctx, obj)
}

// isWeb reports whether the unit at index i of c is the unit web.
func isWeb(c gate.Change, i int) bool { return strings.HasSuffix(c.Units[i].String(), "/web") }

// failingWebProducer makes the facts of each unit of the change but web.
func failingWebProducer() fakeProducer {
	return fakeProducer{group: gate.GroupChange, fill: func(c gate.Change, i int, _ *gate.Facts) error {
		if isWeb(c, i) {
			return errProducer
		}

		return nil
	}}
}

// noFactsCase is one way in which the facts of a change of the units web and
// other cannot be made, with the cause of each unit in the record.
type noFactsCase struct {
	units     gate.UnitSource
	configErr error
	sameID    bool
	// bothFail tells that the unit other would fail too. The first unit of the
	// change then has the cause, whichever it is.
	bothFail  bool
	producers []gate.Producer
	wantErr   error
	web       gate.Cause
	other     gate.Cause
}

func noFactsCases(t *testing.T) map[string]noFactsCase {
	t.Helper()

	known := plannedUnits(t)
	long := fakeProducer{group: gate.GroupExternalChecks, fill: func(c gate.Change, i int, f *gate.Facts) error {
		if isWeb(c, i) {
			f.ExternalChecks.Failed = []string{strings.Repeat("c", gate.MaxFactDocumentBytes)}
		}

		return nil
	}}

	return map[string]noFactsCase{
		"unit not read": {
			units: failingUnits{
				known,
			},
			configErr: nil,
			sameID:    false,
			bothFail:  false,
			producers: []gate.Producer{changeProducer()},
			wantErr:   gate.ErrUnavailable,
			web:       gate.CauseUnitUnread,
			other:     gate.CauseAnotherUnit,
		},
		"unit not known": {
			units: swUnknownUnits{
				known,
			},
			configErr: nil,
			sameID:    false,
			bothFail:  true,
			producers: []gate.Producer{changeProducer()},
			wantErr:   gate.ErrUnavailable,
			web:       gate.CauseUnitUnknown,
			other:     gate.CauseAnotherUnit,
		},
		"gates not read": {
			units:     known,
			configErr: errReadDetail,
			sameID:    false,
			bothFail:  false,
			producers: []gate.Producer{changeProducer()},
			wantErr:   gate.ErrUnavailable,
			web:       gate.CauseGatesUnread,
			other:     gate.CauseGatesUnread,
		},
		"two path sets with one ID": {
			units: known, configErr: nil, sameID: true, bothFail: false, producers: []gate.Producer{changeProducer()},
			wantErr: gate.ErrRuleFailed, web: gate.CausePathSets, other: gate.CauseAnotherUnit,
		},
		"no producer": {
			units: known, configErr: nil, sameID: false, bothFail: true, producers: nil,
			wantErr: gate.ErrUnavailable, web: gate.CauseNoProducer, other: gate.CauseAnotherUnit,
		},
		"producer failed": {
			units:     known,
			configErr: nil,
			sameID:    false,
			bothFail:  false,
			producers: []gate.Producer{failingWebProducer()},
			wantErr:   gate.ErrUnavailable,
			web:       gate.CauseProducerFailed,
			other:     gate.CauseAnotherUnit,
		},
		"document above the limit": {
			units:     known,
			configErr: nil,
			sameID:    false,
			bothFail:  false,
			producers: []gate.Producer{changeProducer(), long},
			wantErr:   gate.ErrUnavailable,
			web:       gate.CauseDocumentLimit,
			other:     gate.CauseAnotherUnit,
		},
	}
}

// TestChangePlannedWithoutFactsWritesARecord proves that a change whose facts
// cannot be made is refused with a stored record: the result error, the cause of
// each unit, no fact document, no gate and no text of the error. The unit that
// fails is the first or the second unit of the change.
func TestChangePlannedWithoutFactsWritesARecord(t *testing.T) {
	t.Parallel()

	for name, tc := range noFactsCases(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkNoFacts(t, tc, []string{"web", "other"}, tc.web, tc.other)
		})

		t.Run(name+", second unit", func(t *testing.T) {
			t.Parallel()

			first, second := tc.other, tc.web
			if tc.bothFail {
				first, second = tc.web, tc.other
			}

			checkNoFacts(t, tc, []string{"other", "web"}, first, second)
		})
	}
}

// checkNoFacts evaluates a change of units and wants a refusal with a record
// that has causes.
func checkNoFacts(t *testing.T, tc noFactsCase, units []string, causes ...gate.Cause) {
	t.Helper()

	e := plannedEnv{newBreakGlassSWEnv(t, swSetup{
		log:   slog.New(slog.DiscardHandler),
		units: tc.units, engineErr: nil, checkErr: nil, kinds: fixedKind("production"),
		producers: tc.producers, breakGlass: nil, now: plannedNow,
		wrap: func(s *sqlite.Store) gate.Store {
			return &countingStore{Store: s, mu: sync.Mutex{}, snapshots: 0, fail: tc.configErr}
		},
	})}

	if tc.sameID {
		e.putPathSet(t, atUnit, "network")
		e.putPathSet(t, atCollection, "network")
	}

	_, err := e.svc.Evaluate(t.Context(), e.change(t, units...))

	refusal, ok := errors.AsType[*gate.RefusalError](err)
	if !ok || !errors.Is(err, tc.wantErr) {
		t.Fatalf("Evaluate() = %v, want a refusal with %v", err, tc.wantErr)
	}

	rec := e.onlyRecord(t)
	if refusal.Record != rec.ID || !strings.Contains(strings.Join(refusal.Messages, "\n"), string(tc.web)) {
		t.Errorf("refusal = %+v, want the record %s and the cause", refusal, rec.ID)
	}

	for _, hidden := range []string{errReadDetail.Error(), errProducer.Error()} {
		if strings.Contains(err.Error(), hidden) {
			t.Errorf("refusal %q holds the text of the error", err)
		}
	}

	checkNoFactsRecord(t, rec, causes...)
}

func checkNoFactsRecord(t *testing.T, rec gate.Record, causes ...gate.Cause) {
	t.Helper()

	if rec.Result != gate.ResultError || rec.AutoApply || rec.Change.ID == "" || rec.Subject != "alice" {
		t.Errorf("record = %+v, want the result error for the change of alice", rec)
	}

	got := make([]gate.Cause, 0, len(rec.Units))

	for i := range rec.Units {
		u := &rec.Units[i]
		got = append(got, u.Cause)

		if u.Result != gate.ResultError || len(u.Gates) != 0 || u.Digest != "" {
			t.Errorf("unit %s = %+v, want an error with no gate and no digest", u.Unit, u)
		}
	}

	if !slices.Equal(got, causes) {
		t.Errorf("causes = %q, want %q", got, causes)
	}

	checkRecordHides(t, rec, "secret detail", errProducer.Error(), `"facts"`)
}

// checkRecordHides checks that the JSON form of rec holds none of texts.
func checkRecordHides(t *testing.T, rec gate.Record, texts ...string) {
	t.Helper()

	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal the record: %v", err)
	}

	for _, hidden := range texts {
		if strings.Contains(string(raw), hidden) {
			t.Errorf("record %s holds %q", raw, hidden)
		}
	}
}

// TestChangePlannedWithoutFactsAndRecord gives a fence that lost its namespace,
// so the store does not take the record either. The change is refused, and the
// error names no record, because none exists.
func TestChangePlannedWithoutFactsAndRecord(t *testing.T) {
	t.Parallel()

	e := newPlannedEnv(t, nil)
	c := e.change(t, "web")
	c.Fence.FailoverVersion++

	if err := e.evaluateNoRecord(t.Context(), t, c); !errors.Is(err, gate.ErrUnavailable) {
		t.Fatalf("Evaluate() = %v, want ErrUnavailable", err)
	}

	if rs := e.plannedRecords(t); len(rs) != 0 {
		t.Fatalf("got %d records, want none", len(rs))
	}
}

// endingUnits ends the call at the first read of a unit, and fails that read.
type endingUnits struct {
	swUnits

	end context.CancelFunc
}

func (u endingUnits) Unit(context.Context, identity.Object) (gate.UnitInfo, error) {
	u.end()

	return gate.UnitInfo{Collection: "", Labels: nil}, errReadDetail
}

// TestChangePlannedWithoutFactsEndedCall has a call whose context ends while the
// server reads the unit. The change is refused with the error of the read, and
// the service does not try to write a record.
func TestChangePlannedWithoutFactsEndedCall(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	e := newPlannedEnvWith(t, endingUnits{swUnits: plannedUnits(t), end: cancel}, nil, nil)

	err := e.evaluateNoRecord(ctx, t, e.change(t, "web"))
	if !errors.Is(err, errReadDetail) || strings.Contains(err.Error(), "decision record") {
		t.Fatalf("Evaluate() = %v, want the error of the read, and no try to write a record", err)
	}

	if rs := e.plannedRecords(t); len(rs) != 0 {
		t.Fatalf("got %d records, want none", len(rs))
	}
}
