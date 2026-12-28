package unitsettings_test

import (
	"bytes"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

const testProfile = "prf-0000000000000000000000000000000a"

func fromProfile(t *testing.T) unitsettings.Settings {
	t.Helper()

	s := validSettings(t)
	s.Execution = unitsettings.Execution{Source: job.SourceProfile, Profile: testProfile}

	return s
}

// TestExecutionRefusesBadSelectors sends each bad selector to Validate, to the encoder and,
// as a stored record, to the decoder. Each layer refuses it alone.
func TestExecutionRefusesBadSelectors(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		selector unitsettings.Execution
		doc      string
	}{
		"unknown source": {
			unitsettings.Execution{Source: "repository", Profile: ""}, `{"execution":{"source":"repository"}}`,
		},
		"profile with no source": {
			unitsettings.Execution{Source: "", Profile: testProfile}, `{"execution":{"profile":"` + testProfile + `"}}`,
		},
		"profile with the default source": {
			unitsettings.Execution{Source: job.SourceDefault, Profile: testProfile},
			`{"execution":{"source":"default","profile":"` + testProfile + `"}}`,
		},
		"source with no profile": {
			unitsettings.Execution{Source: job.SourceProfile, Profile: ""}, `{"execution":{"source":"profile"}}`,
		},
		"name in place of the ID": {
			unitsettings.Execution{Source: job.SourceProfile, Profile: "aws-prod"},
			`{"execution":{"source":"profile","profile":"aws-prod"}}`,
		},
		"ID that leaves its collection": {
			unitsettings.Execution{Source: job.SourceProfile, Profile: "prf-a/../b"},
			`{"execution":{"source":"profile","profile":"prf-a/../b"}}`,
		},
		"ID with a line break": {
			unitsettings.Execution{Source: job.SourceProfile, Profile: "prf-a\nb"},
			`{"execution":{"source":"profile","profile":"prf-a\nb"}}`,
		},
		"field of another version": {
			unitsettings.Execution{Source: "rules", Profile: ""},
			`{"execution":{"source":"profile","profile":"` + testProfile + `","branch":"main"}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := validSettings(t)
			s.Execution = tc.selector

			if err := s.Validate(); !errors.Is(err, unitsettings.ErrInvalid) {
				t.Errorf("Validate = %v, want ErrInvalid", err)
			}

			if _, err := unitsettings.Marshal(&s); !errors.Is(err, unitsettings.ErrInvalid) {
				t.Errorf("Marshal = %v, want ErrInvalid", err)
			}

			if _, err := unitsettings.Parse([]byte(tc.doc)); !errors.Is(err, unitsettings.ErrInvalid) {
				t.Errorf("Parse = %v, want ErrInvalid", err)
			}
		})
	}
}

// TestExecutionDefaultHasOneStoredForm proves that a record with the source default equals a
// record with no source, so a save of one over the other changes nothing.
func TestExecutionDefaultHasOneStoredForm(t *testing.T) {
	t.Parallel()

	none := validSettings(t)
	named := validSettings(t)
	named.Execution.Source = job.SourceDefault

	if err := named.Validate(); err != nil {
		t.Fatalf("Validate = %v, want nil", err)
	}

	a, err := unitsettings.Marshal(&none)
	if err != nil {
		t.Fatal(err)
	}

	b, err := unitsettings.Marshal(&named)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(a, b) {
		t.Errorf("stored forms differ: %s and %s", a, b)
	}
}

// TestExecutionRoundTripAndEffectiveValues stores a source and reads it back, with the origin
// of each value.
func TestExecutionRoundTripAndEffectiveValues(t *testing.T) {
	t.Parallel()

	s := fromProfile(t)

	doc, err := unitsettings.Marshal(&s)
	if err != nil {
		t.Fatal(err)
	}

	got, err := unitsettings.Parse(doc)
	if err != nil || got.Execution != s.Execution {
		t.Fatalf("Parse = %+v, %v, want %+v", got.Execution, err, s.Execution)
	}

	e := unitsettings.Resolve(&s, levels(poolDefaults(testPool), "", false), resolveContext())
	if e.ExecutionSource.Value != job.SourceProfile || e.ExecutionSource.Origin != unitsettings.OriginUnit ||
		e.ExecutionProfile.Value != testProfile || e.ExecutionProfile.Origin != unitsettings.OriginUnit {
		t.Errorf("effective values = %+v and %+v", e.ExecutionSource, e.ExecutionProfile)
	}

	plain := validSettings(t)

	e = unitsettings.Resolve(&plain, levels(poolDefaults(testPool), "", false), resolveContext())
	if e.ExecutionSource.Value != job.SourceDefault || e.ExecutionSource.Origin != unitsettings.OriginBuiltIn ||
		e.ExecutionProfile.Value != "" {
		t.Errorf("effective values of no source = %+v and %+v", e.ExecutionSource, e.ExecutionProfile)
	}
}

// TestChangeEntryNamesTheSource writes the old and the new source and profile in the entry.
func TestChangeEntryNamesTheSource(t *testing.T) {
	t.Parallel()

	old, next := validSettings(t), fromProfile(t)

	var base audit.Entry

	got := map[string]string{}
	for _, c := range unitsettings.ChangeEntry(base, &old, &next).Changes {
		got[c.Key] = c.New
	}

	if len(got) != 2 || got["execution.source"] != "profile" || got["execution.profile"] != testProfile {
		t.Errorf("changes = %v, want the source and the profile", got)
	}
}
