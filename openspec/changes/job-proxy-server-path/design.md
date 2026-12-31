## Context

The job proxy reserves the places for the records of a request before the request starts. With no place, or after the server refused the records, it answers 503 to each request. A step can fill the 256 MiB record budget in a few minutes, and then the launcher cannot save the last state or report the end of the phase. The project owner accepted a narrow exception to ADR 330 decision 10 on 31 December 2026 (ADR 485).

## Decisions

1. **The peer decides.** The job proxy knows from its assignment which exact host and port is the configured OpenDustpan server of the phase. Only a CONNECT to this target can go on with no record. The same host with another port is a host of the rules, and the exception denies it. The outbound guard resolves the target, checks each address, and pins the dial to the checked address; the job proxy preserves TLS verification and the normal server authorization.
2. **Two reasons only.** The tunnel goes on when the buffer of 10,000 records is full, and when a sink refused the records. It does not go on after the job proxy closed or after the phase ended, also not when the phase ends between the record reserve and the start of the tunnel.
3. **It counts.** Each such tunnel adds one to the number of the missing requests in the end mark. The job shows its connection records as not complete with the number, and the audit entry of the end of the phase names the number. When the records close with one or more missing requests, the coordinator writes an error log line with the operation and the number, so that the runner operator gets the alert.
4. **No change on the server.** The authorization, the lock of the state and the audit log of the server do not depend on the job proxy. TLS stays end to end through the tunnel. The server destination must be dedicated: a CONNECT proxy cannot enforce HTTP paths inside TLS, and a shared endpoint that can forward arbitrary traffic needs a dedicated destination before this exception is safe.

## Security

| Layer | Rule | Hostile test |
| --- | --- | --- |
| job proxy destination | Only the exact configured server host and port passes, and only with the two record errors. Another host and another port get 503. | `TestOnlyTheServerTargetPassesWithNoRecord`, `TestOnlyTheServerPassesWithNoRecord`. |
| destination pinning | The dial uses the address that the outbound guard checked. | `TestGuardDialUsesCheckedAddress`, `TestReboundAddressFailsClosed`. |
| TLS and authorization | The built-in server rule is mode tunnel, a rule of the job cannot give it another mode, and the server keeps its own authorization. | `TestJobRulesCannotWidenServerTunnel`, `TestOnlyTheServerTargetPassesWithNoRecord`, and the server route tests. |
| limits | The tunnels to the server have their own limit of 64. | `TestServerSlots`, `TestServerSlotLimit`. |
| phase end | No tunnel passes after the phase ended, including one admitted with no record before the end. | `TestTheEndOfThePhaseWins`, `TestFinalErrorStopsEachRequest`, `TestOnlyTheServerPassesWithNoRecord`. |
| records and operator alert | Each omission counts in the end mark, the phase audit and an error log line with the operation and the number. | `TestQueueEnd`, `TestOnlyTheServerTargetPassesWithNoRecord`, `TestMissedServerTunnelIsLogged`, `TestLostRecordsAreLogged`. |

## Risks

- A step that fills the records hides the times of its later tunnels to the server. The job says that records are missing, and the server has its own records of the calls.
- A CONNECT proxy cannot enforce HTTP paths inside TLS. A shared endpoint that can forward arbitrary traffic needs a dedicated destination before this exception is safe.
