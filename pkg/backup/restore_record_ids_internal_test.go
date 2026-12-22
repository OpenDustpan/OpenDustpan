package backup

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// stagedOperation returns an operation whose stage step stored fields and a
// valid staging area.
func stagedOperation(t *testing.T, fields map[string]any) durable.Operation {
	t.Helper()

	area, err := NewStagingArea(MintRestoreID(), 1)
	if err != nil {
		t.Fatalf("staging area: %v", err)
	}

	fields["area"] = area.String()

	result, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the stage result: %v", err)
	}

	var op durable.Operation

	op.Steps = []durable.StepRecord{{Name: RestoreStepStage, Result: result, DoneAt: time.Time{}}}

	return op
}

// errLiveReached says that a step went on to the live store.
var errLiveReached = errors.New("the step reached the live store")

// reachedLive is a live store that no step may reach. The embedded interface
// is nil: a call that needs another method panics.
type reachedLive struct {
	RestoreLive
}

// RestoreMaintenanceEntered is the first call of the enter step.
func (reachedLive) RestoreMaintenanceEntered(context.Context, RestoreID) (bool, error) {
	return false, errLiveReached
}

// CountRestoreSwap is the first call of the swap step.
func (reachedLive) CountRestoreSwap(context.Context, durable.StepFence, RestoreID, []audit.Entry) (int, error) {
	return 0, errLiveReached
}

// TestStageWithoutRecordIDsStopsEachStep proves that each step between the
// stage and the change of the live data refuses alone a stage result that does
// not have the wrapper IDs of the staged records. An enter or a swap step that
// goes on gets errLiveReached.
func TestStageWithoutRecordIDsStopsEachStep(t *testing.T) {
	t.Parallel()

	var (
		svc RestoreService
		in  restoreInput
	)

	svc.live = reachedLive{RestoreLive: nil}
	svc.now = func() time.Time { return time.Time{} }

	for name, fields := range map[string]map[string]any{
		"the form of an earlier version":        {"wrapperIDs": []string{"kek-1"}},
		"the earlier form with an empty list":   {"wrapperIDs": []string{}},
		"no list":                               {},
		"a list that is null":                   {"recordWrapperIDs": nil},
		"a null list with the earlier list too": {"recordWrapperIDs": nil, "wrapperIDs": []string{"kek-1"}},
	} {
		sc := durable.StepContext{Operation: stagedOperation(t, fields)}

		for step, run := range map[string]restoreStepFunc{
			RestoreStepCheck: svc.stepCheck, RestoreStepEnterMaintenance: svc.stepEnter, RestoreStepSwap: svc.stepSwap,
		} {
			_, err := run(t.Context(), sc, in)
			if !errors.Is(err, errNoRecordIDs) || !permanentRestoreError(err) ||
				sanitizeRestoreError(err) != errNoRecordIDs.Error() {
				t.Errorf("%s with %s: err = %v, want the permanent refusal with its text", step, name, err)
			}
		}
	}

	st, _, err := stageResultOf(stagedOperation(t, map[string]any{"recordWrapperIDs": []string{}}))
	if err != nil {
		t.Fatalf("stage result: %v", err)
	}

	if ids, err := st.recordIDs(); err != nil || len(ids) != 0 {
		t.Errorf("record IDs of an empty list = %v, %v, want an empty list", ids, err)
	}
}

// TestEncodeStageResultAlwaysHasTheRecordIDs proves that the stage stores a
// list also when the records name no wrapper.
func TestEncodeStageResultAlwaysHasTheRecordIDs(t *testing.T) {
	t.Parallel()

	var (
		in     restoreInput
		area   StagingArea
		pinned pinnedManifest
		dev    devRun
	)

	for _, wrappers := range [][]string{nil, {}, {"kek-1"}} {
		out, err := encodeStageResult(in, area, pinned, wrappers, &dev)
		if err != nil {
			t.Fatalf("encode the stage result: %v", err)
		}

		var got stageResult
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("decode the stage result: %v", err)
		}

		if ids, err := got.recordIDs(); err != nil || !slices.Equal(ids, wrappers) {
			t.Errorf("record IDs of %v = %v, %v, want the same IDs", wrappers, ids, err)
		}
	}
}

// itemKeyFile is a KeyPeeker over item keys only.
type itemKeyFile struct {
	ns      namespace.ID
	records []secret.ItemKey
	err     error
}

// PeekPortableKey implements KeyPeeker.
func (itemKeyFile) PeekPortableKey(
	context.Context, PortableOpener, PortableFile, string,
) (secret.WrappedKey, error) {
	var none secret.WrappedKey

	return none, ErrNoDataKey
}

// VisitPortableItemKeys implements KeyPeeker.
func (f itemKeyFile) VisitPortableItemKeys(
	_ context.Context, _ PortableOpener, _ []PortableFile, _ string, visit func(ns namespace.ID, record secret.ItemKey),
) error {
	for _, record := range f.records {
		visit(f.ns, record)
	}

	return f.err
}

// TestOpenItemKeyWithoutACopy proves the answer for item keys that the backup
// holds no copy of: only a damaged list that names each of them lets the
// restore go on.
func TestOpenItemKeyWithoutACopy(t *testing.T) {
	t.Parallel()

	ns := namespace.NewID()

	var (
		records []secret.ItemKey
		damaged []DamagedBlob
	)

	for range 2 {
		var record secret.ItemKey

		record.ID = secret.NewItemKeyID()
		record.Ref.Kind = secret.ItemKindPlan
		record.Blob = secret.ItemKeyBlobInfo{Version: 1, Size: 60, MD5: [16]byte{1}, Attempt: "abcdefghij0123456789"}

		key, err := secret.ItemKeyBlobKey(ns, record)
		if err != nil {
			t.Fatalf("item key blob key: %v", err)
		}

		var entry DamagedBlob

		entry.Key = key.String()
		records, damaged = append(records, record), append(damaged, entry)
	}

	// withKind returns the records with the kind of the second one changed.
	withKind := func(kind secret.ItemKind) []secret.ItemKey {
		out := slices.Clone(records)
		out[1].Ref.Kind = kind

		return out
	}

	isCorrupt := func(err error) bool { return errors.Is(err, ErrCorrupt) && permanentRestoreError(err) }
	errRead := errors.New("read failed")

	for _, tc := range []struct {
		name    string
		records []secret.ItemKey
		damaged []DamagedBlob
		readErr error
		want    int64
		wantErr func(error) bool
	}{
		{
			name: "each one is damaged", records: records, damaged: damaged, readErr: nil, want: 2,
			wantErr: func(err error) bool { return err == nil },
		},
		{
			name: "one is the key of an event log", records: withKind(secret.ItemKindState), damaged: damaged,
			readErr: nil, want: 2, wantErr: func(err error) bool { return err == nil },
		},
		{
			name: "one is the key of a job log", records: withKind(secret.ItemKindJobLog), damaged: damaged,
			readErr: nil, want: 2, wantErr: func(err error) bool { return err == nil },
		},
		{
			name: "one has another kind", records: withKind("checkpoint"), damaged: damaged,
			readErr: nil, want: 0, wantErr: isCorrupt,
		},
		{
			name: "one has no kind", records: withKind(""), damaged: damaged,
			readErr: nil, want: 0, wantErr: isCorrupt,
		},
		{
			name: "one is in no list", records: records, damaged: damaged[:1], readErr: nil, want: 0,
			wantErr: func(err error) bool {
				missing, ok := errors.AsType[*MissingObjectError](err)

				return ok && missing != nil && missing.Key.String() == "blobs/"+damaged[1].Key
			},
		},
		{
			name: "no record", records: nil, damaged: damaged, readErr: nil, want: 0,
			wantErr: func(err error) bool { return errors.Is(err, ErrNoDataKey) },
		},
		{
			name: "a read that fails", records: records, damaged: damaged, readErr: errRead, want: 0,
			wantErr: func(err error) bool { return errors.Is(err, errRead) && !permanentRestoreError(err) },
		},
	} {
		var check backupKeyCheck

		check.peeker = itemKeyFile{ns: ns, records: tc.records, err: tc.readErr}
		check.manifest.Damaged = tc.damaged
		check.key = namedWrapper("kek-1")

		got, err := check.openItemKey(t.Context(), nil)
		if !tc.wantErr(err) || got.ItemKeys != tc.want {
			t.Errorf("%s: unproven key = %+v, %v, want a count of %d", tc.name, got, err, tc.want)
		}
	}
}

// TestFindItemKeysSkipsADamagedOne proves that the check opens an item key that
// the backup holds, also when an item key with a damaged blob comes first.
func TestFindItemKeysSkipsADamagedOne(t *testing.T) {
	t.Parallel()

	ns := namespace.NewID()

	var (
		records [2]secret.ItemKey
		keys    [2]string
	)

	for i := range records {
		records[i].ID = secret.NewItemKeyID()
		records[i].Blob = secret.ItemKeyBlobInfo{
			Version: 1, Size: 60, MD5: [16]byte{1}, Attempt: "abcdefghij0123456789",
		}

		key, err := secret.ItemKeyBlobKey(ns, records[i])
		if err != nil {
			t.Fatalf("item key blob key: %v", err)
		}

		keys[i] = key.String()
	}

	var (
		check   backupKeyCheck
		damaged DamagedBlob
		held    ManifestBlob
	)

	damaged.Key, held.Key = keys[0], keys[1]
	check.peeker = itemKeyFile{ns: ns, records: records[:], err: nil}
	check.manifest.Damaged = []DamagedBlob{damaged}
	check.manifest.Blobs = []ManifestBlob{held}
	check.key = namedWrapper("kek-1")

	found, err := check.findItemKeys(t.Context(), nil)
	if err != nil || found.record.ID != records[1].ID || found.notHeld != 1 || found.missing != "" {
		t.Errorf("item keys = %+v, %v, want the record %s and one damaged", found, err, records[1].ID)
	}
}

// namedWrapper is a wrapper that has only an ID.
type namedWrapper string

// ID implements secret.Wrapper.
func (w namedWrapper) ID() string { return string(w) }

// Wrap implements secret.Wrapper.
func (namedWrapper) Wrap(context.Context, []byte, []byte) ([]byte, error) {
	return nil, secret.ErrDecrypt
}

// Unwrap implements secret.Wrapper.
func (namedWrapper) Unwrap(context.Context, []byte, []byte) ([]byte, error) {
	return nil, secret.ErrDecrypt
}

// TestKeyNotProvenSaysWhatToDo proves that the warning tells the operator to
// open an old item before a copy of the key goes away.
func TestKeyNotProvenSaysWhatToDo(t *testing.T) {
	t.Parallel()

	warning, ok := WarningFor(WarnKeyNotProven)
	if !ok {
		t.Fatal("the warning has no text")
	}

	for _, want := range []string{"compared only the ID", "old plan or an old job log", "before you delete another copy of the key"} {
		if !strings.Contains(warning.Text, want) {
			t.Errorf("the warning %q does not say %q", warning.Text, want)
		}
	}
}
