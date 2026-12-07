package tfe

// The audit entries of a TFE placement: what each entry holds and where the
// server writes it.
//
// A placement writes its entry in the transaction that makes the workspace,
// so a failed create writes no entry. The entry names the unit, the
// collection and what chose it: the rule when a rule matched, in the form
// "from=none;to=<collection ID>;rule=<rule ID>", or the project of the
// request when the project named the collection, in the form
// "from=none;to=<collection ID>;project=<project>". The Placer in
// internal/api/tofuunit builds the entry from the placement that the resolver
// returns; projectRule below returns the placement that the project chose,
// with no rule ID, so the entry names the project.
//
// A rule change writes its entry in the transaction that saves, reorders or
// deletes the rule, with the action namespace:manage-placement-rules and the
// actor. The placement service and the store own those entries.
//
// A refusal writes its denied entry after the transaction ends, with the
// action collection:create-unit and the unit as the object. The server still
// answers 422 when that write fails, and logs the failure. The refusal entry
// names the unit, so a user can ask why the workspace is missing.

import (
	"time"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// projectRule returns the placement that the project chose: the collection
// that the project names, with no rule. The empty rule ID tells the Placer
// that the project, not a rule, chose the collection, so the audit entry
// names the project.
func projectRule(ns namespace.Name, project, id string) collection.Rule {
	return collection.Rule{
		CreatedAt:    time.Time{},
		ID:           "",
		Namespace:    ns,
		Tool:         collection.ToolOpenTofu,
		Project:      collection.Pattern(project),
		Stack:        collection.Pattern(ruleAnyProject),
		CollectionID: id,
		// CollectionName holds the project: the Placer authorizes the caller
		// on the collection of this name, and the audit entry names it.
		CollectionName: collection.Name(project),
		CreatedBy:      "",
		Position:       0,
	}
}
