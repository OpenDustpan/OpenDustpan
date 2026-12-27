### The audit entry of a refused profile write says why

- The entry has a fixed `reason` for each kind of refusal, and the revision to look at in
  `version`. It names no login block and no other profile.
- A rollback, a save, a move of a tag or a retract that a stored text stops now writes an
  entry with the outcome `failure`. Earlier builds wrote none. The same applies when a
  profile that the document reads is deleted during the write.
- A server with no key-encryption key, or with another one, now answers 500 to a
  create, a save or a rollback with a `$sealed` value. It answered 400, as if the document were wrong.
- A refused delete or restore of a profile keeps the reason that the person gave in the
  change `given reason`, and no longer in `reason`.
- A refused rollback no longer shows the size of the old document, or that it holds a
  sealed value or a block with a source, to a caller with no `profile:read`.
- What to do: a rule on the `reason` of a refused profile delete or restore must read the
  change `given reason`.
