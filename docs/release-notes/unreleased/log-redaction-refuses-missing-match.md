### A log redaction refuses a match that is not in the log

- `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/log-redactions`
  answers 400 with the code `job.log-match-not-found` when one of the matches is
  not in the log. The error names its position, and the log does not change.
  A caller with no `job:read-logs` gets the code `job.invalid` and no position.
  Before, the server replaced the other matches and answered 200.
- After an error in the second step of a redaction, the same request again
  finishes it. A request with other matches answers 409 with the code
  `job.log-other-redaction`. Before, it answered 200 and did not replace the
  new matches.
- Matches that overlap in the log get one `[redacted]` together. Before, a part
  of a match could stay: `abc` and `cdef` made `[redacted]def` from `abcdef`.
  The field `matches` counts such a place as one.
- What to do: read the log again and send only text that it holds.
