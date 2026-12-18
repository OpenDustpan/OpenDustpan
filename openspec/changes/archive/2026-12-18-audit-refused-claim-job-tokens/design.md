## Contract

`authenticateJobToken` records the refusal when the token service answers an error that wraps `identity.ErrUnauthenticated`. The record uses `refusal.Recorder.RecordKeyed` with the subject `unverified-launcher`, the installation object and the key hint of the reason and the client.

## Layers

The token service refuses the token and the route answers 401 without the entry. The record does not rely on either. The test sends 20 requests for each of three hostile tokens and expects one entry for each, and it fails when the record call is removed.
