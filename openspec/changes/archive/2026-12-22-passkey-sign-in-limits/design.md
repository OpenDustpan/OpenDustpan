## Context

Before this change, `finishPasskeySignIn` asked the failure budget first. So the callers of one address shared one switch for all of its passkey sign-ins.

## Decisions

1. **The challenge comes before the budget.** The route opens the sealed cookie and uses the challenge up in `signinchallenge.Used`. Only then it reads the body. Without a valid, unused challenge there is no signature check.
2. **Lanes.** `turngate.Gate` gives a fixed number of places and serves the waiting keys in turns. `mfasvc.Lanes` holds three gates: the lookups of one address, the common checks, and the checks of break-glass accounts. The service reads the passkey and its person before it takes a place.
   `mfasvc.glassHints` holds a queue for each break-glass passkey that the process knows, by the digest of its credential ID. Such an end does not take a lookup of its address. `turngate.Cap` bounds the ends in the common queue.
3. **The same work for an unknown passkey.** The service checks the response against a decoy key and drops the private part of that key.
4. **One place for the entries.** The service writes an entry only while the budget has a unit. It returns `ErrNotRecorded` for each other refusal, and the route records that one through the limiter of the refusals.
5. **The start has its own waiting gate.** `authgate.Gate.Take` spends a unit in one step and says whether it slowed the request.
6. **The count of the break-glass failures is outside of the requests.** `mfasvc.glassFailures` keeps them in memory, and `RunGlassFailures` writes them with one worker. `CountGlassFailures` writes the rest when the server stops. `Server.WatchSignIns` runs both, also for a program that serves the handler by itself.
7. **Requests share the read of the allowlist settings.** `sharedAllowRead` lets a request join only a read that did not begin yet. It is not a cache.
8. **The limiter key holds the kind of the sign-in.** A provider with the ID `passkey` has another key than the passkey sign-in.

## Structure

- `signinchallenge.Used` has unexported fields and the constructor `NewUsed`. The route can get the claims of a challenge only through `takeChallenge`, which uses it up.
- `mfasvc.Lanes` has unexported fields and the constructor `NewLanes`, which gives one common place at least.
- `mfasvc.glassHints` gives only a queue. It has no method that says whether an ID is known, so no code can use it for a decision.
- `mfasvc.New` refuses a configuration with no reader of the principals, so no service runs without the lane of the break-glass accounts.
- `signInRoute` holds the kind apart from the provider ID, so two routes cannot have one key.

## Layers

| Layer | What it stops alone | Hostile test |
| --- | --- | --- |
| Budget of the starts | Many starts of one address | `TestWebauthnStartsUseTheResolvedSourceAddress` |
| Budget of the failures | Many ends with no challenge, and many entries | `TestWebauthnFailuresUseTheResolvedSourceAddress` |
| Used challenges in memory | Many checks for one challenge | `TestPasskeySignInChallengeGivesOneTry` |
| Record in the database | A second session for one response | `TestPasskeySignIn` (e2e, a new server process) |
| Lanes | A flood that takes the check of a break-glass account | `TestBreakGlassHasItsOwnLane` |
| Queue of a known passkey | A flood that takes the lookups of the address | `TestKnownBreakGlassPassesAFloodOnASlowDatabase` |
| One worker for the counts | A flood with a stolen credential ID | `TestFloodOfFailuresHasOneWriter` |
| Shared read of the allowlist | A flood that takes the connections before the queue | `TestSharedAllowRead` |
| Limit of the waiting ends | A flood that fills the memory | `TestWaitingEndsAreBounded` |
| Decoy | A caller who looks for credential IDs | `TestSignInCheckTakesTheSameWork` |
| No credential ID for the public | A caller who wants to fill the break-glass lane | `TestNoPublicRouteNamesABreakGlassCredential` |

## Contract

`POST /api/dustpan/v1/sign-in/passkey/begin`: public. 200 with the options and the cookie. Never 429.

`POST /api/dustpan/v1/sign-in/passkey/finish`: public. New answers:

- 429 `auth.rate-limited`: no valid, unused challenge, and the failure budget is spent.
- 503 `mfa.sign-in-busy` with `Retry-After: 1`: no free place in 5 seconds. The answer keeps the cookie.

`GET /api/dustpan/v1/settings`: action `server:read-settings` on the installation, with the `ETag` of the revision. Two new members of the answer, which can be `null`:

- `clientAddress`: `untrustedForwarder` (`null`, or `lastSeenAt` as an RFC 3339 string in UTC and `peer` as a string), `trustedProxyHeader` (string), `trustedProxies` (array of strings).
- `passkeySignInLimits`: `starts`, `startRefillSeconds`, `startDelaySeconds`, `failures`, `failureWindowSeconds`, `lookupsAtOnce`, `lookupsAtOnceOfServer`, `waitingFinishes`, `waitingFinishesOfServer`, `breakGlassReloadSeconds`, `checksAtOnceOfServer`, `breakGlassChecksAtOnceOfServer`, `checkWaitSeconds`, `usedChallengesOfServer` (integers; each name with `Seconds` is in seconds).

The answer to `PATCH` does not change. There is no change of a port, of the stored schema or of CLI output.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Open the cookie | The key ring cannot answer | The person tries again | 503, no unit spent, one entry in a minute |
| Read the passkey or its person | The store cannot answer | The person tries again | 503, no unit spent, one entry in a minute |
| Wait for a place | 5 seconds end | The client sends the same response | 503, the challenge stays good |
| Hold one more end | The limit is reached | The client sends the same response | 503 at once, the challenge stays good |
| Load the break-glass passkeys | The store cannot answer | The next load, after a minute | The last set stays, one line in the log |
| Write the count of the break-glass failures | The store cannot answer | None | The failures are lost, one line in the log |
| Write the record of the use | The store cannot answer | The person tries again | 503, no session |

## Risks

- A stolen credential ID of a break-glass account lets a caller fill its lane. The finish then waits its turn, as in the common lane.
- With more than one server process, a challenge gives one try for each process. A try costs one check, and a signature cannot be guessed.
