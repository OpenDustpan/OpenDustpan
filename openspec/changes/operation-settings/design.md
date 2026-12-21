# Resolve execution settings

Use `unitsettings.Resolve` for defaults. Keep the effective values and
their origins in a private `resolvedSettings` value. Resolve settings
without opening credentials or running a login.

## Execution and failure handling

Apply unit and namespace defaults for each category without a selector.
An administrator sets separate selectors for execution settings and for
gate and approval rules. Keep selectors, the pinned branch, the preview mode and
platform limits outside the revision under review. Audit changes and show
the effective values and their origins in the API.

For each category, read only the selected source. Pin a profile by stable
ID and revision. Read repository files through the forge connection.
The unit pins the settings branch (default, the protected branch).
Under the [21 December decision](proposal.md#what-changes), require protection
for pinned execution settings only if the unit enables "require a protected branch".
This setting defaults to off. Show its effective value and the protection
status of the pinned branch in the API. At implementation, record the change
to ADR 417 decision 3 in an ADR.
Read repository rules only from the protected branch.
Never take rules from a proposed revision or a commit that a request names.
Refuse a missing or unreadable selection without fallback.

A resolver that opens no credentials does not isolate a workload. Every
step, including a hook, can inherit the service account's cloud identity.
The workload can read a cloud token that the cluster adds (ADR 434).
The owner must decide the isolation boundary before implementation.

## Preview input

For repository execution settings, keep the proposed file separate from
the trusted settings. Show both effective values and the file diff for the
exact source head. The `operation-preview` change governs the
choice under ADR 418.

- **Trusted (default).** Use trusted execution settings.
- **Approval.** An eligible reviewer can choose trusted settings or approve
  the displayed proposed settings for this preview before execution.
- **Automatic.** Only explicit unit configuration permits proposed settings
  without extra approval for that choice. For a fork or an author without
  a stored grant on the unit, record the reason and use approval mode.
  Record the rule that permits automatic execution. Never sign for the
  author.

Every mode retains trusted rules, platform limits and credential restrictions.
A future sensitive-path rule can require separate approval in any mode.
A preview cannot authorize an apply. Bind approval to the exact head, choice and digest of the
effective operation and context. Resolve again and check current policy
before dispatch. A new head or a material change invalidates approval.

The decision input contains resolved tool, argument lists, paths, deadlines,
image digest, pool and identity references. The display also includes the
file path or profile ID and revision. Never interpret a proposed profile
reference as permission to read that profile.

## Design rules

Each rule fails closed. Each refusal writes an audit entry with the outcome
denied, the unit, the source, the revision and the reason.

1. **The fields of a proposed revision.** Decode a proposed file into the
   unexported type `proposedSettings`. It has only the image, the commands of
   the operation kind and the timeouts. Pool cancel grace in the
   [lifecycle draft](https://github.com/OpenDustpan/OpenDustpan/pull/5485)
   is outside those timeouts. It has no field for the pool, the
   identity, the network access or a credential reference, so a proposed
   file cannot carry them. The decode refuses an unknown field. So a file
   that sets the pool, the identity, the network access or a credential
   reference is refused. The resolver never replaces a refused field with
   the trusted value in silence: the whole file is refused.
2. **Document boundary.** Refuse a settings document larger than 64 KiB
   (65,536 bytes) before decoding. Stop the read at byte 65,537.
   The scope and write check for stored profiles remain open (finding 6).
   Check repository files at the boundary:
   - The decode is strict: one document, no unknown field, no duplicate key.
   - The path is clean and relative. A path with `..`, an absolute path, or
     a tree entry that is a symbolic link or a submodule is refused before
     the read.
3. **A proposed profile reference.** A profile reference in a proposed file
   is refused before any read, because decision 4 of ADR 417 keeps credential
   references in the trusted source. Defense in depth: the profile read also
   checks the access of the caller on the profile, so a later caller that
   skips the decode check still cannot read a profile that it cannot read.
4. **The trusted source.** The pool, the identity, the network access and
   the credential references come from the trusted source only. The resolver
   reads them from the trusted value, never from the candidate.
5. **Stored custom steps.** At operation start, refuse a unit that still
   stores custom steps and selects another execution settings source.
   Name the unit and give the single command to move the steps into its
   profile. Leave the steps in place and dispatch nothing. The target and
   the warning when that profile is inactive remain open (findings 3 and 5).

## Contract

Finding 1 has an answer. The [remaining findings](proposal.md#open-questions)
still need review. Before implementation, pin the command to move
steps, the document format and fields, the file path, affected port
signatures, status codes, action names, audit fields and storage changes in
this section. Keep new state under the namespace fence. Never wait for a
peer installation. Refuse missing evidence before any side effect.

Publish the resolution contract before operation-preview and operation-job.

## ADR check

See the proposal.
