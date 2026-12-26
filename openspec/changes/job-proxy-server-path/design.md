## Context

The job proxy reserves the places for the records of a request before the request starts. With no place, or after the server refused the records, it answers 503 to each request.

## Decisions

1. **The peer decides.** The job proxy knows from its assignment which host and port is the server. Only a CONNECT to exactly this target can go on with no record. The same host with another port is a host of the rules.
2. **Two reasons only.** The tunnel goes on when the buffer is full, and when a sink refused the records. It does not go on after the job proxy closed or after the phase ended.
3. **It counts.** Each such tunnel adds one to the number of the missing requests in the end mark. No new field is necessary.
4. **No change on the server.** The authorization, the lock of the state and the audit log of the server do not depend on the job proxy.

## Security

| Layer | Rule | Hostile test |
| --- | --- | --- |
| job proxy | Only the server passes, and only with these two errors. | A host of the rules, the server on another port, the end of the phase, the end of the proxy. |
| limits | The tunnels to the server have their own limit of 64. | More tunnels than the limit. |
| server | Each call needs its own credential. | The tests of the routes, no change. |

## Risks

- A step that fills the records hides the times of its later tunnels to the server. The job says that records are missing, and the server has its own records of the calls.
