package exprtext_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/exprtext"
)

func TestBlankQuoted(t *testing.T) {
	t.Parallel()

	for source, want := range map[string]string{
		`values.a + "values.b"`:      `values.a +           `,
		`values["db-host"].port`:     `values["db-host"].port`,
		`"it\"s // no" + values.a`:   `              + values.a`,
		"`/* text */` + values.a":    `             + values.a`,
		`values.a / values.b * 2`:    `values.a / values.b * 2`,
		`"https://" + values.host`:   `           + values.host`,
		"values[ 'a' ] + `a``b` + c": "values[ 'a' ] +        + c",
	} {
		if got, err := exprtext.BlankQuoted(source); err != nil || got != want {
			t.Errorf("BlankQuoted(%q) = %q, %v, want %q", source, got, err, want)
		}
	}
}

// TestBlankQuotedRefusesUnclearText sends each text that can hide a name.
func TestBlankQuotedRefusesUnclearText(t *testing.T) {
	t.Parallel()

	for _, source := range []string{
		"/* it's */ values.a",
		"values.a // it's",
		"values.a /**/",
		"/*",
		"`\\` + values.a + ``",
		"values[`\\`]",
	} {
		if got, err := exprtext.BlankQuoted(source); !errors.Is(err, exprtext.ErrUnclear) || got != "" {
			t.Errorf("BlankQuoted(%q) = %q, %v, want ErrUnclear", source, got, err)
		}
	}
}
