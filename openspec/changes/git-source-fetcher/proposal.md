# The server-side git source fetcher: the protocol client and the Fetcher adapter

Issue: #2222. The owner asked for the server-side git source fetcher on 2026-12-18.

## Why

A **developer** starts a runner job on a commit of a repository of a forge connection. ADR 135 says that the server gets the code of that commit as a raw git pack, and that the runner never connects to the Git host for the code. An **operator** needs the server to connect only to addresses that the outbound address rules allow, and to send the credential of a forge connection to its Git host only.

Today the server cannot get a pack. The port `source.Fetcher` has no adapter:

- `git grep -n -E 'Fetch\(ctx context.Context, r (source\.)?Request, w io.Writer\)' origin/main -- '*.go'` gives one line, the port: `internal/source/source.go:218`.
- `git grep -n -E 'GitURL|git-upload-pack' origin/main -- '*.go'` gives no line: no code speaks the git protocol, and the Forge port gives no git address.
- `git grep -n 'KindFetch' origin/main -- '*.go'` gives two lines, both in `internal/source/source.go` (the comment and the constant): no worker runs the operation kind `source.fetch`.

So issue #2222 has no dial on which the server can check the resolved address. This change adds the client of the git protocol and the adapter of the port, with that check. It adds no user path: no job starts a fetch until the change that adds the `source.fetch` worker (see "Not in this change"). The user path of that later change is: the developer starts a job, the fetch fails with a reason such as "the Git host does not have the commit", and the developer reads the reason on the job (`dustpan job show <job>`).

## What Changes

1. **A client for one fetch (`internal/gitwire`, new).** It speaks the smart HTTP transport of git in protocol version 2, written from the protocol documents of git with the standard library. It asks for one commit with depth 1 and streams the raw pack to a writer, with its size and its SHA-256. It reads no object and writes no work tree. It supports the object formats SHA-1 and SHA-256.
2. **The git address of a repository (`forge.Tokens.GitURL`, new method).** The Forge port answers the https address of a repository for the git protocol, with no call to the Git host. The GitHub adapter derives it from the API address of the connection. The conformance suite `pkg/forge/forgetest` gets its cases first.
3. **The Fetcher adapter (`internal/gitfetch`, new).** It implements `source.Fetcher.Fetch`: it opens the forge connection, gets the git address and a token (`RepoToken`), and fetches through an HTTP client of `internal/egress/egresshttp` with the outbound address rules of the Git hosts (`--git-host-allowed-ranges`). It follows no redirect, sends the token only to the host of the git address of the connection, stops at `source.MaxPack` and at a time limit, and writes an audit entry for each refusal.

### Not in this change

Each item below is a later change with its own proposal. This change must not block them and must not guess them.

- The snapshot store (`source.Store`), the `source.fetch` durable worker, and the start of the operation in the transaction of a job start (ADR 135 decision 2). That change is the first caller of the adapter, so it also makes the adapter in (read only) `pkg/dustpan/githost.go`, with the rules of `--git-host-allowed-ranges` and the TLS policy that the GitHub adapter gets there. This change adds no field to the server that nothing reads.
- `Fetcher.Submodules`, `Fetcher.LargeFiles` and `Fetcher.LargeFile` (ADR 135 decision 6). They need a reader of the pack format in the server. Until then the adapter answers `source.ErrFetchFailed` for them, so a worker cannot record a snapshot as complete without them.
- The session routes of the snapshot and the checkout of the launcher (ADR 135 decisions 3 to 5).
- The git credential mode `forge` of a runner step (`launcher.TokenSource.GitToken`). See "Open questions" for the question that this change found and does not need.
- The SSH transport and the "dumb" HTTP protocol. ADR 135 decision 2 names HTTPS. The "dumb" protocol cannot give one commit with depth 1 as one pack.

## Depends on

Nothing. The change adds two packages and one port method.

## Usability

No person sees a new surface in this change. The errors of the client and of the adapter become the reason of the `source.fetch` operation in the later change. Each reason names what failed: "the Git host does not have the commit", "the Git host answered with HTTP status 404", "the pack is larger than the limit of 2147483648 bytes", "the Git host does not support this fetch: it did not answer in protocol version 2". The check of the user path belongs to the change that makes the fetch reachable.

## ADR check

Quotes are from `docs/adr/` on main at fd819b4. "Current rule" is from `docs/adr/INDEX.md`.

**ADR 135: The source pipeline: snapshots of git packs.** Changed by: ADR 199 (extends decision 1), ADR 213 (extends decision 6), ADR 220 (changes decision 9), ADR 222 and ADR 226 (change the name in decision 6). Current rule: "this ADR, with ADR 199, 213, 220, 222, 226". The ADR says "The project owner approved every decision of this ADR", and the label "(owner)" marks decisions 1, 2, 4, 6 and 7.

- Context (owner): "The source fetcher of the server streams the raw git pack to object storage. The runner checks it against the commit and checks it out. OpenDustpan does not use go-git." The client is our own code on the standard library. `git grep -c 'go-git' origin/main -- go.mod` gives no line, and this change adds no module. No conflict.
- Decision 2 (owner): "speaks the git protocol over HTTPS to the forge, with the credentials of the forge connection, and asks for the one commit with depth 1 (`source.Fetcher`)" and "streams the raw pack to the blob store as it arrives, with its SHA-256, and never writes a work tree". The client refuses a URL that is not https, sends `deepen 1`, and writes each part of the pack to the writer as it arrives. No conflict.
- Decision 2 (owner): "No git library with a work tree runs in the server. The server needs the pack format only to read `.gitmodules`, the gitlinks and the pointer files of the commit." This change reads only the 12-byte header of the pack. The reader of the pack format is a later change. No conflict.
- Decision 6 (owner): "When the server gets a submodule or a Git LFS object, it follows no redirect to another host." and "The server sends the credentials of the forge connection only to the host of the connection (`source.SameHost`)." This change applies the stricter rule to the fetch of the commit too: no redirect at all, and the token only to the host of the git address of the connection. No conflict.
- Decision 8: "A pack has at most 2 GiB" and "A limit fails the `source.fetch` operation or the checkout with `source.ErrTooLarge`." The adapter gives `source.MaxPack` to the client and maps the limit error to `source.ErrTooLarge`. No conflict.
- ADR 199, 213, 220, 222 and 226 change the kinds of a snapshot, the source filter, its name and the blob prefix. This change touches none of them.

**ADR 271: The Forge port, Git host connections and the installation-level GitHub App.** Status line: "Decisions 1 to 11 and 13 are owner". Changed by: ADR 286 (a rename), ADR 299 (decisions 2, 4, 7), ADR 300 (decision 7), ADR 303 (decision 11), ADR 336, ADR 374 (decision 8). Current rule: this ADR with those. None of them changes the group `Tokens`.

- Decision 2 (owner): "The port stays forge-neutral: no type, method or error in it exists only because one Git host needs it." and "Every adapter implements every method." Each Git host has an https address for the git protocol of a repository, so `GitURL` is forge-neutral. `git grep -n ') RepoToken(' origin/main -- '*.go'` gives one adapter, `pkg/forge/github/repotoken.go:39`, and this change adds the method to it. No conflict.
- Decision 3 (owner): "No Git host credential reaches a runner for the source of its job. The source comes only as the pack that the server builds (ADR 135)." The token stays in the server process: the adapter gives it to the client, and the client sends it to the Git host. No conflict.
- Decision 12: "A credential is bound to its address." The git address comes from the API address of the registration or of the connection, which decision 12 binds. A person cannot name another host for the token: a repository that is a URL of another address gets no token. No conflict.
- RFC 89, consumer table: "Source fetch (`fetch`, ADR 135) ... A credential for the git protocol. The token can be the long-lived token of the connection: it stays in the server." The adapter accepts a token with `Scoped` not set. No conflict.

**ADR 130: Runner pools, runners and coordinators.** Changed by: ADR 164 (decision 5), ADR 300, ADR 343 (decision 3). Decision 11 (git credential modes of a step) is not changed by them. This change does not implement decision 11 (see "Open questions"). No conflict.

**ADR 139: Runner dependencies and the runner module.** Changed by: ADR 282 (decision 4). It keeps the launcher on the standard library. This change adds no dependency to any module. No conflict.

**ADR 250: Defense in depth for security code** (owner). Changed by: ADR 382 (decision 3), ADR 396 (decision 5).

- Decisions 1 to 5 and 7: the design lists each layer and its hostile test.
- Decision 6: "Proven primitives only. Use the standard library or well-known primitives ... No custom cryptography, parsers or escaping." The client must read pkt-lines, and no standard library package reads them. ADR 135 (owner) excludes the one well-known Go library, go-git, and the owner asked on 2026-12-18 for a client written from the protocol documents with the standard library. So the reader of pkt-lines is our own code. It is one function of about 40 lines on `bufio`, `encoding/hex` and `encoding/binary`, with a fuzz test, and the HTTP, TLS, base64 and SHA-256 code is the standard library. The owner's request decides this point. No open conflict.

**ADR 364 (no custom check, no new tool)** and **ADR 66 (no internal reference in code)**: the change adds no tool and no analyzer, and its code comments name no ADR.

**ADR 15 (ADRs and RFCs):** this change writes no ADR and no RFC. It decides nothing that an ADR leaves open, except the points under "Decisions" below, which follow from the quoted lines.

rg used: `rg -l -i 'git protocol|source fetch|RepoToken' docs/adr` gives 0135, 0271 and 0213 (decision 7 and 8, which ADR 271 replaces). `rg -l -i 'redirect' docs/adr | xargs rg -l -i 'git host|forge'` adds no ADR with a rule for the fetch.

## Decisions

Each decision follows from an ADR line above or from the protocol documents of git. None is a new product rule.

- D1. Protocol version 2 only. The client sends `Git-Protocol: version=2`. A Git host that answers in version 0 or 1, or with the "dumb" protocol, gets the error "the Git host does not support this fetch". Version 2 gives one commit with depth 1 with no ref advertisement, and git itself, GitHub, GitLab, Forgejo and Bitbucket serve it.
- D2. The request ends the negotiation with `done`, and asks for no `thin-pack`, no filter, no `include-tag`, no `want-ref` and no `packfile-uris`. So the answer is one pack that holds every object of the commit, and the client refuses each section that it did not ask for.
- D3. No redirect at all on the fetch of the commit. ADR 135 decision 6 forbids a redirect to another host. A redirect on the same host is refused too: the token of an app connection names one repository, and `net/http` sends a credential again to the same host name on another port or with no TLS. The reason says that the Git host answered with a redirect. It does not repeat the target of the redirect, which the Git host controls. The person sets the current address of the repository.
- D4. A repository that is a path (`acme/infra`) is a repository of the connection: the adapter fetches the git address that the Forge port gives, with the token. A repository that is an https URL (`job.CheckRepository` allows both) gets the token only when the URL is that git address. Any other URL is fetched with no credential.
- D5. A refusal of the outbound address rules is an error of the class "connection failed" for the job, as `egresshttp.ErrDialRefused` asks, so that a person cannot use the reason to find which names resolve to private addresses. The audit entry names the refusal.
- D6. The client does not check the objects of the pack or the hash at the end of the pack. The launcher checks every object against the commit (ADR 135 decision 4). The hash at the end of a SHA-1 pack is SHA-1, and the server needs no SHA-1 code for a check that the launcher repeats with full coverage.

## Open questions

Open questions: none.

Questions that were considered, with the answer of each:

- Which protocol versions? Answered by D1.
- SSH or "dumb" HTTP? ADR 135 decision 2 names HTTPS, and the owner asked for SSH "only if an ADR requires it now". No ADR requires it.
- Which address does the server dial for a repository of a connection? Answered by `GitURL` and D4, from ADR 271 decision 12.
- Does a redirect on the same host pass? Answered by D3.
- Who writes the audit entry of a refusal, and with which subject? The adapter writes it, with the entry of its caller, as `forge.Service.Open` does. The caller of the later worker change gives the subject.
- Custom parser against ADR 250 decision 6? Answered in the ADR check, by the owner's request.
- The adversarial second pass of `openspec/project.md` asks for a model of another provider. This session has no such model. A second agent of the same tool did the pass, and the pull request body says so. The reviewer of the pull request can ask for the pass of another provider.

One question is outside this change and is not answered here. It blocks the later change for the git credential mode `forge`, not this one: ADR 130 decision 11 says that the launcher "answers a short-lived read-only token of the forge connection of the job, for the hosts of that connection only", and `RepoToken` gives a token for one repository. No ADR says which repository a step may ask for: only the repository of the code location of the job, or each repository of the connection that git names (which needs `credential.useHttpPath` in the git configuration of the step). The project owner decides it.
