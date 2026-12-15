# Resolve execution settings

Construct a private resolvedSettings value from unit settings and one pinned source. Reuse unitsettings.Resolve for defaults. Read profile metadata without a login. Retain the origin of each field. Reject competing stored custom steps instead of silently choosing precedence.

## Execution and failure handling

Resolve unit and namespace defaults first. Read the selected profile by stable
ID and revision without revealing secrets, or the file at the protected
commit through the forge. Keep settings and policy selectors outside both
documents. Absence of a selector means defaults. A missing selected document
is an error. For a repository source, parse the candidate separately and
show both effective values. Only the trusted source supplies the policy.
The decision input contains resolved tool, argument lists, paths, deadlines,
image digest, pool and identity references. The display also includes the
file path or profile ID and revision. Never interpret a proposed profile
reference as permission to read that profile.

## Design rules

Each rule fails closed. Each refusal writes an audit entry with the outcome
denied, the unit, the source, the revision and the reason.

1. **The fields of a proposed revision.** Decode a proposed file into the
   unexported type `proposedSettings`. It has only the image, the commands of
   the operation kind and the timeouts. It has no field for the pool, the
   identity, the network access or a credential reference, so a proposed
   file cannot carry them. The decode refuses an unknown field. So a file
   that sets the pool, the identity, the network access or a credential
   reference is refused. The resolver never replaces a refused field with
   the trusted value in silence: the whole file is refused.
2. **A file from the branch is untrusted input.** The resolver checks the
   file at the boundary:
   - The size is at or below the limit. The read stops at the limit plus one
     byte.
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

## Contract

This change defines behavior. Before implementation, pin affected port
signatures, status codes, action names, audit fields and storage changes in
this section. Keep new state under the namespace fence. Never wait for a
peer installation. Refuse missing evidence before any side effect.

Publish the resolution contract before operation-preview and operation-job.

## ADR check

See the proposal.
