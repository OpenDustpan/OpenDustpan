# SPEC-FINDING: add-named-path-sets-paths

Change id: add-named-path-sets-paths
Task: 0.1 (confirm against the code) and 1.1 to 2.1 (the files and types that the tasks name)

## Spec

- openspec/changes/add-named-path-sets-paths/design.md:7 says "An unexported gate.PathSet is made only by NewPathSet".
- openspec/changes/add-named-path-sets-paths/design.md:12 says "Structure: Unexported gate.PathSet with constructor gate.NewPathSet".
- openspec/changes/add-named-path-sets-paths/tasks.md:8 (1.2) asks for tests "through NewPathSet (NEW)".
- openspec/changes/add-named-path-sets-paths/tasks.md:16 (2.1) says "Implement the store, matching and fact producer in NEW pkg/gate/pathset.go".
- openspec/changes/add-named-path-sets-paths/proposal.md:33-39 says the path set routes and facts are new.

## Code on main

- pkg/gate/rules.go:363-371: `type PathSet struct { Scope; ID; Version int64; Globs []string }`, exported, already a stored object.
- pkg/gate/rules.go:18 and :24: `MaxPathSetsPerScope = 64` and `MaxPathSetGlobs = 64` already exist.
- pkg/gate/store.go:246: `PathSets() Objects[PathSet]` is already a port method. store.go:84-89 documents the shadow rule (Put returns ErrInvalid for a wider or narrower scope with the same ID).
- pkg/gate/gatetest/gatetest.go:558-595 already holds the conformance cases for path set Put and Delete.
- pkg/gate/facts.go:437-444: `PathFacts` with `Touches` and `Only` already exists. facts.go:290 already sets them.
- pkg/gate/gatetest/objects.go:172 builds `gate.PathSet{Scope, ID, Version, Globs}` by struct literal. Making the fields unexported would break this and the adapters.
- internal/api/route/ has no path-set route. The only path-set match in internal/api is `DecisionRecordPathSet` in internal/api/apidesc/openapi.json:2193.
- docs/path-sets.md does not exist.

## Question

The tasks ask for a new type, a new constructor and a new store in NEW pkg/gate/pathset.go. Main already has the type, the store port, the shadow rule and the facts. Creating a second `PathSet` in pkg/gate would not compile. Making the existing fields unexported would change the gate store, the gatetest suite and the adapters, which the tasks do not name.

## Options

A. Keep the exported `gate.PathSet`. Add `NewPathSet` in rules.go (or pathset.go) that checks the ID, the count and the caps. Keep the struct literal path working. Weakens design decision 1, because callers can still build a set without the check. The adapter and the service then need their own check (defense in depth, as CLAUDE.md requires).
B. Make the fields unexported in rules.go:366 and update gatetest, gatestore and both SQL adapters. A larger change than the tasks name.
C. Amend the spec: name the existing rules.go and store.go as the files to extend, and drop "NEW pkg/gate/pathset.go". The spec owner decides between A and B.

No code was changed. Stopped here.
