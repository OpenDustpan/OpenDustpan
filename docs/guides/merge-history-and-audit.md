# Read the history of merged state versions

Use the workspace ID from the workspace document. You need permission to
read the namespace and the workspace. To read audit entries, you also need
permission to read the audit log of that namespace.

## Find the parent and the claim

Send a GET request with your access token in the Authorization header as a
bearer token. Replace `acme`, the time and `ws-example` with the namespace,
the end time of the period and the workspace ID.

`/api/dustpan/v1/namespaces/acme/units?at=2026-12-16T12:00:00Z&history=ws-example`

Read `versions` on the returned workspace. The newest version comes first.
Each item names the version in `id`. Its `parent` is the version that was
current just before the commit. The first version has no parent.

For a merge, `base` is the version the plan used. The `claim` and `job`
fields identify the apply claim and the runner job. For an ordinary write,
`claim` is empty. The `strictCase` field is `data-source`,
`data-source-unproven` or `whole-workspace` when the apply took turns with the other applies. For
every other version it is empty. See
[Strict claims take turns](strict-case-takes-turns.md).

For example, two jobs plan from version A. The first commits B and the
second commits C. Both have base A. The parent of B is A and the parent
of C is B. Each commit has its own claim.

A page holds up to 100 versions. To read earlier versions, convert the last
`finalizedAtMs` value from Unix time in milliseconds to RFC 3339 and use it
as `at`. Do not subtract one millisecond: two versions can have the same
`finalizedAtMs`, and the earlier one can be on the next page. The next page
starts again with the versions of that millisecond, so drop each version
whose `id` you already have.

## Read state during an apply

When a job token has an accepted claim, the workspace response points to the
version the plan used. The `current-state-version` relationship and the
current state endpoint return the same version ID. If another job commits
first, the claim still points to its original base. A reader without a claim
sees the latest version.

## Check the audit log

Send a GET request with the same header. Replace `clm-example` with the
claim ID from history.

`/api/audit/entries?organization=acme&claimID=clm-example`

Each merge has one entry for `unit:write` with reason `merged`. Compare
the version and job with history. The `changes` list names `claimID`,
`baseVersionID` and `parentVersionID`. Use the base to find related commits.
The first state of a workspace under the claim of an apply job has no base: its
entry has `noState` with the value `true` in place of `baseVersionID`.
The filter applies to each page of the audit log. A page can have no entry
and a `nextPageToken`: this is normal when the entries of that page are for
other claims. If the response includes `nextPageToken`, send it as
`pageToken` with the same filter, even if the page was empty.
