### The routes of runner pools and join tokens take `Idempotency-Key`

- A request that makes, changes or deletes a runner pool, or makes or revokes a
  join token, takes the header `Idempotency-Key`. The same request with the same
  key gives the first answer again. Earlier builds ignored the header and ran
  the request a second time.
- For a join token, the second answer is 409 with the ID of the token. The
  server does not keep the secret.
- What to do: nothing. A request with no key works as before.
