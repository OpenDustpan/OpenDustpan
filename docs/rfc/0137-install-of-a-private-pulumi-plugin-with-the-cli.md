---
rfc: 137
title: Install of a private Pulumi plugin with the CLI
status: draft
created: 2026-11-30
---

# RFC 137. Install of a private Pulumi plugin with the CLI

Status: draft. This RFC holds an open question and gives a recommendation only. It decides no security semantics. It edits no ADR.

Owner decision of 2026-12-16: option 3 (a signed URL in the answer of the
backend registry route), with two fallbacks: a download with `curl` and a
token, then `pulumi plugin install --file`, and a command of the OpenDustpan
CLI that does the same steps. The guard does not get the basic scheme. The
OpenSpec change `openspec/changes/pulumi-plugin-signed-url/` holds the design.
The owner writes the ADR after acceptance.

## Problem

The change `artifact-registry-private-pulumi-plugins` lets a team publish a private Pulumi plugin and download it with a personal access token over HTTP. The command `pulumi plugin install resource <name> <version> --server <host>` does not work with a private route. The Pulumi CLI 3.262.0 sends HTTP basic credentials only when the server URL has user info (a user name and a token before the host name). It does not send `PULUMI_ACCESS_TOKEN` to a custom plugin server. The route guard accepts only the `token ` and `Bearer ` schemes (`internal/api/route/route.go`, `Guard.Authenticate`). So the CLI reaches the route with no credential and gets 401.

The question: how can the CLI install a private plugin, and what does each way expose?

## What main does today

- The OpenTofu HTTP backend accepts a token as the password of HTTP basic auth. The username is ignored (ADR 49 decision 4). The code is in `internal/api/tfe/tofuhttp.go`. A 401 carries `WWW-Authenticate: Basic realm="OpenDustpan"`.
- `route.Guard.Authenticate` does not accept the basic scheme.
- ADR 257 names the plugin download URL as the way to fetch a plugin. It has no OCI endpoint.

## Options

1. **Basic auth in the plugin download handler only, with a personal access token.** Cost: the token sits in the URL user info, in shell history, process lists and CI logs. A new auth scheme enters security code, so it needs a layer for each step of the defense-in-depth rules.
2. **Basic auth in the plugin download handler only, with a scoped read-only token.** The token can read plugin downloads of one namespace and nothing else. Cost: a new token kind, its grant, its listing and its revocation (no magic rule). The exposure of a leaked URL is small and bounded.
3. **A download-scoped token in the URL path or a signed URL.** The URL carries a short-lived value for one release. Cost: a new signing key and its rotation, and a URL that logs and proxies may store until it expires.
4. **Do nothing.** Publish and download over HTTP stay the only way. The CLI cannot install a private plugin.

## Exposure limits (all options)

- The credential must not reach the audit log, the access log or an error text.
- The handler must refuse the basic scheme on every other route (the guard stays unchanged).
- The server must audit each refusal and each download with the grant that allowed it.

## Recommendation

Option 2. A token that can only read plugin downloads limits what a URL leak gives. Option 1 puts a full access token in a URL. Option 3 adds a key to manage. This is a recommendation, and the owner decides.

## Open questions

1. Does the owner accept a new scoped token kind (option 2)? Answered 2026-12-16: no, option 3.
2. Is a change to the guard acceptable, or does the plugin handler parse basic auth by itself? Answered 2026-12-16: no change to the guard, and no basic scheme.
3. Which grant holds the scoped read right, and who lists and revokes it? Answered 2026-12-16: no new grant. The issuer needs `registry:read`, and the download checks it again.
