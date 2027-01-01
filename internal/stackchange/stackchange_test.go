package stackchange_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/stackchange"
	"opendustpan.org/opendustpan/pkg/stack"
)

// states holds the stored deployments of one stack: the index is the version
// minus one, and the last one is the current state.
type states []string

// CheckImport refuses what is not a JSON object.
func (states) CheckImport(in stack.CheckpointInput) error {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(in.Deployment, &doc); err != nil {
		return stack.ErrInvalidUpdate
	}

	return nil
}

func (s states) StoredState(
	_ context.Context, ref stack.Ref, version int64, reserve func(int64) error,
) (stack.Checkpoint, error) {
	var cp stack.Checkpoint

	if version == 0 {
		version = int64(len(s))
	}

	if version < 1 || version > int64(len(s)) {
		return cp, stack.ErrNoState
	}

	if reserve != nil {
		if err := reserve(1); err != nil {
			return cp, err
		}
	}

	cp.Ref, cp.Deployment = ref, []byte(s[version-1])
	cp.Digest = sha256.Sum256(cp.Deployment)

	return cp, nil
}

// reader returns a reader of a stack with the stored deployments.
func reader(t *testing.T, stored ...string) stackchange.Reader {
	t.Helper()

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatal(err)
	}

	return stackchange.Reader{States: states(stored), Ref: ref, Reserve: nil}
}

// importOf returns the input of an import of deployment.
func importOf(deployment string) stack.CheckpointInput {
	return stack.CheckpointInput{
		Features: nil, Deployment: []byte(deployment), SchemaVersion: 3, Sequence: 0, Invalid: false,
	}
}

// resourcesDoc returns a deployment with the entries as its resources.
func resourcesDoc(entries ...string) string {
	return `{"manifest":{},"resources":[` + strings.Join(entries, ",") + `]}`
}

// TestReadImportChange checks the count and the removed URNs of an import, and
// that a URN with fewer live resources counts as removed.
func TestReadImportChange(t *testing.T) {
	t.Parallel()

	const (
		a    = `{"urn":"urn:a","type":"t"}`
		b    = `{"urn":"urn:b","type":"t","inputs":{"urn":"urn:z","delete":true}}`
		aOld = `{"urn":"urn:a","type":"t","delete":true}`
	)

	tests := []struct {
		name, current, next string
		count               int64
		removed             []string
	}{
		{"the first state removes nothing", "", resourcesDoc(a, b), 2, nil},
		{"the same state removes nothing", resourcesDoc(a, b), resourcesDoc(b, a), 2, nil},
		{"a URN that is gone", resourcesDoc(b, a), resourcesDoc(a), 1, []string{"urn:b"}},
		{"no resources", resourcesDoc(b, a), `{"resources":null}`, 0, []string{"urn:a", "urn:b"}},
		{"no member resources", resourcesDoc(a), `{}`, 0, []string{"urn:a"}},
		{"a resource that now waits for its delete", resourcesDoc(a), resourcesDoc(aOld), 1, []string{"urn:a"}},
		{
			"a resource that now waits for its replacement", resourcesDoc(a),
			resourcesDoc(`{"urn":"urn:a","pendingReplacement":true}`), 1,
			[]string{"urn:a"},
		},
		{"an old resource next to the live one is gone", resourcesDoc(a, aOld), resourcesDoc(a), 1, []string{"urn:a"}},
		{"an old resource stays", resourcesDoc(a, aOld), resourcesDoc(aOld, a), 2, nil},
		{"a mark that is false or null", resourcesDoc(a), resourcesDoc(
			`{"urn":"urn:a","delete":false,"pendingReplacement":null}`,
		), 1, nil},
		{
			"member names in another case",
			resourcesDoc(a),
			`{"Resources":[{"URN":"urn:a","Delete":true}]}`,
			1,
			[]string{"urn:a"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stored []string
			if tc.current != "" {
				stored = []string{tc.current}
			}

			got, err := reader(t, stored...).Import(t.Context(), importOf(tc.next))
			if err != nil {
				t.Fatalf("Import() = %v", err)
			}

			if got.Resources != tc.count || !slices.Equal(got.Removed, tc.removed) {
				t.Errorf("change = %+v, want %d resources and %q removed", got, tc.count, tc.removed)
			}

			if (got.Current == "") != (tc.current == "") || got.Source.Digest != [sha256.Size]byte{} {
				t.Errorf("change = %+v, want a current state only for a stack with state", got)
			}
		})
	}
}

// nested returns a JSON array that nests depth levels.
func nested(depth int) string {
	return strings.Repeat("[", depth) + strings.Repeat("]", depth)
}

// hostileDeployments are the deployments that a client or a damaged store can
// give and whose resources the server must not guess.
func hostileDeployments() map[string]struct {
	body string
	want error
} {
	many := strings.Repeat(`{"urn":"u"},`, stackchange.MaxResources) + `{"urn":"u"}`

	return map[string]struct {
		body string
		want error
	}{
		"resources two times": {
			`{"resources":[{"urn":"urn:a"}],"resources":[]}`, stackchange.ErrUnreadable,
		},
		"resources two times in another case": {
			`{"resources":[{"urn":"urn:a"}],"RESOURCES":[]}`, stackchange.ErrUnreadable,
		},
		"a urn two times": {
			resourcesDoc(`{"urn":"urn:a","Urn":"urn:b"}`), stackchange.ErrUnreadable,
		},
		"a delete mark two times": {
			resourcesDoc(`{"urn":"urn:a","delete":true,"delete":false}`), stackchange.ErrUnreadable,
		},
		"a delete mark that is a text": {
			resourcesDoc(`{"urn":"urn:a","delete":"true"}`), stackchange.ErrUnreadable,
		},
		"an empty urn": {resourcesDoc(`{"urn":""}`), stackchange.ErrUnreadable},
		"a deep value": {
			resourcesDoc(`{"urn":"urn:a","inputs":` + nested(stack.MaxStateDepth) + `}`),
			stack.ErrStateBound,
		},
		"a deep other value": {`{"other":` + nested(stack.MaxStateDepth+1) + `}`, stack.ErrStateBound},
		"too many resources": {`{"resources":[` + many + `]}`, stackchange.ErrTooManyResources},
	}
}

// TestReadChangeFailsClosed proves that the read gives no change for a new
// state and for a stored state whose resources it cannot count for sure, and
// that the error holds no value of the state.
func TestReadChangeFailsClosed(t *testing.T) {
	t.Parallel()

	for name, tc := range hostileDeployments() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			check := func(which string, got stackchange.Change, err error) {
				t.Helper()

				if !errors.Is(err, tc.want) || got.Resources != 0 || got.Removed != nil || got.Current != "" {
					t.Errorf("%s: change = %+v, %v, want no change and %v", which, got, err, tc.want)
				}

				if err != nil && strings.Contains(err.Error(), "urn:a") {
					t.Errorf("%s: the error holds a value of the state: %v", which, err)
				}
			}

			got, err := reader(t).Import(t.Context(), importOf(tc.body))
			check("new state", got, err)

			got, err = reader(t, tc.body).Import(t.Context(), importOf(`{}`))
			check("current state", got, err)

			got, err = reader(t, tc.body, `{}`).Restore(t.Context(), 1)
			check("restored state", got, err)
		})
	}
}

// TestReadRestoreChange proves that a restore compares the version with the
// current state, and that the change names the version and holds no state.
func TestReadRestoreChange(t *testing.T) {
	t.Parallel()

	one, two := resourcesDoc(`{"urn":"urn:a"}`), resourcesDoc(`{"urn":"urn:b"}`)
	r := reader(t, one, two)

	got, err := r.Restore(t.Context(), 1)
	if err != nil || got.Resources != 1 || !slices.Equal(got.Removed, []string{"urn:b"}) {
		t.Fatalf("Restore(1) = %+v, %v, want 1 resource and urn:b removed", got, err)
	}

	if got.Current != stack.StateDigestOf(sha256.Sum256([]byte(two))) ||
		got.Source.Digest != sha256.Sum256([]byte(one)) || got.Source.Deployment != nil {
		t.Errorf("Restore(1) = %+v, want the digests of both states and no deployment", got)
	}

	for _, version := range []int64{-1, 0, 3} {
		if got, err = r.Restore(t.Context(), version); !errors.Is(err, stack.ErrNoState) {
			t.Errorf("Restore(%d) = %+v, %v, want ErrNoState", version, got, err)
		}
	}
}

// TestReadChangeAtTheDepthBound proves that the bound is exact: a state of
// stack.MaxStateDepth levels still gives the change.
func TestReadChangeAtTheDepthBound(t *testing.T) {
	t.Parallel()

	body := `{"other":` + nested(stack.MaxStateDepth) + `}`
	if _, err := reader(t).Import(t.Context(), importOf(body)); err != nil {
		t.Fatalf("a state of %d levels: %v", stack.MaxStateDepth, err)
	}
}

// TestReadImportChangeRefusesWhatTheImportRefuses proves that an input that the
// import refuses gives the error of the import.
func TestReadImportChangeRefusesWhatTheImportRefuses(t *testing.T) {
	t.Parallel()

	if _, err := reader(t).Import(t.Context(), importOf(`[]`)); !errors.Is(err, stack.ErrInvalidUpdate) {
		t.Errorf("change of an array = %v, want ErrInvalidUpdate", err)
	}
}

// TestReadChangeStopsWithItsContext proves that a canceled request ends the
// read, and that the error is not the one of an unreadable state.
func TestReadChangeStopsWithItsContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := reader(t).Import(ctx, importOf(`{}`))
	if !errors.Is(err, context.Canceled) || errors.Is(err, stackchange.ErrUnreadable) {
		t.Fatalf("change after a cancel = %v, want the error of the context", err)
	}
}

// errFull is the error of a budget that has no room.
var errFull = errors.New("full")

// TestReadChangeStopsAtAFullBudget proves that the read hands its budget to the
// read of each stored state, and that a refusal gives no change.
func TestReadChangeStopsAtAFullBudget(t *testing.T) {
	t.Parallel()

	calls, room := 0, 0

	r := reader(t, `{}`, `{}`)
	r.Reserve = func(int64) error {
		calls++

		if calls > room {
			return errFull
		}

		return nil
	}

	for _, room = range []int{0, 1} {
		calls = 0

		if got, err := r.Restore(t.Context(), 1); !errors.Is(err, errFull) || got.Removed != nil {
			t.Errorf("Restore with room for %d states = %+v, %v, want the error of the budget", room, got, err)
		}
	}
}

// TestReasonOfAReadThatFails proves that the reason names the state and the rule,
// that it tells a person what to do when the content is not there, and that it
// never holds the text of another error or a value of the state.
func TestReasonOfAReadThatFails(t *testing.T) {
	t.Parallel()

	const (
		hidden = `{"resources":[{"urn":"urn:a\u200b"}]}`
		broken = `{"resources":[{"urn":"urn:a\ufffd"}]}`
	)

	full := reader(t, `{}`)
	full.Reserve = func(int64) error { return errFull }

	_, source := full.Restore(t.Context(), 1)
	_, current := full.Import(t.Context(), importOf(`{}`))
	_, unseen := reader(t, hidden).Import(t.Context(), importOf(`{}`))
	_, damaged := reader(t, broken).Import(t.Context(), importOf(`{}`))

	for _, tc := range []struct {
		err  error
		want string
	}{
		{source, "the new state: the server cannot get its content. Try again. "},
		{current, "the current state: the server cannot get its content. Try again. "},
		{unseen, "the current state: the server cannot read the resources of the state: the write removes"},
		{damaged, "the current state: the server cannot read the resources of the state: the write removes"},
	} {
		why, ok := errors.AsType[*stackchange.StateError](tc.err)
		if !ok || !strings.HasPrefix(why.Reason(), tc.want) || strings.Contains(why.Reason(), errFull.Error()) ||
			strings.Contains(why.Reason(), "urn:a") {
			t.Errorf("reason of %v, want %q", tc.err, tc.want)
		}
	}

	// A write that keeps the resource removes nothing, so it goes on.
	if _, err := reader(t, hidden).Import(t.Context(), importOf(hidden)); err != nil {
		t.Errorf("an import that keeps the resource = %v, want no error", err)
	}
}
