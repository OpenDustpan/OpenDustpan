## Contract

`CheckHandoffToken(sha256, kind, now)` answers as `OpenSession` would and changes nothing: not found for an unknown hash or the other kind, `ErrTokenUsed`, `ErrTokenExpired`, `ErrClaimLost`. `NewHandler` refuses a session store without it.

## Layers

`OpenSession` checks the token again when it opens the session. The new check does not rely on it. The handler test counts the nonces that the store keeps for a made-up token, an expired token and a lost claim (none) and for a live token (one), and it fails when the check is removed.
