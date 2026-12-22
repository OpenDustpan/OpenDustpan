S='/tmp/claude-0/s/555654994712/scratchpad/'
TAIL='''
## Use of AI tools

- Tool: Claude Code
- Parts it wrote: the code, the tests, the documentation and this text

## Checklist

- [ ] I understand all of this change and can explain it without the help of a tool.
- [x] Each commit is signed off (`git commit -s`).
- [ ] `make check` passes with zero findings. The output is below.
- [ ] A change to an endpoint passes `make e2e`.
- [x] A change that a user can see has its page in the user documentation.

## Output of `make check`

`make check` was not run as a whole. These checks ran on the branch:

```text
@@CHECKS@@
```

**Not run, left to CI:** @@NOTRUN@@

🤖 Generated with [Claude Code](https://claude.com/claude-code)
'''
A='''## What changed and why

Change: openspec/changes/sign-in-methods

Part 3a of 4: sign-in through a trusted header, in the `jwt` mode only. It is stacked on `claude/cas-sign-in-provider`. It carries the tasks 3.1 to 3.3 and 3.5 to 3.7 and the tests 1.5a, 1.6 and 1.7. The removal of forged headers in front of the routes (3.4, and with it 1.8) is part 3b.

The header adapter was on main, but no setting could turn it on. It also had a mode that trusts a plain header with no signature. A person who can reach the server around the proxy could then sign in as anyone.

- The plain mode is gone from the adapter. The header must hold a signed token.
- An administrator creates a provider with the mode `header` and the object `header`: the preset (`custom`, `google-iap` or `aws-alb`), the name of the header, the issuer, the audience, the key URL or the ARN of the load balancer, and the list of proxies. The list is required. The API refuses a range with host bits, a range that holds each address, and an IPv4 address in the IPv6 form.
- `GET /api/server/sign-in/{provider}` reads the header and opens the session. There is no callback for this kind of provider.
- A connection from an address that is not in the list gets 401 with the code `sign-in.untrusted-proxy`. The audit entry holds the address of the TCP connection, never an address from a forwarded header.
- The provider ID is bound to the issuer and to the key URL or the ARN. A change of either is refused.
- The read of the keys goes through the egress rules. The API also refuses a key URL that these rules refuse, for example a private or a loopback address.
- A person who signs in this way gets the new principal source `header`.
- The guide is `docs/guides/trusted-header-sign-in.md`.

### For the security review

- A proxy gives no fresh authentication. `fresh=1` for such a provider answers 400 with the code `sign-in.fresh-unsupported`, and the provider does not count for the fresh step.
- `autoCreate` defaults to true, as for the other modes.
- A key URL or an ARN is part of the binding, so a load balancer that is made again needs a new provider ID.
- There is no setting for a groups claim.
- `headerauth.FactsOf` reads the header, and not `apidesc.Header`. An administrator selects the header name, so the list of declared headers of the API description cannot hold it. The lint rule for direct header reads covers `internal/api/server`, and not `internal/headerauth`.
- A provider that goes off during a sign-in gives 404, as an unknown provider does, with one denied audit entry.
- `WithSignInLoopbackForTests` covers the key URL too. No flag and no setting reaches it.

### Differences that task 0.1 found

- `RefusedError` needs no new field: its reason already is the code.
- Main had no principal source for the header.
- The settings are plain fields on the provider types, because the SDK surface check refuses a new exported type in `pkg/session`.
- The line numbers in the change moved. The facts hold.

### Scenarios, tests and the failure on main

| Scenario | Test | Before the change |
| --- | --- | --- |
| Header provider with an empty or a bad list | `TestValidateHeaderProviders`, `TestHeaderProviderRequests` | Does not compile: the fields do not exist. `Validate` refuses each header provider |
| The mode `plain` | `TestNewRefusesThePlainMode` | `headerauth_test.go:662: New() with the mode plain = <nil>, want trusted header configuration is not valid` |
| A peer in an IPv6 range | `TestAPeerInsideAnIPv6RangeIsTrusted` | Passes on main: a guard, see the table below |
| A forwarded header names a proxy | `TestAForwardedForHeaderDoesNotMakeAPeerTrusted` | Passes on main: a guard, see the table below |
| An unlisted address | `TestCompleteUntrustedProxyCodeAndPeer`, `TestHeaderSignInRefusals` | Does not compile: `Request.Peer` does not exist |
| A forged, an expired and a missing token | `TestHeaderSignInRefusals` | The API refuses the provider |
| Sign-in through the proxy | `TestHeaderSignInRoutes` | The API refuses the provider |

### Guards removed for a test

Each row is one temporary edit. The named test failed each time, and the code was restored.

| Guard removed | Test that fails |
| --- | --- |
@@MUT@@
'''
B='''## What changed and why

Change: openspec/changes/sign-in-methods

Part 3b of 4: the server removes forged trusted headers in front of each route. It is stacked on `claude/trusted-header-sign-in`. It carries task 3.4 and finishes test 1.8.

Part 3a refuses a header from an unlisted address at the sign-in. Any other handler could still read the header. Now no handler sees it.

- `headerauth.Strip` removes the header of each enabled header provider, in each spelling, unless the connection comes from a proxy of a provider that reads this header. Two providers can share a header.
- `RemoveUntrustedHeaders` wraps each route of the server, so the APIs of the tools have it too. The probes under `/health/` skip it, because they read no header and must not wait for the database.
- A removed header writes one denied audit entry through the denial limiter, with the provider and the address of the connection. A refused sign-in writes its own entry, and the removal then writes none.

### For the security review

- The server reads the list of providers at most once in 10 seconds. A change of a provider applies to the removal after at most 10 seconds, and to a sign-in at once. The guide states this.
- A read of the list that fails keeps the last list and writes a WARN line. With no earlier list, nothing is removed. The sign-in method still checks the address and the signature of each token by itself, and a test proves it without the removal.
- The first request after the start waits for the read, at most 2 seconds.

### Scenarios, tests and the failure before this part

| Scenario | Test | Before |
| --- | --- | --- |
| A forged header never reaches a handler | `TestForgedHeaderNeverReachesAHandler`, `TestStripRemovesForgedHeadersOfAnUntrustedPeer` | `RemoveUntrustedHeaders` does not exist |
| One entry with the address of the connection | `TestForgedHeaderNeverReachesAHandler`, `TestRemovedHeaderIsRecordedAfterAPanic` | `RemoveUntrustedHeaders` does not exist |
| Two providers share a header | `TestStripSharesAHeaderBetweenProviders` | `Strip` knew one provider |
| A change of the list | `TestRemovedHeadersFollowTheProviders` | `RemoveUntrustedHeaders` does not exist |
| The database does not answer | `TestRemovedHeadersKeepTheLastProviders` | `RemoveUntrustedHeaders` does not exist |
| The sign-in checks the address alone | `TestHeaderSignInChecksThePeerWithNoRemoval` | Behavior of part 3a |
| The server uses the removal | `TestTrustedHeaderThroughTheServer` | See the row "no removal in front of the routes" below |

### Guards removed for a test

Each row is one temporary edit. The named test failed each time, and the code was restored.

| Guard removed | Test that fails |
| --- | --- |
@@MUT@@
'''
C='''## What changed and why

Change: openspec/changes/sign-in-methods

Part 4 of 4: the end-to-end matrix of the sign-in methods. It is stacked on `claude/trusted-header-removal`. It carries the tasks 1.10 and 5.1. It changes tests only.

`TestSignInMatrix` signs a person in with OpenID Connect, LDAP, plain OAuth 2.0, CAS, a trusted header and a passkey, with no second factor, over TLS, on SQLite and PostgreSQL. Each session makes a personal access token. `pulumi up` and `tofu apply` then write state with that token. The audit log must hold one entry for each sign-in. The header step also sends a forged token, which gets 401.

- The matrix runs against the in-process server only. The server binary refuses the test LDAP directory, the test CAS server and the test key URL, because they are on the loopback. With `E2E_SERVER=binary` the test is skipped and says so.
- The passkey runs on a server of its own, because it needs a host name in the public URL.

### Failure on main

Main has no `CASIdentityProvider` and no `HeaderIdentityProvider`, so the test does not compile there. The API of main also refuses a provider with the mode `cas` or `header`.

### Measurement of the quality target

The design asks for at most 5 ms at p95 for the header check with a cached key. A temporary test ran 2000 checks of an ES256 token in the adapter: p50 0.10 ms, p95 0.22 ms. It did not go through a database or HTTP.
'''
CI='the complete store suites, each `-race` run, nilaway, govulncheck, semgrep, trivy, trufflehog, the license check'
def muts(*fs):
    out=[]
    for f in fs:
        for l in open(S+f):
            p=[x.strip() for x in l.split(' | ')]
            if p[0]=='KILLED': out.append('| %s | %s |'%(p[1],' '.join('`%s`'%t for t in p[2].split('|'))))
    return '\n'.join(out)
def write(slug,body,checks,notrun,mut=''):
    t=(body+TAIL).replace('@@MUT@@',mut).replace('@@CHECKS@@',checks.strip()).replace('@@NOTRUN@@',notrun)
    open(S+'pr-'+slug+'.md','w').write(t)
