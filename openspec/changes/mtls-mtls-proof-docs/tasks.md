## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing e2e first

The bundle and exchange changes are archived. The missing revocation source still blocks a successful exchange.

- [ ] 1.0a Request a client certificate for the exchange route only, never on the main listener. Ignore forwarded certificates. The main listener stays at `tls.NoClientCert`, with a test that fails when it requests a certificate. Go cannot request a certificate after routing, so this needs a separate exchange listener. Deferred: the server has no second listener now, and this change adds no port, configuration or API field. The project owner decided to defer the exchange listener until 1.0b supplies the revocation source (owner, 2026-12-17). Until 1.0b lands, even a valid chain stops before rule matching, so a listener alone gives no successful exchange. Decide the listener shape again when 1.0b starts.
- [ ] 1.0b Supply an operator revocation source to newMtlsExchange in pkg/dustpan/trustrules.go. Keep refusing unknown status. Until this exists even a valid chain stops before rule matching. This blocks 1.1, 1.3 and the successful CLI and guide checks in section 3.


- [ ] 1.1 Add failing e2e step in e2e/mtls_proof_test.go (NEW): valid SPIFFE ID exchange on POST /api/dustpan/v1/namespaces/{namespace}/trust-rules/exchange with a client certificate, then pulumi up and tofu apply with the exchanged token (kind `mtls-exchange`, credential `trust-token`). Check: e2e TestMtlsProofPulumiTofu fails on main (the NEW test `TestMtlsProofPulumiTofu` is not on main), passes with the change.
- [x] 1.2 TestMtlsProofRefusals drives the in-process HTTPS exchange on both stores. A forwarded certificate without a handshake certificate, a foreign CA, an expired leaf and unknown revocation each return their own 401 code, no token field and one denied audit entry without a token ID. With the binary, each case calls each backend instance directly and gets 401 `mtls.no-client-certificate`, because the main listener requests no certificate. Each instance writes one denied entry. The binary cases with a certificate wait for 1.0a.
- [ ] 1.2a Cover revoked certificates and unmatched SPIFFE IDs after 1.0b.
- [ ] 1.3 Add failing e2e grant and lifetime checks in e2e/mtls_proof_test.go (NEW) with the exchanged token (kind `mtls-exchange`, credential `trust-token`) from POST /api/dustpan/v1/namespaces/{namespace}/trust-rules/exchange: 403 within grants, 401 after expiry or revoke. Check: e2e TestMtlsProofGrants shows 403 and 401 cases. Confirmed by: CI (the agent writes the e2e test).

## 2. Side effects (computed from main)

- [ ] 2.1 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.

## 3. Definition of done

- [ ] 3.1 Wire the e2e step with test CA, SPIFFE ID certificate, trust bundle, and trust rule fixtures against POST /api/dustpan/v1/namespaces/{namespace}/trust-rules/exchange and the exchanged token (kind `mtls-exchange`, credential `trust-token`). Check: make e2e MTLS=1 runs the new steps against the real binary over TLS.
- [ ] 3.2 Write the mTLS docs page in docs/guides/mtls.md (NEW) with bundle, rule, exchange, CLI use, safe transport, and TLS proxy rule. Check: Each shell block of the docs page runs as written on a new install. Confirmed by: CI (an e2e step in the NEW file e2e/mtls_mtls_proof_docs_docs_test.go runs each command of the docs page against the e2e test server). `make docs-lint` passes on each edited guide.
- [ ] 3.3 Agent pre-run (human run-through in person-steps (mtls-mtls-proof-docs 3.3)): Run a usability check and record where the path costs time. Check: The persona reaches both CLI runs from the docs page alone. Record the transcript in the pull request body.
- [ ] 3.4 Pass the definition of done for POST /api/dustpan/v1/namespaces/{namespace}/trust-rules/exchange with the exchanged token (kind `mtls-exchange`, credential `trust-token`): wiring, route actions unchanged, e2e step, docs page, usability check. Check: make check reports zero findings and make e2e passes. Confirmed by: CI (the agent runs the fast checks only).
