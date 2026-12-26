## Context

`Sessions.Authenticate` checks the time limits before it checks the owner, the generation and the inactivity of the account. So a session with two causes reads as ended by time.

## Decisions

1. `Sessions.Authenticate` checks the time limits last. A session with another cause to end returns that cause.
2. Only time gives `session.EndedByTimeError`. It wraps `session.ErrUnauthenticated`, so a caller that does not know it still refuses.
3. The error carries the subject of the owner. The cookie check refuses an owner that no session can act as, for example a dev person, with the plain error. On a server that is not a dev installation, the refusal of a dev person now writes its audit entry for a session past its time too.
4. `sessionauth.ErrEndedByTime` wraps `identity.ErrUnauthenticated`. `errcode.Unauthenticated` picks the code for each API, as `errcode.Forbidden` does for a 403.
5. The message stays `unauthenticated`. A program reads the code.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| session service | A session with another cause never gets the error of time, and the error never gives a session. | `TestTimeGivesEndedByTimeError`, `TestOtherEndsGiveNoEndedByTimeError` |
| cookie check | An owner that no session can act as gets the plain error. The error of time signs nobody in. | `TestEndedByTime` |
| HTTP | Each cause other than time gives one same body. | `TestOtherEndsKeepThePlainRefusal` |

## Risks

- A sign-out of a session that is past its time also answers `session.ended-by-time`. The console must treat its own sign-out as a sign-out, and not keep the text.
- No e2e step waits for the end of a session, because the shortest idle limit is minutes. The HTTP tests move the clock.
