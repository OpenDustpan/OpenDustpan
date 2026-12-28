## Context

A sink names its secret items by refs in a fixed order: the URL first, then the signing keys. `Subscriptions.PutSink` already adds and drops items in one fenced transaction with one audit entry.

## Decisions

1. **No new port method and no schema change.** An add writes the sink with one more ref and one new sealed item. A delete writes it with one ref less, and the store deletes the item.
2. **One rule for "another place".** `notify.Sink.SendsElsewhere` holds the rule, and both SQL stores and the memory store of the suite call it.
3. **The ID of a key is its ref.** A ref is random, names one value for good, and is no secret.
4. **The dispatcher reads again.** The sink and its secrets are two reads. When the secrets do not open and the sink has another version by then, or the read of the version fails, the attempt is temporary. An attempt that a change overtook does not count toward the suspend after 24 hours of failures.

5. **The store appends the notice.** `notify.Sink.SigningKeyNotice` makes it from the refs before and after the write, and `PutSink` appends it in its transaction. So no change of a key commits without its notice, whichever caller makes it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| route | Both routes need `namespace:manage-notifications` on the namespace | The route tests deny the action and send no token |
| service | At most two keys, never none, webhooks only, and only a key of this sink | A third key, a delete of the only key, of the URL item, of a key of another sink, and of a chat token |
| domain | `Sink.Validate` refuses a webhook with no key or more than two | The table of `Validate` in `pkg/notify` |
| store | Fence, version, and a ref that names one value for good | The conformance cases of `PutSink` |
| answer | The value shows once. A replay names the ID | The API test searches each read, audit entry, log line and stored item |

## Risks

- A person who deletes the old key too early makes the receiver refuse requests. An answer 400, 401 or 403 abandons the delivery at once. The guide says to remove the old key from the receiver before the test, and how to redeliver.
- A receiver that compares the whole header refuses each message as soon as there are two keys. The guide makes this its first step.
- The restore of an older backup brings back a key that a person deleted after it.
