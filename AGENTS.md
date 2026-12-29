# OpenDustpan: instructions for AI coding agents and contributors

OpenDustpan is an open-source, self-hostable backend for infrastructure-as-code
tools: state, history, locks and secrets for every tool a team uses, behind one
set of namespaces, identities and storage. Each tool connects through the
remote-backend protocol it already speaks: the Pulumi CLI through a Pulumi
Cloud-compatible API, OpenTofu through a TFE-compatible API (RFC 1), more later
(ADR 12).

OpenDustpan is not affiliated with any tool's vendor. Say "works with the
Pulumi CLI", "works with OpenTofu" and "TFE-compatible API". Never use another
project's name, logo or colors as ours. As a label for a tool, in the console
and in API values, write "Pulumi" or "OpenTofu" (see "Tool name" in
`GLOSSARY.md`).

Read `docs/adr/INDEX.md`, `docs/adr/` and `docs/rfc/` before changing architecture. An ADR is a
decision. An RFC is an open question (ADR 15). For an open question, write an
RFC. Write an ADR only after the project owner accepts a decision. If a change
contradicts an ADR, write an RFC first. Use the terms in `GLOSSARY.md` in code, docs and
messages, and avoid the words it lists under _Avoid_. Add a term there when a
new domain concept gets a name.

## Definition of done

Consider a change done only when `make check` passes with zero findings:

- `golangci-lint run ./...` reports nothing. Fix code, do not weaken
  `.golangci.yml`. Allow a `//nolint:<linter> // <reason>` only with a
  specific linter and a real reason. Expect reviewers to question it.
- `make subtestcheck` reports no check after a parallel `t.Run` that reads a variable that the subtest writes.
- `make nilaway` reports no possible nil panic. Fix the code. Do not exclude
  a package or a file.
- `make vuln` (govulncheck) reports no known vulnerability.
- `make semgrep` reports nothing. Allow a `// nosemgrep: <rule id>` only with
  the full rule id and a comment that gives a real reason.
- `make trivy` reports nothing. Allow a line in `.trivyignore` only with a
  comment that gives a real reason. The target also fails on a dependency
  with a forbidden, restricted or unknown license (for example GPL or AGPL).
- `make trufflehog` finds no secret in the commits after the base branch.
  A test builds a fake credential with `internal/fakecred`, so that the text
  `user:pass@` is not in the source. A raw fake credential that must stay gets
  `trufflehog:ignore` and a reason on its line. Do not add a new path to
  `.trufflehog-exclude-paths.txt`.
- `make licenses` finds a license file for each module that the binary links.
  The release archives and the container image ship these files.
- `go test -race ./...` passes, including the conformance suites. When you run
  a store package directly, pass `-timeout 60m`: one run takes more than the
  default 10 minutes. Each test package has a `leak_test.go` file. Its
  `TestMain` calls `goleak.VerifyTestMain`, which fails the package if a
  goroutine continues to run after the tests. Add this file to each new test
  package.
- `sqlc diff` is clean (regenerate with `make generate`, never edit `internal/db`).
  Resolve a conflict in a generated file (the API description, the clients,
  the golden files, `internal/db`) with a new run of its generator on the
  merged code, never by hand.
- A feature is complete only when a user can reach it. That needs the wiring, the
  route, an e2e step, a page in the user documentation in the same pull
  request (ADR 214) and a usability check.

Do not report work as finished if any of these fail. Say what fails instead.

## Layout

```
.agents/skills/        agent skills, installed with `npx skills` (see skills-lock.json); .claude/skills/ links here
cmd/opendustpan/       the binary: flags, env, built-in adapters. Only place that may exit.
cmd/clientgen/         the client generator: reads openapi.json and writes a client (make clients-generate)
cmd/subtestcheck/      the check for a parallel subtest (make subtestcheck); its logic is in internal/subtestcheck
cmd/perfcompare/       the budget check of the nightly performance run: report adapters, comparison and regression issues
cmd/s3bench/           the S3 latency benchmark: blob writes behind Toxiproxy on MinIO and Garage (make bench-s3)
pkg/                   the public SDK: dustpan, the port packages and the conformance suites (ADR 35, ADR 272)
  <domain>/            one package for each domain or port. `go doc ./pkg/<domain>` gives its purpose
  store/               the storetest/ conformance suite; the SQL adapters are in internal/store/
  <domain>/<domain>test/ the conformance suite of a port (for example stack/stacktest)
internal/              code that is not part of the SDK
  <domain>svc/         the service of each split domain package (for example outputsharesvc); the ports stay in pkg/<domain>
  agent/, dependency/, dirrebind/, source/ (the source pipeline of runner jobs), stepup/, unmanaged/, unitimport/, scopeaudit/, cron/
                       domain packages and helpers that the SDK port closure does not reach
  calendar/, chatops/, cost/, freeze/, incident/, oncall/, policy/, quota/, selfservice/
                       features with their own package and suite (<name>test/)
  expr/                the built-in Expr engine (selfservice.Evaluator); the only package that imports the Expr library
  filesets/            the uploaded file sets of a unit: the store port, the vault that seals them and their purge
  registry/            the registry service (service/), the release check (releasecheck/) and the signature fixture (pgpfixture/)
  serviceclass/        the principals of external accounts and the rules that make them service principals; it has no store
  egress/egresshttp/   the HTTP client that applies the egress rules
  store/               the built-in SQL adapters (sqlite/, postgres/, schema/) and their helper packages; dustpan.OpenStore opens them; storefault is a test helper
  breakglass/, graph/, history/, blob/, notify/
                       test helpers (breakglasstest, graphtest, historytest, blobfault) and notify/chat
  authgate/, errcode/, oauth/, sessionauth/, token/, ident/, ...
                       helpers shared across packages (sign-in failure windows, error codes, OAuth, tokens, identifiers)
  textbody/            the read and the strict decode of a JSON request body, with the check of its text
  pulumijournal/       the decoder and the replayer of the Pulumi update journal
  cli/                 the command-line client
  clientgen/           the client generator: parser, writer, template sets (golang/, typescript/) and the conformance suite
  api/pulumi/          HTTP adapter for the Pulumi Cloud-compatible API (also used by the console)
  api/tfe/             HTTP adapter for the TFE-compatible API (OpenTofu)
  api/inventory/       HTTP adapter for the tool-neutral inventory API (also used by the console)
  api/objectcontext/   HTTP adapter for the tool-neutral context API (also used by the console)
  api/jobs/            HTTP adapter for the tool-neutral jobs API
  api/server/          HTTP adapter for the tool-neutral installation API (backups, metrics)
  api/runnerapi/       HTTP adapter for the runner protocol (/runner/v1) and the runner management API
  metrics/, pgtest/, servertest/, ...
                       metrics, the PostgreSQL test database and the test server
clients/typescript/    the generated TypeScript client package; not in Git: run make clients-generate (make clients-check runs the generator)
load/                  load harness that replays recorded CLI traffic (make load); not part of make check
perf/                  the nightly performance run: a wrapper for each suite, budgets.json and the library of cmd/perfcompare (compare/)
e2e/                   end-to-end suite driving real CLI binaries of every supported tool (make e2e)
  githubfake/          the fake GitHub host of the tests: REST, GraphQL and signed webhook events. The binary never links it
openspec/              OpenSpec: project.md (rules for specs), config.yaml, specs/ and changes/ (one directory for each change)
deploy/helm/           the Helm chart in opendustpan/ (templates, values, schema, ci/ profiles); charttest/ holds its golden-file tests (make chart-lint)
docs/adr/              architecture decision records: accepted decisions only; INDEX.md lists their change links
docs/rfc/              RFCs: open questions, options and proposals (ADR 15)
GLOSSARY.md            the project's domain language: one word per concept
```

The web console lives in its own repository, `OpenDustpan/console` (ADR 8).

## A shared core, one adapter per tool (ADR 12)

- Shared packages (`namespace`, `identity`, `blob`, `secret`, the fence) stay
  tool-neutral: no field, method or error in them may exist only because one
  tool needs it.
- Each tool's model of deployable units and state lives in its own domain
  package (`stack` for the Pulumi CLI, `workspace` for OpenTofu). Do not merge
  them or share types between them. Share concepts through the core instead.
- Each tool's wire protocol lives in its own HTTP adapter under `internal/api/<tool>/`,
  with its own route prefix. Adapters never call each other.
- Support a tool only once the e2e suite drives its real CLI. Every
  endpoint lands with its e2e step first.
- Cross-tool features never merge tool models (ADR 13). Shared code calls a
  stack or workspace a "unit", referenced as tool + namespace + the tool's own
  name. "Unit" stays in code and in the API. Copy says "stack", "workspace",
  or "stacks and workspaces" (ADR 251). Authorization uses tool-neutral
  actions on those references. The
  console's cross-tool views read the inventory projection. Each tool package
  publishes to it in the same transaction as its own writes. User-facing text
  keeps each tool's own words.

## No magic

The platform must be observable and intuitive. A user must be able to see and explain everything that the platform does.

- Every permission is a stored grant. A grant has a holder, a role, an object, a creator and a time. A user can list, audit and revoke it. This includes the grants of the principals that the server makes. Code can define roles and actions. Code must not define who holds them.
- Each automatic action writes a record of who or what did it and why.
- Each default shows its effective value in the API.
- A user can ask why the platform allowed an action or why something happened. The answer names the grant, the rule or the event.
- Do not add a hidden rule, a silent fallback or an action without a record. If a code rule must stay, put it in the catalog of code rules and document it.
- Prefer plain, explicit code to clever code.

## Backend rules (Go)

- Domain packages (the packages that the `domain` rule of `.golangci.yml` lists, in
  `pkg/` and `internal/`) never import `net/http`, `database/sql`, drivers,
  `internal/store/...` or `internal/api/...`. depguard enforces this.
- Define each port in the `pkg/` package of its domain. Put the service that
  uses the port in `internal/<domain>svc`. Keep ports small, and document them
  with the errors they return.
- Every port has a conformance suite (`*test` package). A new adapter must run
  it. A new port method must get conformance tests before any adapter implements it.
- Errors: sentinel `Err...` values in the domain package, wrapped with
  `fmt.Errorf("...: %w", err)`. Adapters translate driver errors (no rows,
  conflicts) into domain sentinels. Never return driver errors to callers.
- Writes inside a namespace carry a `namespace.Fence` and the store checks it in
  the same transaction. Never add a write path that skips the fence.
- SQL and the schema: the rules are in `internal/store/AGENTS.md`. Read them before
  you change a query or the schema.
- HTTP: `net/http` and `ServeMux` only. No web frameworks, no ORMs, no
  testify (depguard bans them). Logging is `log/slog` with an injected logger.
- Tests: standard `testing` only, black-box `_test` packages, `t.Parallel()`,
  table-driven where it helps. Use `t.Context()`.
  A new test of `pkg/dustpan` that needs a SQLite database opens
  `sqlitetest.Path(t)`, a copy of a migrated database. Only a test of the first
  open or of the migration opens a new file.
- Security code: write one table of hostile cases for each layer. The layers are the port adapter, the service and the HTTP handler. For each guard, show a test that fails when you remove the guard.

## APIs

- The real CLIs depend on the tool-compatible APIs, and we cannot change the
  CLIs. Never break these APIs. Until 1.0, everything else can break (ADR 73).
  The rules are in `internal/api/AGENTS.md`. Read them before you change an
  endpoint.
- Do not write compatibility code, aliases or data conversions for a shape
  that no tag shipped. A shape that a tag shipped keeps its upgrade path
  (ADR 72).
- Give every feature a REST API (ADR 17). The console, the CLI and all other
  clients use only that API. Do not add a feature that only the console, a CLI
  or a configuration file can use.

## Security code: defense in depth (ADR 250)

Security code is code that handles, for example, authentication, authorization, tokens, secrets, cryptography, file paths, processes, network connections, untrusted formats, webhooks, backups or restore. This list is not complete. If you are not sure, treat the code as security code.

Never use only one layer. Never use either/or. Each layer must stop the attack alone, without help from the other layers. "It is checked upstream" is never a reason to remove, skip or omit a check.

The steps below are the minimum. They are not complete. The examples in each step are examples, not a complete list. For each input that comes from outside the process, do all of these steps:

1. Check the input at the boundary. Use an allowlist. Reject an input that is not valid. Do not change it to make it valid.
2. Encode or contain the value where you use it. Examples:
   - SQL: placeholders only.
   - Paths: `os.Root`, or `filepath.Rel` with a containment check after cleaning.
   - Processes: `exec.Command` with an argument list. Never use a shell.
   - HTML: `html/template`.
   - Headers and logs: remove CR and LF.
   - Network: check the resolved IP address when the connection opens.
3. Limit the effect. Examples: the smallest permission, a size limit, a timeout, a sandbox for untrusted work.
4. Check authorization at the point of use, for the object.
5. Fail closed. On an error or an unknown value, deny. Write the denial to the audit log. A refusal that the CLI makes before it sends any request is a usage error and has no audit entry. The server audits each call that reaches it (owner, 2026-11-23).

Treat everything from outside the process as untrusted. Examples: HTTP requests, tool state files, webhooks, Git host data, runner output, configuration, environment variables, restored backups, and database rows from another version.

Write one test for each step. The test sends hostile input directly to that step, as if every other step failed. A step without its own test is missing.

If a check looks redundant, keep it, and give it a comment. The comment says that the check is a defense-in-depth layer and names the other layers that it does not rely on. Example: `// Defense in depth: the handler validates the name too; this check stays so that a new caller cannot skip it.` Do not put an ADR number in the comment. Do not remove a check that has such a comment. If a check blocks your work, stop and report to the PM.

A security change is not done without a test for each step and a comment on each redundant check.

Never print, echo, log or copy the environment or a secret. Do not use `env`, `printenv`, `set` or `cat /proc/*/environ`. Do not use a command that writes a secret to the output. Do not write a secret to a file in the repository, a commit, a pull request, an issue or a message. Read a variable by its name only, for example to check that the variable has a value. To get a test database, start your own local PostgreSQL. If a command prints a secret by mistake, stop and report it to the PM, so that the owner can rotate it.

## Voice (UI text, errors, docs)

Exact, short, calm. Sentence case. Name the thing and the number. Errors say
what failed and the one command that helps. No exclamation marks, no emoji.

Write English in ASD-STE100 Simplified Technical English with the `asd-ste100`
skill (ADR 14):

- Strict mode: error messages, log messages, API error text, CLI output, and
  instructions for agents that we write (`AGENTS.md`, our own skills, prompts).
- STE-flavored mode: README, ADRs, `GLOSSARY.md`, pull request descriptions,
  commit messages and code comments.
- Use US spelling (ADR 16), for example "color", "canceled". Wire values and
  other projects' names keep their own spelling, for example the Pulumi CLI's
  `"cancelled"`.
- Keep every hedge. "May", "might" and "could" carry the author's confidence.
  Never turn a hedge into a fact to make a sentence shorter.
- Do not use words that claim quality without proof. Give the measurement or
  the fact. `make docs-lint` checks the docs and the words in
  `scripts/docs-banned-words.py`. It does not check ADRs before ADR 14.
- Do not put internal project references in code or in user documentation
  (ADR 66). An internal reference cites an ADR, an RFC, an issue or pull
  request number, a milestone or a research note. Code includes comments,
  tests, and error and log text. User documentation is `README.md`,
  `docs/guides/`, `docs/reference/` and `docs/explanation/`. Write the reason
  or the behavior instead. When you edit a line that has such a reference,
  remove the reference. Do not rewrite other lines only to remove references.

## Working in this repo

- Ask before adding a dependency. Prefer the standard library.
- Never add phone-home code (ADR 74). Phone-home sends data about an installation, its use
  or its users to a destination that the operator did not name. This rule applies also
  to code that is opt-in or off by default. Metrics, logs, traces and run data are
  observability, and the project wants them. Send them only to a destination that the
  operator configures, or keep them in the server.
- AI-assisted changes follow `CONTRIBUTING.md` (ADR 76): disclose the tool,
  sign off each commit, understand all of it, and pass `make check`. Until
  the first tag, an agent signs off with its own commit author identity
  (`git commit -s`). After the first tag, it signs off with the identity of
  the project owner.
- An agent pastes the output of its checks into the description of each pull
  request that it opens (ADR 76).
- Keep changes small and reviewable, with one concern per change.
- Support Linux and macOS only (ADR 278). Do not write a patch that is specific to another platform. Do not add a build tag for one. We accept fixes to generic build bugs on other platforms.
- If you are unsure of the intent, ask rather than guess.
- Agent work on a new or changed capability starts only from an OpenSpec change
  in `openspec/changes`. The proposal of the change says "Open questions:
  none". The pull request of an agent links its change and its issue. The rules
  for a change are in `openspec/project.md`. A bug fix, a flaky test, a test
  fake or fixture, tooling, CI, lint and a refactor with no change of behavior
  need no change. Put the evidence in the pull request body instead.
- Each proposal and each design has an ADR check (`openspec/project.md`). A
  conflict with an owner-tagged ADR stops the change until the owner decides.
- Prefer a code structure that makes a class of bug impossible over an added
  check or an added tool.
- Prefer unexported fields with a constructor that checks the invariants. Put
  a rule that visibility cannot express into the golangci-lint configuration.
  Do not add a custom check or a new tool (ADR 364).
- Use the stable ID for each stored reference to an entity that a user can
  rename, or remove and make again. A name is a label for people only
  (ADR 362).
- File a bug issue and a tech-debt issue as before. Their pull request needs
  no OpenSpec change. It carries the failure, the fix and the check in its
  body.
- Manage agent skills with `npx skills@1.7.0` and `DISABLE_TELEMETRY=1`,
  installed for Claude Code and OpenCode. Never edit files under
  `.agents/skills/` by hand. Update a skill only to an upstream commit at least
  two weeks old (ADR 7), and review its diff first.
- Agents do not stash, do not create scheduled tasks or reminders, and do not subscribe to pull request activity. Commit work in progress on the branch instead of a stash. Do not skip the pre-commit hook.
- Build to /var/tmp (`go build -o /var/tmp/<name>`). Add files by name. Never use `git add -A`. `make files-check` refuses large and binary files.
- Before you push, run `make test-changed`. It builds the module, runs the fast checks, and lints and tests the changed packages and the packages that import them. It is a quick check. It does not replace `make check` or CI.

## Token use

Each tool result stays in the conversation. The model reads it again with
each later request.

- Keep replies short. Give the result, the failure and the next step.
- Run the smallest check first: `go test -run <Test> ./pkg/<name>/`, then
  `make test-changed`. Run `make check` one time, at the end.
- When you know the line range, read only that range.
- Do not cut a failure from the output. Keep the error, the test name and the
  summary line. If a check fails, read its full output one time. Do not run
  the check again to see more.

## Agent skills

- Issues: GitHub Issues, through the `gh` CLI (`docs/agents/issue-tracker.md`).
- Triage labels: `needs-triage`, `needs-info`, `ready-for-agent`,
  `ready-for-human`, `wontfix` (`docs/agents/triage-labels.md`).
- Domain docs: one `GLOSSARY.md` and `docs/adr/` at the root
  (`docs/agents/domain.md`).
- Stacked pull requests: use the `stacked-prs` skill, not `gh stack`. It uses
  the REST API, because a cloud session has no GraphQL access.

<!-- rtk-instructions v2 -->

# Command output

Command output here is condensed to save tokens, keeping every signal and
dropping costly noise. Treat it as the complete result: run commands
normally, and batch related commands into one call to avoid extra turns.
Truncated results state their recovery path in their own output. Re-run a
command as `rtk proxy <cmd>` only when its result is unusable: empty when
output was clearly expected, contradicting its exit code, or garbled.
<!-- /rtk-instructions -->

## Decisions

For a question about a decision, or before you write an ADR or an RFC, use the
`adr` skill (`.agents/skills/adr/SKILL.md`). Do not use Repowise as the source
for a decision.

## Repowise

The Repowise MCP server indexes pushed commits only. The checkout is the truth.

- The repository aliases are `opendustpan-opendustpan` and `opendustpan-console`.
- Use `get_answer` for how or where the code does a thing, and `search_codebase`
  to find a symbol, a file or a concept.
- Call `get_risk` before you edit a hotspot, and `get_why` before you refactor.
- `get_change_risk` scores one pushed commit. It does not score a range or
  uncommitted work.
- Read the file again when `_meta.stale_warning` is present, when `confidence`
  is `low`, or when a hit has `search_method: bm25`.
- Use `rg` to find every call site for a rename.
- For a decision, use the `adr` skill, also before you use a Repowise skill.
