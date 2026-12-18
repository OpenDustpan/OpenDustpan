package session_test

import (
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

func TestKeyRotationSetting(t *testing.T) {
	t.Parallel()

	decls := session.KeyRotationSettingDeclarations()
	if len(decls) != 1 || decls[0].Key != session.SettingKeyRotationDays || decls[0].Default != "30" ||
		decls[0].Kind != setting.KindInt || !decls[0].Database {
		t.Fatalf("declaration = %+v", decls)
	}

	if !slices.ContainsFunc(session.SettingDeclarations(), func(d setting.Declaration) bool {
		return d.Key == session.SettingKeyRotationDays
	}) {
		t.Fatal("SettingDeclarations does not declare the rotation period")
	}

	checkValues(t, decls[0])

	if !decls[0].ReducesSecurity("7", "30") || decls[0].ReducesSecurity("30", "7") {
		t.Fatal("a longer period must reduce security, a shorter one must not")
	}
}

// checkValues checks the values that d accepts and refuses.
func checkValues(t *testing.T, d setting.Declaration) {
	t.Helper()

	for _, v := range []string{"1", "30", "7"} {
		if err := d.Check(v); err != nil {
			t.Fatalf("Check(%q) = %v", v, err)
		}
	}

	for _, v := range []string{"0", "31", "7.5", "x", "", "-1", "1e1"} {
		if err := d.Check(v); !errors.Is(err, session.ErrKeyRotationDays) {
			t.Fatalf("Check(%q) = %v, want %v", v, err, session.ErrKeyRotationDays)
		}
	}
}
