### The audit log has more of the refusals of a profile

- A save with `merge: false` in an import now writes an audit entry with the outcome
  `failure`. A create, a save, a rollback or a move of a tag to a login block with a flag that
  reads something outside its document writes one too.
- A denied open now writes its audit entry also when the client closes the connection
  during the request.
- When the server cannot write the audit entry of a refused profile request, or of a
  denied purge of a deleted profile, it adds one to
  `dustpan_audit_append_failures_total`. Earlier builds only logged some of these
  failures.
- What to do: nothing. An alert on this metric now covers the profiles too.
