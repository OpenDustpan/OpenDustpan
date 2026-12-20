package dustpan

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/stack"
)

// errGraceLoad reports a settings store that cannot load.
var errGraceLoad = errors.New("the settings load failed")

// graceStore is a setting.Store whose Load answers stored or err. The
// embedded nil store panics on any other method: the reader only loads.
type graceStore struct {
	setting.Store

	stored setting.Stored
	err    error
}

// Load implements setting.Store.
func (s graceStore) Load(context.Context, setting.Scope) (setting.Stored, error) {
	return s.stored, s.err
}

// graceService returns a settings service over store with the declaration
// of the grace setting.
func graceService(t *testing.T, store setting.Store) *setting.Service {
	t.Helper()

	registry, err := setting.NewRegistry([]setting.Declaration{supersededGraceDeclaration()})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}

	return setting.NewService(store, registry, nil, nil, nil)
}

// storedGrace returns a stored resource that holds value for the grace
// setting, as a row of another version or a hand edit can hold it.
func storedGrace(value string) setting.Stored {
	return setting.Stored{
		Values:   map[string]string{stack.SettingSupersededGraceMinutes: value},
		Revision: 1, Digest: "",
	}
}

// TestSupersededGraceOfFailsClosed sends a failed load and hostile stored
// values straight to the reader of the sweep, as if the check of the
// settings write had not run. A failed load is an error. A stored value that
// the declaration refuses reads as the default, as the settings layer shows
// it: never a grace below the floor.
func TestSupersededGraceOfFailsClosed(t *testing.T) {
	t.Parallel()

	failed := graceStore{Store: nil, stored: setting.Stored{Values: nil, Revision: 0, Digest: ""}, err: errGraceLoad}
	if grace, err := supersededGraceOf(graceService(t, failed))(t.Context()); !errors.Is(err, errGraceLoad) {
		t.Fatalf("reader with a failed load = %s, %v; want the load error", grace, err)
	}

	for _, value := range []string{"30", "0", "-60", "10081", "1h", "", "60.5", " 120"} {
		store := graceStore{Store: nil, stored: storedGrace(value), err: nil}

		grace, err := supersededGraceOf(graceService(t, store))(t.Context())
		if err != nil || grace != time.Hour {
			t.Errorf("reader with the stored value %q = %s, %v; want the default 1h0m0s", value, grace, err)
		}
	}
}

// TestSupersededGraceOfReadsTheSetting checks the default with no service,
// the default with no stored value, and a stored value.
func TestSupersededGraceOfReadsTheSetting(t *testing.T) {
	t.Parallel()

	empty := graceStore{Store: nil, stored: setting.Stored{Values: nil, Revision: 0, Digest: ""}, err: nil}

	for _, tc := range []struct {
		name string
		svc  *setting.Service
		want time.Duration
	}{
		{"no settings service", nil, time.Hour},
		{"no stored value", graceService(t, empty), time.Hour},
		{"a stored value", graceService(t, graceStore{Store: nil, stored: storedGrace("180"), err: nil}), 3 * time.Hour},
	} {
		got, err := supersededGraceOf(tc.svc)(t.Context())
		if err != nil || got != tc.want {
			t.Errorf("reader with %s = %s, %v; want %s", tc.name, got, err, tc.want)
		}
	}
}

// TestSupersededGraceDeclarationRefusesHostileValues sends hostile values
// straight to the check of the declaration, the layer of the settings write.
func TestSupersededGraceDeclarationRefusesHostileValues(t *testing.T) {
	t.Parallel()

	d := supersededGraceDeclaration()
	if d.Default != "60" || !d.Database || d.Apply != setting.ApplyLive || d.ReducesSecurity == nil {
		t.Fatalf("declaration = %+v, want the default 60, live, in the database layer, with a security rule", d)
	}

	for _, value := range []string{"", "0", "59", "10081", "60.0", "6e1", " 60", "+60", "060", "abc", "60\n"} {
		if err := d.Check(value); !errors.Is(err, stack.ErrSupersededGrace) {
			t.Errorf("Check(%q) = %v, want ErrSupersededGrace", value, err)
		}
	}

	if err := d.Check("180"); err != nil {
		t.Errorf("Check(180) = %v, want nil", err)
	}
}
