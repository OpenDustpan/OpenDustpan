package mfa_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/setting"
)

func declarationOf(t *testing.T, key string) *setting.Declaration {
	t.Helper()

	all := mfa.SettingDeclarations()
	for i := range all {
		if all[i].Key == key {
			return &all[i]
		}
	}

	t.Fatalf("no declaration of %s", key)

	return nil
}

func TestSettingDefaultsAreOff(t *testing.T) {
	t.Parallel()

	got, err := mfa.ParsePolicy(declarationOf(t, mfa.SettingEnabled).Default,
		declarationOf(t, mfa.SettingRequireForAll).Default, declarationOf(t, mfa.SettingEnrollmentGraceDays).Default)
	if err != nil || got.Enabled || got.RequireForAll || got.EnrollmentGraceDays != 0 {
		t.Fatalf("policy of the defaults = %+v, %v; want everything off", got, err)
	}
}

// TestRequireForAllIsRefused proves that no layer of the settings takes the
// value that locks out each person with no factor.
func TestRequireForAllIsRefused(t *testing.T) {
	t.Parallel()

	d := declarationOf(t, mfa.SettingRequireForAll)

	if err := d.CheckValue("true"); !errors.Is(err, setting.ErrInvalidValue) {
		t.Errorf("true = %v, want ErrInvalidValue", err)
	}

	if err := d.CheckValue("false"); err != nil {
		t.Errorf("false = %v, want no error", err)
	}
}

func TestParsePolicyFailsClosed(t *testing.T) {
	t.Parallel()

	for name, in := range map[string][3]string{
		"enabled empty":        {"", "false", "0"},
		"enabled another case": {"False", "false", "0"},
		"enabled a number":     {"0", "false", "0"},
		"require not boolean":  {"true", "no", "0"},
		"grace negative":       {"true", "false", "-1"},
		"grace over the limit": {"true", "false", "15"},
		"grace empty":          {"true", "false", ""},
		"grace a fraction":     {"true", "false", "1.5"},
	} {
		got, err := mfa.ParsePolicy(in[0], in[1], in[2])
		if !errors.Is(err, mfa.ErrInvalid) || !got.Enabled || !got.RequireForAll || got.EnrollmentGraceDays != 0 {
			t.Errorf("%s: policy = %+v, %v; want the strict policy with ErrInvalid", name, got, err)
		}
	}
}

func TestSettingsThatReduceSecurity(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		key, old, next string
		want           bool
	}{
		{mfa.SettingEnabled, "true", "false", true},
		{mfa.SettingEnabled, "true", "", true},
		{mfa.SettingEnabled, "broken", "false", true},
		{mfa.SettingEnabled, "true", "true", false},
		{mfa.SettingEnabled, "false", "true", false},
		{mfa.SettingRequireForAll, "true", "false", true},
		{mfa.SettingRequireForAll, "false", "true", false},
		{mfa.SettingEnrollmentGraceDays, "0", "1", true},
		{mfa.SettingEnrollmentGraceDays, "broken", "0", true},
		{mfa.SettingEnrollmentGraceDays, "7", "3", false},
	} {
		if got := declarationOf(t, tc.key).ReducesSecurity(tc.old, tc.next); got != tc.want {
			t.Errorf("%s from %q to %q reduces security = %t, want %t", tc.key, tc.old, tc.next, got, tc.want)
		}
	}

	check := declarationOf(t, mfa.SettingEnrollmentGraceDays).Check
	if check("14") != nil || check("15") == nil || check("-1") == nil {
		t.Error("the check of the grace does not hold the range 0 to 14")
	}
}
