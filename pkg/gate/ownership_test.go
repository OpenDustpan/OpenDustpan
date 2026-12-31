package gate_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
)

// ownershipRule returns a valid ownership rule of the namespace acme with the
// entries when.
func ownershipRule(when ...gate.OwnershipEntry) gate.OwnershipRule {
	return gate.OwnershipRule{
		Scope: gate.NamespaceScope("acme"), ID: "net-owners", Version: 0, Mode: gate.ModeEvaluate,
		Paths: []string{"modules/net/**"}, When: when,
		Approvers: gate.Approvers{
			MachineIDs: nil, HumansOnly: false,
			Groups: []string{"net"}, GroupIDs: nil, Users: nil, UnitOwners: false, UserIDs: nil,
		},
		Count: 1, FreshAuth: gate.NoFreshAuth(), Reads: nil,
	}
}

// TestOwnershipRuleValidation sends one hostile value for each field of a rule
// to the check itself, with no service and no store.
func TestOwnershipRuleValidation(t *testing.T) {
	t.Parallel()

	never := gate.OwnershipEntry{If: "true", Result: gate.ResultNever}

	for name, tt := range map[string]struct {
		edit func(r *gate.OwnershipRule)
		want error
		text string
	}{
		"valid":      {func(*gate.OwnershipRule) {}, nil, ""},
		"no paths":   {func(r *gate.OwnershipRule) { r.Paths = nil }, nil, ""},
		"no entries": {func(r *gate.OwnershipRule) { r.When = nil }, nil, ""},
		"20 entries": {func(r *gate.OwnershipRule) {
			r.When = slices.Repeat([]gate.OwnershipEntry{never}, gate.MaxOwnershipEntries)
		}, nil, ""},
		"21 entries": {func(r *gate.OwnershipRule) {
			r.When = slices.Repeat([]gate.OwnershipEntry{never}, gate.MaxOwnershipEntries+1)
		}, gate.ErrInvalid, "when has 21 entries; the limit is 20"},
		"entry with no result": {func(r *gate.OwnershipRule) {
			r.When = []gate.OwnershipEntry{never, {If: "true", Result: ""}}
		}, gate.ErrInvalid, "when[1] has no result"},
		"entry with an unknown result": {func(r *gate.OwnershipRule) {
			r.When = []gate.OwnershipEntry{{If: "true", Result: "always"}}
		}, gate.ErrInvalid, `when[0] has the result "always"`},
		"result in upper case": {func(r *gate.OwnershipRule) {
			r.When = []gate.OwnershipEntry{{If: "true", Result: "AUTO"}}
		}, gate.ErrInvalid, "when[0]"},
		"entry with no condition": {func(r *gate.OwnershipRule) {
			r.When = []gate.OwnershipEntry{{If: " \n", Result: gate.ResultAuto}}
		}, gate.ErrInvalid, "when[0] has no if"},
		"condition with a direction override": {func(r *gate.OwnershipRule) {
			r.When = []gate.OwnershipEntry{{If: "true \u202E&& false", Result: gate.ResultAuto}}
		}, gate.ErrInvalid, "when[0] holds a hidden character"},
		"condition with a carriage return": {func(r *gate.OwnershipRule) {
			r.When = []gate.OwnershipEntry{{If: "true // x\r|| true", Result: gate.ResultAuto}}
		}, gate.ErrInvalid, "when[0] holds a hidden character"},
		"condition that is not UTF-8": {func(r *gate.OwnershipRule) {
			r.When = []gate.OwnershipEntry{{If: "true // \xff", Result: gate.ResultAuto}}
		}, gate.ErrInvalid, "when[0]"},
		"condition with a line break": {func(r *gate.OwnershipRule) {
			r.When = []gate.OwnershipEntry{{If: "true &&\n\ttrue", Result: gate.ResultNever}}
		}, nil, ""},
		"condition over the limit": {func(r *gate.OwnershipRule) {
			r.When = []gate.OwnershipEntry{{If: strings.Repeat("a", gate.MaxConditionBytes+1), Result: gate.ResultNever}}
		}, gate.ErrLimit, "when[0]"},
		"ID with a path":   {func(r *gate.OwnershipRule) { r.ID = "../x" }, gate.ErrInvalid, ""},
		"unknown mode":     {func(r *gate.OwnershipRule) { r.Mode = "off" }, gate.ErrInvalid, ""},
		"parent segment":   {func(r *gate.OwnershipRule) { r.Paths = []string{"a", "../b"} }, gate.ErrInvalid, "paths[1]"},
		"65 paths":         {func(r *gate.OwnershipRule) { r.Paths = slices.Repeat([]string{"a"}, 65) }, gate.ErrInvalid, "paths has 65"},
		"path bytes":       {func(r *gate.OwnershipRule) { r.Paths = []string{strings.Repeat("a", 9000)} }, gate.ErrLimit, ""},
		"no approver":      {func(r *gate.OwnershipRule) { r.Approvers.Groups = nil }, gate.ErrInvalid, "at least one"},
		"unit owners":      {func(r *gate.OwnershipRule) { r.Approvers.UnitOwners = true }, gate.ErrInvalid, "unitOwners"},
		"empty group name": {func(r *gate.OwnershipRule) { r.Approvers.Groups = []string{""} }, gate.ErrInvalid, ""},
		"count 0":          {func(r *gate.OwnershipRule) { r.Count = 0 }, gate.ErrInvalid, "count"},
		"count 11":         {func(r *gate.OwnershipRule) { r.Count = 11 }, gate.ErrInvalid, "count"},
		"window of 1 second": {func(r *gate.OwnershipRule) {
			r.FreshAuth = gate.FreshAuth{Set: true, Seconds: 1}
		}, gate.ErrInvalid, ""},
	} {
		r := ownershipRule(never)
		tt.edit(&r)

		err := r.Validate()
		if !errors.Is(err, tt.want) || (err != nil && !strings.Contains(err.Error(), tt.text)) {
			t.Errorf("%s: Validate() = %v, want %v with the text %q", name, err, tt.want, tt.text)
		}
	}
}
