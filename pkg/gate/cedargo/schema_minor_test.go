package cedargo_test

import (
	"encoding/json"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
	"opendustpan.org/opendustpan/pkg/gate/gatetest"
	"opendustpan.org/opendustpan/pkg/identity"
)

// schemaOf returns a schema of the given subject and version, with no path sets.
func schemaOf(subject string, minor int) gate.Schema {
	return gate.Schema{Version: gate.SchemaVersion{Subject: subject, Major: 1, Minor: minor}, PathSets: nil}
}

// limitForbidAll is a limit that forbids each request.
func limitForbidAll() gate.Policy {
	return gate.Policy{
		ID: gate.PolicyID{Scope: gate.InstallationScope(), ID: "limit"}, Version: 1, Kind: gate.PolicyLimit,
		Point: "", Condition: "", Unless: "", Text: `forbid (principal, action, resource);`,
	}
}

func TestSchemaMinorPerSubject(t *testing.T) {
	t.Parallel()

	e := cedargo.New(cedargo.WithAccessActions(gatetest.EngineAccessActions()...))
	limit := limitForbidAll()

	cases := []struct {
		name    string
		schema  gate.Schema
		wantErr bool
	}{
		{
			name:    "access schema 1.1 is known",
			schema:  schemaOf(gate.SchemaAccess, 1),
			wantErr: false,
		},
		{
			name:    "access schema 1.0 is refused",
			schema:  schemaOf(gate.SchemaAccess, 0),
			wantErr: true,
		},
		{
			name:    "access schema 1.2 is refused",
			schema:  schemaOf(gate.SchemaAccess, 2),
			wantErr: true,
		},
		{
			name:    "decision point schema 1.0 is known",
			schema:  schemaOf(string(gate.PointStateWrite), 0),
			wantErr: false,
		},
		{
			name:    "change schema 1.1 is known",
			schema:  schemaOf(string(gate.PointChangePlanned), 1),
			wantErr: false,
		},
		{
			name:    "change schema 1.0 is refused",
			schema:  schemaOf(string(gate.PointChangePlanned), 0),
			wantErr: true,
		},
		{
			name:    "change.propose schema 1.1 is known",
			schema:  schemaOf(string(gate.PointChangePropose), 1),
			wantErr: false,
		},
		{
			name:    "change.apply schema 1.1 is known",
			schema:  schemaOf(string(gate.PointChangeApply), 1),
			wantErr: false,
		},
		{
			name:    "decision point schema 1.1 is refused",
			schema:  schemaOf(string(gate.PointStateWrite), 1),
			wantErr: true,
		},
		{
			// Defense in depth: the engine refuses a subject that it does not know, whatever the minor is, so a
			// new subject cannot pass because 1.0 is the known minor of another subject.
			name:    "an unknown subject at minor 1.0 is refused",
			schema:  schemaOf("unknown-subject", 0),
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policies := []gate.Policy{}
			if tc.schema.Version.Subject == gate.SchemaAccess {
				policies = []gate.Policy{limit}
			}
			_, err := e.Check(t.Context(), tc.schema, policies)
			if tc.wantErr {
				if !errors.Is(err, gate.ErrInvalid) {
					t.Fatalf("Check() = %v, want ErrInvalid", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Check() = %v, want nil", err)
			}
		})
	}
}

func TestAccessContext_HostileInput(t *testing.T) {
	t.Parallel()

	e := cedargo.New(cedargo.WithAccessActions(gatetest.EngineAccessActions()...))
	schema := schemaOf(gate.SchemaAccess, 1)
	limit := gate.Policy{
		ID: gate.PolicyID{Scope: gate.InstallationScope(), ID: "limit"}, Version: 1, Kind: gate.PolicyLimit,
		Point: "", Condition: "", Unless: "",
		Text: `forbid (principal, action, resource) unless { context.refProtected };`,
	}
	set := gate.PolicySet{Schema: schema, Policies: []gate.Policy{limit}}

	obj, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("missing field gives zero value and is refused by limit", func(t *testing.T) {
		t.Parallel()
		var facts gate.AccessFacts
		err := json.Unmarshal([]byte(`{"schema":"access/1.1",`+
			`"principal":{"kind":"person","credential":"session"},"authAgeSeconds":10,`+
			`"unit":{"collection":"prod","labels":[]},"ref":"main","eventSource":"api"}`), &facts)
		if err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if facts.RefProtected {
			t.Fatal("RefProtected = true, want false when field is missing")
		}
		req := gate.Request{
			ID: "r-missing", Principal: "alice", Groups: nil, Action: string(identity.ActionUnitWrite),
			Resource: obj, Facts: nil, Access: &facts,
		}
		answers, err := e.Evaluate(t.Context(), set, []gate.Request{req})
		if err != nil {
			t.Fatalf("Evaluate() = %v, want answer", err)
		}
		if len(answers) != 1 || len(answers[0].Matched) != 1 {
			t.Fatalf("answers = %+v, want one matched limit", answers)
		}
	})

	t.Run("wrong type in refProtected is refused", func(t *testing.T) {
		t.Parallel()
		var facts gate.AccessFacts
		err := json.Unmarshal([]byte(`{"schema":"access/1.1",`+
			`"principal":{"kind":"person","credential":"session"},"authAgeSeconds":10,`+
			`"unit":{"collection":"prod","labels":[]},"ref":"main","refProtected":"yes","eventSource":"api"}`), &facts)
		if err == nil {
			t.Fatal("unmarshal refProtected string = nil, want error")
		}
	})
}
