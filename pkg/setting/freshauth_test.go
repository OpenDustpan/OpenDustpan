package setting_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/setting"
)

// TestFreshAuthEnabledDefault checks that freshAuthEnabled is a boolean of the
// installation with the effective default false, and that its effective value
// shows the default as its source.
func TestFreshAuthEnabledDefault(t *testing.T) {
	t.Parallel()

	reg, err := setting.NewRegistry([]setting.Declaration{setting.FreshAuthEnabledDeclaration()})
	if err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}

	d, ok := reg.Lookup(setting.LevelInstallation, setting.SettingFreshAuthEnabled)
	if !ok {
		t.Fatalf("Lookup(%q) found no declaration", setting.SettingFreshAuthEnabled)
	}

	if d.Kind != setting.KindBool || d.Level != setting.LevelInstallation || !d.Database {
		t.Fatalf("declaration = kind %q level %q database %v, want a bool of the installation in the database",
			d.Kind, d.Level, d.Database)
	}

	item := setting.Effective(d, nil, nil)
	if item.Value != "false" || item.Source != setting.SourceDefault {
		t.Fatalf("effective value = %q from %q, want \"false\" from the default", item.Value, item.Source)
	}
}

// TestFreshAuthOnHostileValues checks that only the exact texts "true" and
// "false" are values of freshAuthEnabled. Each other text, for example the
// value of a restored row that strconv.ParseBool reads as off, returns an
// error and reads as on, so the step stays required.
func TestFreshAuthOnHostileValues(t *testing.T) {
	t.Parallel()

	if on, err := setting.FreshAuthOn("true"); err != nil || !on {
		t.Fatalf(`FreshAuthOn("true") = %v, %v, want true, nil`, on, err)
	}

	if on, err := setting.FreshAuthOn("false"); err != nil || on {
		t.Fatalf(`FreshAuthOn("false") = %v, %v, want false, nil`, on, err)
	}

	for _, value := range []string{
		"0", "f", "F", "False", "FALSE", "1", "t", "T", "True", "TRUE", "", " false", "false ", "false\n", "no", "off",
	} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()

			on, err := setting.FreshAuthOn(value)
			if !errors.Is(err, setting.ErrInvalidValue) {
				t.Fatalf("FreshAuthOn(%q) error = %v, want ErrInvalidValue", value, err)
			}

			if !on {
				t.Fatalf("FreshAuthOn(%q) = off, want on (fail closed)", value)
			}
		})
	}
}

// TestFreshAuthEnabledReducesSecurity checks that turning the setting off is a
// weaker change, and that turning it on is not.
func TestFreshAuthEnabledReducesSecurity(t *testing.T) {
	t.Parallel()

	d := setting.FreshAuthEnabledDeclaration()
	if d.ReducesSecurity == nil {
		t.Fatal("ReducesSecurity = nil, want a function")
	}

	tests := []struct {
		name     string
		old, new string
		want     bool
	}{
		{name: "on to off reduces security", old: "true", new: "false", want: true},
		{name: "off to on does not reduce security", old: "false", new: "true", want: false},
		{name: "on to on does not reduce security", old: "true", new: "true", want: false},
		{name: "restored 0 to off reduces security", old: "0", new: "false", want: true},
		{name: "restored FALSE to off reduces security", old: "FALSE", new: "false", want: true},
		{name: "on to 0 does not count as off", old: "true", new: "0", want: false},
		{name: "on to F does not count as off", old: "true", new: "F", want: false},
		{name: "on to False does not count as off", old: "true", new: "False", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := d.ReducesSecurity(tt.old, tt.new); got != tt.want {
				t.Fatalf("ReducesSecurity(%q, %q) = %v, want %v", tt.old, tt.new, got, tt.want)
			}
		})
	}
}
