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
`claim` is empty and `claimLabel` says `no claim`.

For example, two jobs plan from version A. The first commits B and the
second commits C. Both have base A. The parent of B is A and the parent
of C is B. Each commit has its own claim.

A page holds up to 100 versions. To read earlier versions, subtract one
millisecond from the last `finalizedAtMs` value, convert that Unix time in
milliseconds to RFC 3339 and use it as `at`.

## Check the audit log

Send a GET request with the same header. Replace `clm-example` with the
claim ID from history.

`/api/audit/entries?organization=acme&claimID=clm-example`

Each merge has one entry for `unit:write` with reason `merged`. Compare
the version and job with history. The `changes` list names `claimID`,
`baseVersionID` and `parentVersionID`. Use the base to find related commits.
The filter applies to each page. If the response includes `nextPageToken`,
send it as `pageToken` with the same filter, even if the page was empty.
