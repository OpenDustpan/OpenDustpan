### A refused profile request answers a server error when its audit entry is missing

- Some refusals need the profile or its document, for example a cycle of imports or
  a flag change without `profile:manage`. When the server cannot write the audit
  entry of such a refusal, the answer is now a fault, most often 503 or 500. Earlier
  builds answered the refusal, for example 403. The server log holds a warning with
  the action and the outcome. A caller that lacks the action of the route itself
  still gets 403.
- A save with `merge: false` in an import now writes an audit entry with the outcome
  `failure`. A save, a rollback or a move of a tag to a login block with a flag that
  reads a value outside its document writes one too.
- What to do: send the request again after the database answers. If a client reads
  403 as "stop", let it read 503 and 500 as "try again".
