# What the model secret filter removes

The marker `[removed: secret-like text]` replaces text that matches a
connection secret or one of the forms below. A match does not prove that
the text was a credential. For example, the filter replaces the whole
pair in `token=example` even if the value is only an example.

The agent loop does not yet use this filter. No run shows a removal count
from it. The model wrapper has no setting to disable the filter.

## Where the wrapper checks text

Before a model call, the wrapper checks the system prompt and each message,
including tool results. It checks the answer before it returns it. This
includes readable reasoning in text parts and the arguments of tool calls.
It checks decoded JSON strings, including keys, and numbers. It replaces a
number that matches with a JSON string that holds the marker.

A tool call ID, a tool name and the call ID of a tool result link a call to
its result, so the wrapper does not replace a part of them. If one of them
matches, the wrapper refuses the call before the model gets it, or refuses
the answer. It also checks the model name and the request ID of the answer.
A failure of the model that the wrapper does not know gives a general error
without the text of the provider.

An opaque part goes back to the model unchanged. The filter does not
interpret its bytes or make a readable copy.

## What matches

| Form | What the filter removes |
| --- | --- |
| Connection value | An exact sequence of at least 8 bytes. The patterns below also apply to shorter values. |
| Key or token | A word that starts with `sk-`, or a token with the prefix `sk_live_`, `rk_live_`, `ghp_`, `gho_`, `ghu_`, `ghs_`, `ghr_`, `github_pat_`, `glpat-`. Other prefixes are `xoxb-`, `xoxa-`, `xoxp-`, `xoxr-`, `xoxs-`, `AKIA`, `ASIA` or `AIza`. |
| Private key | A PEM private key block, including its start and end lines. If the end is missing, the filter removes the rest of the text. |
| JSON web token | Three parts with dots between them. The first starts with `eyJ`. The signature can be empty. |
| Authorization | An `Authorization` header or assignment with its value, or `Bearer` and the value after it. |
| Name and value | A pair with `password=`, `secret=` or `token=`. A value can have single or double quotes. |

The last two rules ignore letter case. The filter does not remove a hash,
resource ID or state version just because it looks random. It can miss a
value split across parts or written in a different encoding.

Each group of overlapping matches gives one marker and adds one to the
count. Adjacent matches give separate markers. If a text or a JSON document
exceeds 4 MiB, the filter replaces the whole input with one marker.

The separate [connection document](agent-connection.md) check also looks
for short secret item values. Its error names the top-level field so that
the error does not repeat a value or a key that contains it. The connection
route does not yet call this check.
