# Audit export API

`GET /api/audit/export` sends the audit entries of one scope as a stream of
JSON lines. The server reads the entries one at a time, so the size of the
log does not change the memory that an export uses.

## Request

| Query value | Required | Meaning |
| --- | --- | --- |
| `organization` | yes | The namespace to export, or `@server` for the installation log. |
| `format` | no | `json` (the default) or `cef`. |
| `fromSequence` | no | The first sequence to send. A positive number. The default is 1. |
| `from` | no | Send only entries with a time at or after this value, in Unix milliseconds. |
| `to` | no | Send only entries with a time at or before this value, in Unix milliseconds. |

A value that is not valid answers 400 with the code `request.invalid-query`
and writes no entry. The server never changes a value to make it valid. A
query that the server cannot read, for example with a bad percent escape or a
semicolon, gets the same answer. So does a query with a name that is not in
this table, a name with an empty value, and a name that it holds more than once.
An `organization` that is not a valid namespace name answers 400 with the code
`namespace.invalid-name`.

The route needs the action `namespace:read-audit` on the namespace, or
`server:read-audit` on `@server`.

One export runs at most 30 minutes. If it takes longer, the server ends the
transfer with an error. Start a new export with `fromSequence` set to the
first sequence that you did not get.

The server reads from `fromSequence` to the last sequence that the log holds
when the export starts. An entry that a person appends later is not in the
export. A time range reads each entry from `fromSequence` and keeps the
entries inside the range. The read has no early stop, so a clock that went
back cannot drop an entry. To skip the start of a large log, set
`fromSequence` to the first sequence that you need.

## Response

The answer is 200 with the content type `application/x-ndjson`. Each line is
one JSON object that ends with a line feed. Lines go oldest first.

A line has the fields of an entry of `GET /api/audit/entries`, and the field
`namespace`, which holds the scope of the entry. The hash covers the scope, so
a reader needs it to compute the hash again. The fields `sequence`,
`prevHash` and `hash` give the place of the entry in the chain. `prevHash` is
empty for the first entry of a scope.

If the server cannot read an entry after it sent the first line, it ends the
transfer with an error. A client must treat a transfer that did not end
cleanly as an export that is not whole.

## CEF lines

With `format=cef`, the answer has the content type `text/plain` and one
ArcSight Common Event Format line for each entry. The header is
`CEF:0|OpenDustpan|OpenDustpan|1|<action>|<kind>|<severity>|`. The version `1`
is the version of this mapping. The action is the signature ID and the kind is
the name. The severity is 3 for `success`, 5 for `failure`, 7 for `denied`
and 10 for any other outcome.

| Key | Field of the entry |
| --- | --- |
| `rt` | `atMs` |
| `suser` | `subject` |
| `src` | `sourceIP` |
| `act` | `action` |
| `outcome` | `outcome` |
| `requestClientApplication` | `userAgent` |
| `reason` | `reason` |
| `cn1` (label `sequence`) | `sequence` |
| `cs1` (label `scope`) | the scope |
| `cs2` (label `object`) | `object` |
| `cs3` (label `channel`) | `channel` |
| `cs4` (label `requestID`) | `requestID` |
| `cs5` (label `hash`) | `hash` |
| `cs6` (label `prevHash`) | `prevHash` |
| `flexString1` (label `objectID`) | `objectID` |
| `flexString2` (label `principalKind`) | `principalKind` |

A field with no value writes no key. The server escapes the backslash, the
line ends and (in the header) the pipe, and (in the extension) the equals
sign, as the CEF format requires. Every other control character (below
U+0020, U+007F to U+009F, U+2028 and U+2029) leaves as `\u` and four hex
digits, so a value never ends a line. The CEF line does not hold every field that
the hash covers (for example `tokenID`, `version` and `changes`), so the
offline check needs the `json` format. For a service principal of a namespace,
`suser` holds the ID. The CEF line does not hold `subjectName` and
`subjectNamespace`.

## The entry of the export

Before the first line, the server writes one entry with the kind `audit-read`
in the scope that it reads. The action is the read action of the route, and
the object is `audit-export <scope>` followed by the values of the request.
The entry is not in the export that wrote it. If the server cannot write it,
it sends no line. A namespace that is fenced, is not at home on this
installation, or is in maintenance mode answers 409, 421 or 503 with its own
code. Any other cause answers 500 with the code `audit.export-not-recorded`.

## Check a range with no help from the server

This check needs an export with no `from` and no `to`. A time range is a
filter, not a range that you can check: it skips entries and keeps their
sequences, so the sequences of the lines have gaps and the links between
lines break. To check a time range, find the first and last sequence that you
need, and export that range with `fromSequence`.

1. Read the lines in order.
2. Check that each `sequence` is one more than the sequence before it.
3. Check that each `prevHash` is equal to the `hash` of the line before it.
4. Compute the hash of each line again, as the guide to the audit log
   describes, from the fields of the line and its `prevHash`. Check that it is
   equal to `hash`.

The first line of a range from the middle of the log has the `hash` of the
entry before the range as its `prevHash`. The check cannot prove that this
entry is the one the log holds. To prove it, compare the first and last
`hash` of the range with a signed checkpoint or with a copy that you hold.

An entry from a time when the chain was off has an empty `hash`. The check
cannot prove such an entry unchanged.
