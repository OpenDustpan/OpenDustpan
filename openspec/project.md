# OpenSpec project context: OpenDustpan

OpenDustpan is an open-source, self-hostable backend for infrastructure-as-code
tools: state, history, locks and secrets behind one set of namespaces,
identities and storage. The Pulumi CLI connects through a Pulumi
Cloud-compatible API. OpenTofu connects through a TFE-compatible API. More tools
come later. OpenDustpan is not affiliated with any tool's vendor.

`CLAUDE.md` (the same file as `AGENTS.md`) holds the rules for code. This file
holds the rules for specs. Where the two overlap, `CLAUDE.md` wins.

## Personas

A proposal starts from one of these people.

| Persona | What they try to do |
| --- | --- |
| Operator | Install, configure, back up, restore and upgrade a server. Set the installation settings. |
| Site administrator | Manage sign-in providers, principals, groups, grants and the audit log of an installation. |
| Namespace administrator | Manage the units, members and settings of one namespace. |
| Developer | Run the Pulumi CLI or OpenTofu against the server, read history, and approve or review changes. |
| Runner operator | Run a runner pool that executes jobs. |
| Agent | A program that uses the REST API with an access token. |
| Embedder | A Go developer who builds their own server binary with the SDK, or writes a third-party store. |

Add a persona here when a proposal needs one that is not in this table.

## Conventions

Use the terms of `GLOSSARY.md`. Avoid the words it lists under _Avoid_. Write
English in Simplified Technical English (`asd-ste100` skill) with US spelling.
Names, voice, tool labels ("Pulumi", "OpenTofu") and the "unit" rule are in
`CLAUDE.md`. The main points for a spec:

- The tool-compatible APIs are contracts. A change to them is checked with
  `make e2e` against the real CLI.
- Every feature has a REST API. The console, the CLI and other clients use only
  that API.
- Every endpoint declares its authorization actions and the object of each
  action. Every permission is a stored grant.
- Each automatic action writes a record of who or what did it and why. Each
  default shows its effective value in the API.
- Security code uses defense in depth. A spec for it lists each layer and the
  hostile test of each layer.
- The schema has one baseline migration per dialect until the first tag. A spec
  never adds a numbered migration or a compatibility shim.
- A stored reference to an entity that a user can rename, or remove and make
  again, uses the stable ID. A name is a label for people only.
- Do not add a dependency, and do not add phone-home code, without the owner.

## The ADR rule

ADRs are decisions. RFCs are open questions. Read `docs/adr/INDEX.md` before you
write a proposal. A proposal never contradicts an accepted ADR. If it does, write
an RFC first. Do not write an ADR until the project owner accepts the decision.
A later ADR can change an earlier one: the "Current rule" column of the index
names the ADRs to read.

## How a change is made

A change lives in `openspec/changes/<change-name>/`. It has `proposal.md`,
`design.md`, `tasks.md` and one delta spec for each capability it touches in
`specs/<capability>/spec.md`. A change is for a new or changed capability.
Agent work on a capability starts from a change that has no open questions.
The pull request links the change and its issue.

A bug fix, a flaky test, a test fake or fixture, tooling, CI, lint and a
refactor with no change of behavior need no change. A test fake is not product
behavior: no spec names it. The pull request body gives the failure, the fix
and the check, with the log or the command output as evidence.

### Paths in a change

The scope check compares each file path that a change names with the files that
the plan of its lane touches. A path that the change only reads, to copy a
pattern from it or to cite it, is not a touch. Mark it with "like" or
"(read only)" before the backticked path, for example "like
`pkg/tempadmin/session_limit.go`" or "(read only) `pkg/tempadmin/session_limit.go`".
The scope check skips a marked path for the touch comparison. It still
requires the path to exist on main. A path without the marker counts as a
touch, and the plan must list it.

### Proposal

1. **Start from a person.** The "Why" names a persona and what they try to do.
   It walks the user path through the surfaces the change touches: the API, the
   CLI, the docs page and the console. For each step it gives the errors the
   person may hit and the one command that helps. Errors say what failed and
   name that one command (see "Voice" in `CLAUDE.md`).
2. **ADR check.** Every proposal has a section "ADR check". It lists each ADR
   that the change touches, and for each ADR:
   - the quoted lines of the decisions that apply;
   - whether the decision is owner-tagged. A decision is owner-tagged when its
     text carries "(owner)" or "(owner, ADR N)", or when the title of the ADR
     carries "(owner)";
   - the "Changed by" chain of the ADR, followed to the end, with the "Current
     rule" of `docs/adr/INDEX.md`.

   A conflict with an owner-tagged decision blocks the change until the owner
   decides. A conflict with another ADR needs an RFC first.
3. **Open questions.** Every proposal has a section "Open questions". A change
   may be implemented only when that section reads "none" (the spec-ready
   gate). Each open question names who decides it.
4. **Short form.** A small change of a capability may use a short proposal:
   problem, evidence, fix boundary, check and "Open questions: none". It still
   has an ADR check, but it can be one line when no ADR is touched.
5. **Evidence for each claim.** Every negative claim carries its proof inline.
   "No caller" gives the exact `rg` command and its output. "No ADR conflict"
   gives the quoted decision lines. "Open questions: none" lists the questions
   that were considered and why each one is answered. A claim without proof
   counts as unchecked, and the gate refuses it.
6. **An independent second pass.** Before the gate, a reviewer that did not
   write the change gets one task: list the open questions, failure
   modes and missing scenarios that the change does not cover. Each answer goes
   into the proposal, either answered or as an open question. The reviewer can
   be a model of the same provider (owner, 21 December 2026).
7. **Delight, for an infrastructure engineer.** The tool is predictable and
   fast, and it gets out of the way:
   - it works the first time from the docs page;
   - every action can be scripted through the API or the CLI;
   - output is exact, stable and machine-readable;
   - a risky action can be previewed and undone, or says plainly that it cannot
     be undone;
   - an error names what failed and the one command that helps;
   - nothing happens without a record;
   - defaults are safe and visible.

   No animation, gamification, celebration or emoji (see "Voice" in
   `CLAUDE.md`). The usability check of each change records where the path
   still costs the person time or surprises them.

   The tests of delight:
   - Each command on a docs page or in a runbook runs as written, and a test
     runs it.
   - An upgrade runs its checks, and the new replicas roll out and become ready
     the first time, with no manual step.
   - A production installation from the docs works without special knowledge.
     A dev server alone does not prove a feature.
8. **A test that scans files.** A spec for a test that reads files (docs pages,
   source files, route tables) carries, in its proposal, the output of a small
   prototype run on `main`. The output lists each item that the scan extracts,
   with its resolved value (for example each docs route with the path that the
   test checks). The counts and the rules in the proposal come from that
   output, not from a reading of the files. A proposal for such a test without
   this output counts as unchecked, and the gate refuses it.

### Design

`design.md` prefers a structure that makes a bug class impossible over added
checks. If a design adds a check, it says why no structure removes the need for
it. A design does not add new tooling as a fix.

The design names the structure that makes the bug class impossible. If none
exists, it says why, and a guard with a mutation test takes its place.

The design names the unexported type or field that makes the bug class
impossible (only its constructor can make a value, and the constructor checks
the invariants), then the golangci-lint setting for what remains, and how a
rewrite of many call sites is done (go fix with //go:fix inline, gopls, eg or a
script first). No custom analyzer and no new tool (ADR 364).

#### Contract

A change that adds or changes one of these gives a section `## Contract` in
`design.md`:

- a port or an exported type: the Go signature of each method or function, and
  the sentinel errors that each one returns;
- an API endpoint: the method and the path, the request and the response JSON,
  the status codes, the error codes, the authorization action, the paging and
  the ETag;
- stored schema: the tables and the columns of each dialect, with their types,
  keys and indexes;
- CLI output that an e2e test asserts: the exact output.

Each time field names its unit as the handler writes it, and each error names the
sentinel that the conformance suite requires, with file:line.

The section holds no function body and no internal detail. This rule applies to
the changes that are made after it lands. A change made before it gets a
Contract section only when a finding of the missing-contract kind (a port
without a signature, a field without a name, an error code that is not defined)
needs one, and then for that change only. No change is rewritten to add one.

### Tasks

Each task names its acceptance check: a test, a command or an API call that
shows the task is done.

**A guard names its own tests.** Each task that adds a guard of security code
(a check of input, of authorization, of a fence, of a bound or of a nil
dependency) names, in the same task, the removal test of the guard and the
test of its denial entry. The removal test fails when the guard is removed, and
it sends hostile input straight to that layer. The denial entry test reads the
audit entry with the outcome denied. A guard task without both tests is not
complete, and a later task or a review round does not add them.

**A new term has its own task.** A change that adds a term to `GLOSSARY.md`, or
changes one, has a task that names `GLOSSARY.md` and each term. The scope check
of a lane refuses an edit to a file that no task names, and it makes no
exception for `GLOSSARY.md`. The check of the task: `make docs-lint` passes, and
each term is in `GLOSSARY.md` with its _Avoid_ line.

**A failing test first.** Each spec scenario maps to a named test that fails on
main before the fix. The pull request lists the mapping and shows the failure on
main. A scenario that cannot be written as a failing test is an open question.

The definition of done for a change is:

- the wiring: the feature is reachable from the server, and not only built;
- the route, with its authorization actions;
- an e2e step against the real CLI or the real directory, where the change has
  a user-visible path;
- the docs page, in the same pull request, for a feature that a user sees;
- a usability check: the persona completes the user path from the docs page
  alone, and each error names the one command that helps;
- `make check` with zero findings.

### Tick and archive

The pull request that completes a task ticks that task in `tasks.md`. A pull
request that completes only some tasks of a change ticks those tasks and leaves
the others open.

The pull request that completes the last task of a change ticks its tasks and
archives the change with the `openspec` command, in the same pull request:
`npx @fission-ai/openspec@1.15.0 archive <change> --yes`. The command moves the
change to `openspec/changes/archive/` and merges its spec deltas into
`openspec/specs/`. Do not move the files by hand.

A task can have the check "Confirmed by: CI". The pull request ticks that task
before it is marked ready, and archives the change in the same pull request when
it completes the last task. A file on `main` has passed the merge queue, so the
claim of CI is true when the file lands. If CI fails, nothing lands. This
applies only to a task whose check is a required status check of the merge
queue. A task that a check confirms which is not required (for example a
nightly job) stays open until that run passes. The rule does not allow a tick
that the implementer confirms by their own word: that tick stays refused.

Do not tick a task that is not done. If a task moves to another issue, write the
issue next to the task and leave the box open.

When an archive creates a new capability spec, the same pull request replaces
the placeholder Purpose ("TBD") with a real Purpose of two to four sentences:
what the capability covers for the user, and where it stops. `make docs-lint`
fails when a line of a spec in `openspec/specs/` starts with "TBD". A reviewer
refuses a "TBD" Purpose.

A reviewer refuses a pull request that completes tasks without ticking them. A
reviewer also refuses a pull request that completes the last task of a change
and does not archive it.

### Validation

Run `npx @fission-ai/openspec@1.15.0 validate --all` and `make docs-lint`.
Set `DISABLE_TELEMETRY=1`, `OPENSPEC_TELEMETRY=0` and `DO_NOT_TRACK=1` when you
run the tool. A version change follows the rule for tools: the release must be
at least two weeks old.

The slash commands and skills for Claude Code and OpenCode are plain files in
`.claude/` and `.opencode/`. They were generated by `openspec init` and
reviewed. They call the `openspec` command. Run the pinned version through
`npx @fission-ai/openspec@1.15.0` or install it with the same version.

## Review of a change

These rules apply to each review:

- The reviewer runs the evidence of at least one negative claim again (the `rg`
  command or the ADR quote) and states the result.
- The reviewer checks the scenario-to-test mapping and the failure on main.
- The verdict is CLEAN or CHANGES, and each finding has `file:line`.
- A pull request from an outside lane names the tool (not the model) in its
  body.
