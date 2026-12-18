# Choose the fields of a model connection

This guide shows the two wire formats of a model connection and the fields
that change between model servers. One adapter serves each format. A
difference between two servers is a field of the connection document. It is
not a change of the program.

The adapters work with any server that speaks the format. The server has no
default model, no default provider and no default field value that depends
on a host name.

No route writes a connection document yet. Use this page to prepare the
document. The routes that read the connection and the formats are in the
guide [Document the model connection](agent-connection.md).

## The formats

| `format` | Path that the adapter adds to `baseURL` | Use for |
| --- | --- | --- |
| `chat-completions` | `/chat/completions` | Servers that take a `messages` list and answer `choices`. |
| `messages` | `/messages` | Servers that take a `system` field and `messages` with content blocks, and answer content blocks. |

A document with another format is refused. The format `responses` is not
supported yet.

## The fields that differ between servers

| Field | What it sets | When to change it |
| --- | --- | --- |
| `outputTokens.field` | The name of the body field that limits the output tokens. | A server refuses `max_tokens`. Set the name that the server documents, for example `max_completion_tokens` or `max_output_tokens`. |
| `tools.choice` | `auto` sends `tool_choice`. `omit` sends none. | A server refuses `tool_choice`. |
| `tools.parallel` | `on` or `off` sets the field for parallel tool calls. `omit` sends none. | A server needs `on` for more than one tool call in a turn, or refuses the field. |
| `transport` | `whole` asks for one answer. `stream` asks for a stream that the adapter reads to the end. | A gateway closes a connection that is idle during a long answer. |
| `reasoning.keep` | The reasoning parts that go back to the server. For `chat-completions` an entry is a path in the answer, for example `reasoning_details`. For `messages` an entry is a block type, for example `thinking`. | A model needs its earlier reasoning in the next request. |
| `cache.mode` | `none` and `automatic` add no field. `breakpoints` adds three `cache_control` blocks: the tools, the system prompt and the last message. | A server takes `cache_control` blocks. |
| `conversationKey` | The header names and the body field that get the conversation key. | A server uses a key to match a cache or a session. |
| `providerFields` | Extra fields of each request body. | A server needs a field that the adapter does not know. |
| `errors.quota` and `errors.contextTooLong` | The `error.type` and `error.code` values of a used-up plan and of a context that is too long. | The answer of a server names its own values. |
| `rateLimit.waitHeaders` | The headers that hold the wait of a rate limit. The default is `retry-after`. | A server uses another header. |
| `requestIDHeaders` | The headers that hold the request ID of the server. | You want the ID for support. |

The adapter acts only on these fields. It sends no `temperature`, no
`top_p` and no other sampling field.

## Fields that the document cannot set

The adapter writes some body fields itself. The document is refused when
`providerFields` holds one of them, or a path below one of them:
`model`, `messages`, `system`, `input`, `tools`, `tool_choice`,
`parallel_tool_calls`, `stream`, `stream_options`, the field of
`outputTokens`, the body field of `conversationKey` and `cache_control` at
each level.

The adapter never sends a field that names an end user. The document is
refused when `providerFields` holds `user`, `safety_identifier` or
`metadata.user_id`, and when `headers` holds a header such as `X-User-Email`.

A `reasoning.keep` entry that the adapter owns is refused. For
`chat-completions` these are `content`, `tool_calls` and `role`. For
`messages` these are `text`, `tool_use` and `tool_result`.

## The conversation key

The key is the same for each call of one conversation and differs between
conversations. It is the first 26 characters of the lower-case base32 of an
HMAC-SHA256 over the ID of the first run of the conversation. The key holds
no run ID, no person, no namespace and no name. With no header and no body
field in `conversationKey`, the adapter sends no key.

## Errors

The adapter reads the status and the `error.type` and `error.code` members
of the error body. It never reads the text of the error.

| Answer | Result |
| --- | --- |
| 401, 403 | The credential is refused. The run stops. |
| 402, or 429 with a value of `errors.quota` | The plan is used up. The run stops. |
| Other 429 | A rate limit. The adapter reads the wait from the headers. A wait above 5 minutes stops the run. |
| 408, 409, 500 to 504, 529, a broken stream | The server is not available. The turn tries again. |
| 400 or 413 with a value of `errors.contextTooLong` | The context is too long. The run stops. |
| Other 4xx | The request is refused. The run stops. |

A wait is a number of seconds, a number of milliseconds for a header name
that ends in `-ms`, a duration such as `1.5s`, an HTTP date or an RFC 3339
time.

When a server refuses the output token field, the error says: the server
refused the request. Set `outputTokens.field` to the name that the server
documents, for example `max_completion_tokens`.

## Limits of a call

A call takes at most 10 minutes. A stream that sends no byte for 2 minutes
fails. An answer is at most 4 MiB. The client follows no redirect and uses
no proxy. It checks each resolved address when it opens a connection. An
address of the always-denied list is refused, also when the allowlist has a
rule for it. This list holds the link-local range, the cloud metadata
addresses and the unspecified, broadcast and multicast addresses. A
loopback address is refused unless a CIDR rule names the range and the port
of the server.

## Examples

Each example is a full document. Replace each `itm-` reference with the
reference of your own secret item.

A model server on the same host. The egress allowlist needs a CIDR rule for
`127.0.0.1/32` with port 8081.

```json
{
  "version": 1,
  "format": "chat-completions",
  "baseURL": "http://127.0.0.1:8081/v1",
  "model": "local-model",
  "auth": { "none": true },
  "outputTokens": { "field": "max_tokens", "max": 4096 },
  "tools": { "choice": "auto", "parallel": "omit" }
}
```

A gateway that needs `max_completion_tokens`, a key in a header, one more
header and reasoning parts that go back:

```json
{
  "version": 1,
  "format": "chat-completions",
  "baseURL": "https://gateway.example.com/v1",
  "model": "gateway-model",
  "auth": { "header": "Authorization", "prefix": "Bearer ", "secret": "itm-abc1" },
  "outputTokens": { "field": "max_completion_tokens", "max": 8192 },
  "tools": { "choice": "auto", "parallel": "on" },
  "reasoning": { "keep": ["reasoning_details"] },
  "conversationKey": { "headers": ["x-session-id"], "prefix": "conv_" },
  "providerFields": { "reasoning": { "effort": "medium" } }
}
```

A hosted API of the `messages` format, with cache blocks and a stream:

```json
{
  "version": 1,
  "format": "messages",
  "baseURL": "https://api.example.com/v1",
  "model": "hosted-model",
  "auth": { "header": "x-api-key", "prefix": "", "secret": "itm-abc2" },
  "outputTokens": { "field": "max_tokens", "max": 8192 },
  "tools": { "choice": "auto", "parallel": "on" },
  "transport": "stream",
  "reasoning": { "keep": ["thinking"] },
  "cache": { "mode": "breakpoints", "ttl": "5m" },
  "errors": { "quota": ["billing_error"], "contextTooLong": ["request_too_large"] }
}
```
