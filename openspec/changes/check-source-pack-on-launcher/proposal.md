# The launcher checks the pack of a source snapshot and writes its files

Issue: #5569. This is the first of two changes. The second one (the snapshot store, the operation `source.fetch`, the session route and the download) gives this code its caller.

## Why

A **developer** starts a runner job on a commit of a repository. ADR 135 says that the launcher gets the code as a raw git pack, checks every object against the commit, and writes the files before the first step. A **runner operator** needs that check, because the content of a repository comes from many people: a pack must not write outside its directory, fill the disk or use all the memory of the host.

Today no code reads a pack:

- `rg -n 'cannot download a source snapshot' pkg/launcher` gives one line, `pkg/launcher/run/run.go`: the launcher refuses each assignment with a source.
- `rg -ln 'compress/zlib' --glob '*.go' pkg internal cmd` gives no file that reads git objects. `internal/gitwire` reads only the 12-byte header of a pack.
- `rg -n '\) Write\(ctx context.Context, s (source\.)?Snapshot' --glob '*.go'` gives no line: the port `source.Checkout` has no adapter.

This change adds the reader and the writer, with their tests against real git. It adds no user path, as the change `git-source-fetcher` did for the server side. The user path of the second change is: the developer starts a job, the check fails with a reason such as "the pack does not hold the blob 1f2e... of modules/vpc/main.tf", and the developer reads the reason on the job.

## What Changes

1. **A reader of a git pack (`pkg/source/gitpack`, new).** It reads a pack of version 2 or 3 with the standard library, resolves each delta, and computes the ID of every object from its content. It gives an object only by its ID. It holds at most two objects in memory, and writes the result of a delta to a spool file.
2. **The checkout (`pkg/launcher/checkout`, new).** It checks the SHA-256 of the pack, reads the commit, walks its trees, checks every path, every mode and every symbolic link and the limits, and only then writes the files under an `os.Root`.

### Not in this change

- The snapshot store, the operation `source.fetch`, the route `GET /runner/v1/session/source`, the download and the start of a job from a ref. These are the second change.
- Submodules and Git LFS objects (ADR 135 decision 6). The checkout writes an empty directory for a gitlink and leaves a pointer file as it is, as decision 6 says for content that the source filter does not allow.

## Usability

No person sees a new surface in this change. Each error names what failed and the path or the object, and becomes the reason of the phase in the second change.

## ADR check

Quotes are from `docs/adr/` on main at 6726d8f. "Current rule" is from `docs/adr/INDEX.md`.

**ADR 135: The source pipeline: snapshots of git packs.** Changed by: ADR 199 (extends decision 1), ADR 213 (extends decision 6), ADR 220 (changes decision 9), ADR 222 and ADR 226 (decision 6). Current rule: "this ADR, with ADR 199, 213, 220, 222, 226". None of them changes decisions 4, 5 or 8.

- Decision 4 (owner): "Before it writes a file, the launcher checks" the SHA-256 of the pack, "the hash of each object is its ID, in the object format of the repository, SHA-1 or SHA-256, after the resolution of each delta", that "every tree and blob that the commit reaches is in the pack", that "no path has a part `..`, a part `.git` in any case, or a NUL byte, and no path leaves the work directory" and that "a symbolic link points inside the work directory". Requirements 1 to 4 of the delta spec are these checks. No conflict.
- Decision 4 (owner): "The launcher reads the pack format with its own code, from the standard library, with no go-git." No module is added. No conflict.
- Decision 5: "with their modes: regular, executable and symbolic link. It writes no `.git` directory." No conflict.
- Decision 8: "A pack has at most 2 GiB, a checkout at most 8 GiB and 500,000 files" and "A limit fails [...] the checkout with `source.ErrTooLarge`." The limits are the same. The launcher cannot import `internal/source` (the depguard rule `launcher`), so the package has its own error values with the same meaning. No conflict.

**ADR 134: The launcher.** Changed by: ADR 199 (decisions 4 and 6), ADR 330 (decision 6). The launcher ends with the exit code 68 when the check of the source fails. The second change maps the errors of this change to it. No conflict.

**ADR 139: Runner dependencies and the runner module.** Changed by: ADR 282 (decision 4). It keeps the launcher on the standard library. No dependency is added. No conflict.

**ADR 250: Defense in depth for security code** (owner). Changed by: ADR 382 (decision 3), ADR 396 (decision 5). The design lists each layer and its hostile test. Decision 6 says "No custom cryptography, parsers or escaping". The pack format needs a parser of our own, and ADR 135 decision 4 (owner) asks for exactly that. The hashes and the decompression are the standard library. No open conflict.

**ADR 278: Linux and macOS only.** The checkout must be safe on a file system that does not tell `A` from `a`. The design has a rule for it. No conflict.

## Open questions

Open questions: none.

Questions that were considered, with the answer of each:

- Where does a delta result go, in memory or on disk? On disk, in a spool file that the caller gives. A chain of deltas of large objects in memory has no useful bound.
- Which symbolic link is "inside the work directory" when a target passes through another link? The rule accepts `..` only at the start of a target. Then the check needs no simulation of other links (see `design.md`). A target such as `a/../b` is refused, with a reason that names the rule. ADR 135 asks for a link that points inside; this rule is stricter for a target form that is rare.
- What does a loop of links do? Nothing: it points nowhere, inside the directory. The checkout writes it.
- Does an extra object in the pack fail the check? No. The checkout never writes an object that the commit does not reach.
- Is SHA-1 enough? ADR 135 decision 4 names it for a repository in that format. The launcher also checks the SHA-256 of the pack that the server recorded. A person who can make a SHA-1 collision and push both files is not stopped by this check. Git has the same limit on a repository in the SHA-1 format, less its detection of known attacks, which the standard library does not have.
- The adversarial second pass of `openspec/project.md` asks for a model of another provider. This session has no such model. A second agent of the same tool does the pass, and the pull request body says so.
