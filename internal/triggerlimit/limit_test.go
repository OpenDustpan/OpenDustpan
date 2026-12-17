package triggerlimit_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/triggerlimit"
)

func TestParseTriggerLimit(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "0", "-1", "01", "+1", "1 ", " 1", "1.5", "1e3", "9223372036854775808"} {
		if _, err := triggerlimit.Parse(raw); err == nil {
			t.Errorf("Parse(%q) succeeded, want a refusal", raw)
		}
	}
	for raw, want := range map[string]int{"1": 1, "20": triggerlimit.UnitDefault, "50": triggerlimit.SourceDefault, "123": 123} {
		if got, err := triggerlimit.Parse(raw); err != nil || got != want {
			t.Errorf("Parse(%q) = %d, %v, want %d, nil", raw, got, err, want)
		}
	}
}
