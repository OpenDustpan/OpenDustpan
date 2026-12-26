package triggers_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// errSettings is a failure of the settings store that no answer may show.
var errSettings = errors.New("settings store text")

// fakeSettings is a triggers.SettingsReader with one record for each unit.
type fakeSettings struct {
	mu     sync.Mutex
	record *unitsettings.Settings
	err    error
	reads  int
}

func (f *fakeSettings) Get(_ context.Context, unit identity.Object) (unitsettings.Settings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.reads++

	if f.err != nil {
		return unitsettings.Settings{}, f.err
	}

	// Like the store, a read needs the reference with the stable unit ID.
	if unit.UnitID() == "" {
		return unitsettings.Settings{}, unitsettings.ErrInvalid
	}

	if f.record == nil {
		return unitsettings.Settings{}, unitsettings.ErrNotFound
	}

	return *f.record, nil
}

func (f *fakeSettings) set(directory string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var record unitsettings.Settings

	record.CodeLocation.Directory = directory
	f.record, f.err = &record, err
}

func (f *fakeSettings) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.reads
}

// pathsAnswer is the part of a trigger document that holds the paths.
type pathsAnswer struct {
	ID          string   `json:"id"`
	Paths       []string `json:"paths"`
	PathsOrigin string   `json:"pathsOrigin"`
}

const pushBody = `{"kind":"review-request-push"}`

func wantPaths(t *testing.T, what string, got pathsAnswer, origin string, paths ...string) {
	t.Helper()

	if !slices.Equal(got.Paths, paths) || got.PathsOrigin != origin {
		t.Errorf("%s = %q from %q, want %q from %q", what, got.Paths, got.PathsOrigin, paths, origin)
	}
}

// TestPushAnswerShowsTheEffectivePaths proves that an answer never shows an
// empty filter: a trigger with none shows the directory of the unit settings,
// and it follows a later change of that directory.
func TestPushAnswerShowsTheEffectivePaths(t *testing.T) {
	t.Parallel()

	r := fullRig(t)

	code, body, _ := do(t, r, http.MethodPost, basePath, pushBody)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", code, body)
	}

	wantPaths(t, "paths of a unit with no settings", decode[pathsAnswer](t, body), "built-in-default", ".")

	r.settings.set("stacks/net", nil)

	_, body, _ = do(t, r, http.MethodGet, basePath+"/trg-1", "")
	wantPaths(t, "paths of a unit with a directory", decode[pathsAnswer](t, body), "unit", "stacks/net")

	for _, empty := range []string{`,"paths":[]`, `,"paths":null`, ""} {
		code, body, _ = do(t, r, http.MethodPut, basePath+"/trg-1", `{"kind":"review-request-push"`+empty+`}`)
		if code != http.StatusOK {
			t.Fatalf("replace with %q = %d %s, want 200", empty, code, body)
		}

		wantPaths(t, "paths after a replace with "+empty, decode[pathsAnswer](t, body), "unit", "stacks/net")
	}

	code, body, _ = do(t, r, http.MethodPut, basePath+"/trg-1",
		`{"kind":"review-request-push","paths":["modules/**","stacks/net"]}`)
	if code != http.StatusOK {
		t.Fatalf("replace = %d %s, want 200", code, body)
	}

	wantPaths(t, "own paths", decode[pathsAnswer](t, body), "trigger", "modules/**", "stacks/net")
}

func TestOtherKindsHaveNoPaths(t *testing.T) {
	t.Parallel()

	r := fullRig(t)

	code, body, _ := do(t, r, http.MethodPost, basePath, `{"kind":"schedule","frequency":{"preset":"daily"}}`)
	if code != http.StatusCreated || strings.Contains(body, "paths") {
		t.Errorf("create a schedule = %d %s, want 201 and no paths", code, body)
	}

	code, body, _ = do(t, r, http.MethodPost, basePath,
		`{"kind":"schedule","frequency":{"preset":"daily"},"paths":["net"]}`)
	if code != http.StatusBadRequest || !strings.Contains(body, "trigger.invalid") {
		t.Errorf("create a schedule with paths = %d %s, want 400 trigger.invalid", code, body)
	}

	if n := r.settings.count(); n != 0 {
		t.Errorf("a schedule read the unit settings %d times, want 0", n)
	}
}

// TestSaveRefusesHostilePaths sends each pattern to the route. The answer names
// the pattern, and the server saves nothing.
func TestSaveRefusesHostilePaths(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ name, paths, named string }{
		{"parent", `["../x"]`, "../x"},
		{"absolute", `["/x"]`, "/x"},
		{"empty", `[""]`, "clean relative path"},
		{"second is bad", `["net","a/../../x"]`, "a/../../x"},
		{"twice", `["net","net"]`, "twice"},
		{"line break", `["net\nother"]`, "clean relative path"},
		{"too many", `["` + strings.Repeat(`a","`, 64) + `b"]`, "at most 64"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := fullRig(t)

			code, body, _ := do(t, r, http.MethodPost, basePath, `{"kind":"review-request-push","paths":`+tt.paths+`}`)
			if code != http.StatusBadRequest || !strings.Contains(body, "trigger.invalid") ||
				!strings.Contains(body, tt.named) {
				t.Errorf("create = %d %s, want 400 trigger.invalid that holds %q", code, body, tt.named)
			}

			if r.store.writes != 0 {
				t.Errorf("a refused save wrote %d triggers", r.store.writes)
			}
		})
	}
}

// TestSaveRefusesTextThatADecodeWouldChange sends bytes that the JSON decoder
// replaces. The server refuses the body and never stores another pattern.
func TestSaveRefusesTextThatADecodeWouldChange(t *testing.T) {
	t.Parallel()

	for name, pattern := range map[string]string{"bad byte": "a\xffb", "lone surrogate": `a\ud800b`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := fullRig(t)

			code, body, _ := do(t, r, http.MethodPost, basePath,
				`{"kind":"review-request-push","paths":["`+pattern+`"]}`)
			if code != http.StatusBadRequest || !strings.Contains(body, "request.body-invalid") || r.store.writes != 0 {
				t.Errorf("create = %d %s with %d writes, want 400 request.body-invalid and none", code, body,
					r.store.writes)
			}
		})
	}
}

// TestSaveTakesTheLongestPaths sends the most patterns of the greatest length:
// the bound of the body does not refuse what the bounds of the paths allow.
func TestSaveTakesTheLongestPaths(t *testing.T) {
	t.Parallel()

	r := fullRig(t)
	patterns := make([]string, trigger.MaxPaths)

	for i := range patterns {
		patterns[i] = fmt.Sprintf("%0*d", trigger.MaxPathPatternBytes, i)
	}

	code, body, _ := do(t, r, http.MethodPost, basePath,
		`{"kind":"review-request-push","paths":["`+strings.Join(patterns, `","`)+`"]}`)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", code, body)
	}

	wantPaths(t, "the longest paths", decode[pathsAnswer](t, body), "trigger", patterns...)
}

// TestFailedSettingsReadRefusesTheSave proves that the server reads the settings
// before it saves: a caller never gets a failure for a trigger that it changed.
// A trigger with its own paths does not use the settings, so it still saves and
// the list still answers.
func TestFailedSettingsReadRefusesTheSave(t *testing.T) {
	t.Parallel()

	const ownPaths = `{"kind":"review-request-push","paths":["net"]}`

	r := fullRig(t)
	r.settings.set("", errSettings)

	refused := func(method, path string) {
		t.Helper()

		writes := r.store.writes

		code, body, _ := do(t, r, method, path, pushBody)
		if code != http.StatusInternalServerError || strings.Contains(body, errSettings.Error()) {
			t.Errorf("%s = %d %s, want 500 with no text of the store", method, code, body)
		}

		if r.store.writes != writes {
			t.Errorf("%s with a failed settings read wrote a trigger", method)
		}
	}

	refused(http.MethodPost, basePath)

	code, body, _ := do(t, r, http.MethodPost, basePath, ownPaths)
	if code != http.StatusCreated {
		t.Fatalf("create with own paths = %d %s, want 201", code, body)
	}

	refused(http.MethodPut, basePath+"/trg-1")

	if code, body, _ = do(t, r, http.MethodGet, basePath, ""); code != http.StatusOK {
		t.Errorf("list = %d %s, want 200", code, body)
	}
}

// TestListReadsTheSettingsOnce bounds the reads of a list.
func TestListReadsTheSettingsOnce(t *testing.T) {
	t.Parallel()

	r := fullRig(t)

	for range 3 {
		if code, body, _ := do(t, r, http.MethodPost, basePath, pushBody); code != http.StatusCreated {
			t.Fatalf("create = %d %s, want 201", code, body)
		}
	}

	before := r.settings.count()

	code, body, _ := do(t, r, http.MethodGet, basePath, "")
	if code != http.StatusOK || strings.Count(body, `"paths":["."]`) != 3 {
		t.Fatalf("list = %d %s, want 3 triggers with their paths", code, body)
	}

	if n := r.settings.count() - before; n != 1 {
		t.Errorf("the list read the unit settings %d times, want 1", n)
	}
}
