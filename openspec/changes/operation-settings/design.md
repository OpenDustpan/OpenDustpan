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

## Contract

This change defines behaviour. Before implementation, pin affected port
signatures, status codes, action names, audit fields and storage changes in
this section. Keep new state under the namespace fence. Never wait for a
peer installation. Refuse missing evidence before any side effect.

Publish the resolution contract before operation-preview and operation-job.

## ADR check

- ADR 417 decisions 1–3 (owner), “Separate sources” and “Provenance”, extends ADR 411 decision 4 (owner), “One source for each unit”. ADR 418 extends decision 2 for execution settings only.
