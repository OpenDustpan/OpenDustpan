## Confirmed by the driver
- 2.9: confirmed by the driver: go test ./pkg/dustpan/ -run TestSweepDenial -count=1
- 2.9: confirmed by the driver: go test ./internal/api/runnerapi/ -run TestSweepClaimServerFailureWritesEntry -count=1
- Operator instruction 23 (before implement): Operator note (round K16). Rulings of the lead. The spec is on main (task 2.9 Check points at pkg/dustpan; a claim that fails with an unknown error writes one denial entry with the reason server-failure). 1. A sweep claim that fails with an error that no sentinel matches answers 500 and writes one denial entry with the reason server-failure (internal/api/runnerapi/sweep_report.go claimSweep). A refused claim keeps the answer 204. Rename the test TestSweepClaimServerFailureWritesNoEntry to TestSweepClaimServerFailureWritesEntry and make it expect the entry; it fails when the write is removed. Change the comment of claimSweep to match. 2. Add four cases to TestSweepState (pkg/dustpan/sweep_state_internal_test.go): (a) a sweep that is dispatched and then claimed; (b) the order: the dispatch entry comes before the claim entry (compare At or the order of the entries); (c) MarkReleased on a canceled sweep in a real store: ErrSweepState and the status does not change; (d) MarkReleased with a foreign fence: refused, the denial belongs to the namespace ns of the sweep, never to "other". Each case fails when its guard is removed alone. 3. The tests TestSweepDenial* stay in pkg/dustpan. Keep the work of the earlier rounds (rulings of K13 to K15: audit entry on every session route; audit record of each sweep move in the same transaction; the stale own fence goes to the installation scope entry; the foreign fence goes to ns; ScanStore embeds ScanTargetStore). Keep wal_test.go as on main. No nolint. Nothing under openspec/. Operator note (round K16). Rulings of the lead. The spec is on main (task 2.9 Check points at pkg/dustpan; a claim that fails with an unknown error writes one denial entry with the reason server-failure). 1. A sweep claim that fails with an error that no sentinel matches answers 500 and writes one denial entry with the reason server-failure (internal/api/runnerapi/sweep_report.go claimSweep). A refused claim keeps the answer 204. Rename the test TestSweepClaimServerFailureWritesNoEntry to TestSweepClaimServerFailureWritesEntry and make it expect the entry; it fails when the write is removed. Change the comment of claimSweep to match. 2. Add four cases to TestSweepState (pkg/dustpan/sweep_state_internal_test.go): (a) a sweep that is dispatched and then claimed; (b) the order: the dispatch entry comes before the claim entry (compare At or the order of the entries); (c) MarkReleased on a canceled sweep in a real store: ErrSweepState and the status does not change; (d) MarkReleased with a foreign fence: refused, the denial belongs to the namespace ns of the sweep, never to "other". Each case fails when its guard is removed alone. 3. The tests TestSweepDenial* stay in pkg/dustpan. Keep the work of the earlier rounds (rulings of K13 to K15: audit entry on every session route; audit record of each sweep move in the same transaction; the stale own fence goes to the installation scope entry; the foreign fence goes to ns; ScanStore embeds ScanTargetStore). Keep wal_test.go as on main. No nolint. Nothing under openspec/.
- Ladder round 2: step 4, implementer claude opus, reviewer claude haiku (review 1 asked for changes)
- 2.9: confirmed by the driver: go test ./pkg/runner/ -run 'TestSweepDenial' -count=1
- Operator instruction 22 (before implement): Operator note (round K15). Rulings of the lead and the spec on main (task 2.6, decision 7, task 2.9). They replace earlier notes where they differ. 1. ScanStore embeds ScanTargetStore, so CompleteScan and ScanReportKey are in the method set of ScanStore (internal/unmanaged/ports.go). Keep the split. Do not weaken the linter. Write one line in DRIVER-NOTES.md: "the PM adds the split to the spec". 2. A sweep denial that cannot be written under the namespace fence of the sweep (a stale failover version, namespace.ErrFenced) goes to the entry of the installation scope, in the same shape as the entry of a gone runner (sweep_report.go, refuseReportOfGoneRunner). The entry names the namespace, the stale version and the refusal. The warn line stays. Add the test TestSweepDenialStaleFenceInstallationScope in pkg/runner/sweep_claimer_test.go (task 2.9): stale fence, reads the installation entry, fails when that write is removed. 3. A denial of a foreign fence belongs to the namespace ns of the sweep that detected the refusal, written under the own current fence of ns. Never write into the foreign namespace "other". Fix the code, not the test: runForeignFence calls requireDenial(t, f, ns, claim.Owner, 1) and asserts that "other" has no new entry. Add TestSweepDenialForeignFenceOwnNamespace (task 2.9). If the own fence of ns is stale, item 2 applies. 4. The guard if sweep == "" (pkg/dustpan/sweep_state.go:177): keep it. Add a test that reaches it directly and a defense-in-depth comment that names the layers it does not rely on. 5. Keep the work of the earlier rounds (audit entry on every session route, audit record of each sweep move in the same transaction, context.WithoutCancel in the refusal path, stagedKey refusal). Keep wal_test.go as on main. Add no nolint. Change nothing under openspec/. Operator note (round K15). Rulings of the lead and the spec on main (task 2.6, decision 7, task 2.9). They replace earlier notes where they differ. 1. ScanStore embeds ScanTargetStore, so CompleteScan and ScanReportKey are in the method set of ScanStore (internal/unmanaged/ports.go). Keep the split. Do not weaken the linter. Write one line in DRIVER-NOTES.md: "the PM adds the split to the spec". 2. A sweep denial that cannot be written under the namespace fence of the sweep (a stale failover version, namespace.ErrFenced) goes to the entry of the installation scope, in the same shape as the entry of a gone runner (sweep_report.go, refuseReportOfGoneRunner). The entry names the namespace, the stale version and the refusal. The warn line stays. Add the test TestSweepDenialStaleFenceInstallationScope in pkg/runner/sweep_claimer_test.go (task 2.9): stale fence, reads the installation entry, fails when that write is removed. 3. A denial of a foreign fence belongs to the namespace ns of the sweep that detected the refusal, written under the own current fence of ns. Never write into the foreign namespace "other". Fix the code, not the test: runForeignFence calls requireDenial(t, f, ns, claim.Owner, 1) and asserts that "other" has no new entry. Add TestSweepDenialForeignFenceOwnNamespace (task 2.9). If the own fence of ns is stale, item 2 applies. 4. The guard if sweep == "" (pkg/dustpan/sweep_state.go:177): keep it. Add a test that reaches it directly and a defense-in-depth comment that names the layers it does not rely on. 5. Keep the work of the earlier rounds (audit entry on every session route, audit record of each sweep move in the same transaction, context.WithoutCancel in the refusal path, stagedKey refusal). Keep wal_test.go as on main. Add no nolint. Change nothing under openspec/.
- Ladder round 1: step 3, implementer claude sonnet, reviewer claude haiku (start)
- Ladder round 2: step 2, implementer commandcode custom:deepseek/deepseek-v4.1-flash, reviewer claude haiku (gates: gates failed (golangci-lint (touched packages and their importers), semgrep))
- Operator instruction 21 (before implement): Operator note (round K13). Rulings of the lead. They replace the upload-only line of earlier notes. 1. Every refusal that reaches the server writes one denial entry, on every session route, not only on uploads. Remove the isUpload gate in refuseSession (internal/api/runnerapi/session.go:258). Change TestSessionRefusalOnAJobRouteWritesNoEntry (internal/api/runnerapi/session_refusal_audit_test.go:469) to expect one entry for each job route (step begin, step end, finish, plan commit) and rename it. Prove by removal of the write. 2. The moves dispatch, claim and release of the sweep state (pkg/dustpan/sweep_state.go:109) each write an audit record in the same transaction as the move. Add a test for each that reads the record and fails without the write. Record this in DRIVER-NOTES.md as a deviation from the Risks text of the spec; the PM corrects the text later. 3. pkg/dustpan/sweep_report.go: failSweep and drop use context.WithoutCancel(ctx) on the refusal path. Add a test that cancels the context in the middle of the stream and expects one fail entry and no staged blob. When stagedKey refuses a key, the function writes its denial entry and fails the sweep, as the line 108 path does. Add a hostile test. 4. pkg/dustpan/sweep_claim_flow_test.go:261: openSession calls the session route over HTTP with the handoff token and takes the session ID and key from the answer (task 4.1). 5. pkg/dustpan/sweep_state.go:55 and :85: add the defense-in-depth comment on checkSweepID (names the layers it does not rely on). pkg/runner/sweep_claimer.go:161 and :165: same comment for the owner and lease checks. 6. pkg/dustpan/sweep_state_internal_test.go:260 runForeignFence: also call requireDenial(t, f, ns, claim.Owner, 1). Keep wal_test.go as on main. Add no nolint. Change nothing under openspec/. Operator note (round K13). Rulings of the lead. They replace the upload-only line of earlier notes. 1. Every refusal that reaches the server writes one denial entry, on every session route, not only on uploads. Remove the isUpload gate in refuseSession (internal/api/runnerapi/session.go:258). Change TestSessionRefusalOnAJobRouteWritesNoEntry (internal/api/runnerapi/session_refusal_audit_test.go:469) to expect one entry for each job route (step begin, step end, finish, plan commit) and rename it. Prove by removal of the write. 2. The moves dispatch, claim and release of the sweep state (pkg/dustpan/sweep_state.go:109) each write an audit record in the same transaction as the move. Add a test for each that reads the record and fails without the write. Record this in DRIVER-NOTES.md as a deviation from the Risks text of the spec; the PM corrects the text later. 3. pkg/dustpan/sweep_report.go: failSweep and drop use context.WithoutCancel(ctx) on the refusal path. Add a test that cancels the context in the middle of the stream and expects one fail entry and no staged blob. When stagedKey refuses a key, the function writes its denial entry and fails the sweep, as the line 108 path does. Add a hostile test. 4. pkg/dustpan/sweep_claim_flow_test.go:261: openSession calls the session route over HTTP with the handoff token and takes the session ID and key from the answer (task 4.1). 5. pkg/dustpan/sweep_state.go:55 and :85: add the defense-in-depth comment on checkSweepID (names the layers it does not rely on). pkg/runner/sweep_claimer.go:161 and :165: same comment for the owner and lease checks. 6. pkg/dustpan/sweep_state_internal_test.go:260 runForeignFence: also call requireDenial(t, f, ns, claim.Owner, 1). Keep wal_test.go as on main. Add no nolint. Change nothing under openspec/.
- Operator instruction 20 (before implement): Operator note (round K13). Rulings of the lead. They replace the upload-only line of earlier notes. 1. Every refusal that reaches the server writes one denial entry, on every session route, not only on uploads. Remove the isUpload gate in refuseSession (internal/api/runnerapi/session.go:258). Change TestSessionRefusalOnAJobRouteWritesNoEntry (internal/api/runnerapi/session_refusal_audit_test.go:469) to expect one entry for each job route (step begin, step end, finish, plan commit) and rename it. Prove by removal of the write. 2. The moves dispatch, claim and release of the sweep state (pkg/dustpan/sweep_state.go:109) each write an audit record in the same transaction as the move. Add a test for each that reads the record and fails without the write. Record this in DRIVER-NOTES.md as a deviation from the Risks text of the spec; the PM corrects the text later. 3. pkg/dustpan/sweep_report.go: failSweep and drop use context.WithoutCancel(ctx) on the refusal path. Add a test that cancels the context in the middle of the stream and expects one fail entry and no staged blob. When stagedKey refuses a key, the function writes its denial entry and fails the sweep, as the line 108 path does. Add a hostile test. 4. pkg/dustpan/sweep_claim_flow_test.go:261: openSession calls the session route over HTTP with the handoff token and takes the session ID and key from the answer (task 4.1). 5. pkg/dustpan/sweep_state.go:55 and :85: add the defense-in-depth comment on checkSweepID (names the layers it does not rely on). pkg/runner/sweep_claimer.go:161 and :165: same comment for the owner and lease checks. 6. pkg/dustpan/sweep_state_internal_test.go:260 runForeignFence: also call requireDenial(t, f, ns, claim.Owner, 1). Keep wal_test.go as on main. Add no nolint. Change nothing under openspec/. Operator note (round K13). Rulings of the lead. They replace the upload-only line of earlier notes. 1. Every refusal that reaches the server writes one denial entry, on every session route, not only on uploads. Remove the isUpload gate in refuseSession (internal/api/runnerapi/session.go:258). Change TestSessionRefusalOnAJobRouteWritesNoEntry (internal/api/runnerapi/session_refusal_audit_test.go:469) to expect one entry for each job route (step begin, step end, finish, plan commit) and rename it. Prove by removal of the write. 2. The moves dispatch, claim and release of the sweep state (pkg/dustpan/sweep_state.go:109) each write an audit record in the same transaction as the move. Add a test for each that reads the record and fails without the write. Record this in DRIVER-NOTES.md as a deviation from the Risks text of the spec; the PM corrects the text later. 3. pkg/dustpan/sweep_report.go: failSweep and drop use context.WithoutCancel(ctx) on the refusal path. Add a test that cancels the context in the middle of the stream and expects one fail entry and no staged blob. When stagedKey refuses a key, the function writes its denial entry and fails the sweep, as the line 108 path does. Add a hostile test. 4. pkg/dustpan/sweep_claim_flow_test.go:261: openSession calls the session route over HTTP with the handoff token and takes the session ID and key from the answer (task 4.1). 5. pkg/dustpan/sweep_state.go:55 and :85: add the defense-in-depth comment on checkSweepID (names the layers it does not rely on). pkg/runner/sweep_claimer.go:161 and :165: same comment for the owner and lease checks. 6. pkg/dustpan/sweep_state_internal_test.go:260 runForeignFence: also call requireDenial(t, f, ns, claim.Owner, 1). Keep wal_test.go as on main. Add no nolint. Change nothing under openspec/.
- Ladder round 4: step 4, implementer claude opus, reviewer claude haiku (review 3 asked for changes)
- Ladder round 2: step 2, implementer zai custom:glm-5.3-flash, reviewer claude haiku (review 1 asked for changes)
- Operator instruction 19 (before implement): Keep the committed work (41c16b0f8 holds the last round). Keep internal/store/sqlite/wal_test.go as main has it: do not edit that file and do not remove an existing //nolint line. Two review findings are open. Fix these and change nothing else. 1. internal/store/sqlite/unmanaged_scans.go:533 and internal/store/postgres/unmanaged_scans.go:513: the call saveScan(ctx, q, scanWrite{..., s: s, reportKey: completionUpdate(&s, c)}) reads s and changes it through &s in one expression. Call reportKey := completionUpdate(&s, c) on its own line before the saveScan call, and pass reportKey in the literal. Do this in both adapters. 2. internal/api/runnerapi/session.go:965: the sweep finish refusal (finish of a sweep session, 400 invalid) writes no audit entry. In the sp.sweep branch of finish, call h.recordSweepRefusal(r, c, sp.pool.Namespace, err) before writeError. Add an audit assertion to TestSweepReportFinishRefused. Show it fail without the call: remove the call, see the test fail, restore the call, and quote the failing line in DRIVER-NOTES.md. Do not edit anything under openspec/ except tick lines. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Keep the committed work (41c16b0f8 holds the last round). Keep internal/store/sqlite/wal_test.go as main has it: do not edit that file and do not remove an existing //nolint line. Two review findings are open. Fix these and change nothing else. 1. internal/store/sqlite/unmanaged_scans.go:533 and internal/store/postgres/unmanaged_scans.go:513: the call saveScan(ctx, q, scanWrite{..., s: s, reportKey: completionUpdate(&s, c)}) reads s and changes it through &s in one expression. Call reportKey := completionUpdate(&s, c) on its own line before the saveScan call, and pass reportKey in the literal. Do this in both adapters. 2. internal/api/runnerapi/session.go:965: the sweep finish refusal (finish of a sweep session, 400 invalid) writes no audit entry. In the sp.sweep branch of finish, call h.recordSweepRefusal(r, c, sp.pool.Namespace, err) before writeError. Add an audit assertion to TestSweepReportFinishRefused. Show it fail without the call: remove the call, see the test fail, restore the call, and quote the failing line in DRIVER-NOTES.md. Do not edit anything under openspec/ except tick lines. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree.
- Operator instruction 18 (before implement-step): Keep the committed work (a2ea0310d holds the last round). Two review findings are open. Fix these and change nothing else. 1. Audit of the refusals of the session check. In the shared session check of internal/api/runnerapi (internal/api/runnerapi/session.go), record one denial audit entry for each refusal: a proof of another key, a missing hash header, an unknown session and an expired session. This applies to the route PUT /runner/v1/session/sweep-report and to the job upload routes that use the same check. Write one test of the entry for each case and each route. Give a mutation proof: remove the audit call, see the tests fail, restore the call, and quote the failing line in DRIVER-NOTES.md. Remove the text "writes no audit entry" from docs/reference/runner-api.md:332 and say that these refusals write a denial entry. Change refuseReportOfLostClaim (internal/api/runnerapi/sweep_report_test.go:445) so that it asserts the entry. Do not add an exception to a catalog. 2. A request with no proof header answers 401 and the server reads no body (design.md, threat model row of the runner host to the server). Change the handler if needed, and change the test "no hash header" in internal/api/runnerapi/sweep_report_test.go:268 to expect 401. Add a test that shows that the server did not read the body (a body reader that fails the test when it is read). Do not edit anything under openspec/ except tick lines. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Keep two cases apart in the route tests, one row for each: no proof header answers 401 and reads no body; a header that carries an extra scope answers 400 (design.md lines 180 and 184). Keep the committed work (a2ea0310d holds the last round). Two review findings are open. Fix these and change nothing else. 1. Audit of the refusals of the session check. In the shared session check of internal/api/runnerapi (internal/api/runnerapi/session.go), record one denial audit entry for each refusal: a proof of another key, a missing hash header, an unknown session and an expired session. This applies to the route PUT /runner/v1/session/sweep-report and to the job upload routes that use the same check. Write one test of the entry for each case and each route. Give a mutation proof: remove the audit call, see the tests fail, restore the call, and quote the failing line in DRIVER-NOTES.md. Remove the text "writes no audit entry" from docs/reference/runner-api.md:332 and say that these refusals write a denial entry. Change refuseReportOfLostClaim (internal/api/runnerapi/sweep_report_test.go:445) so that it asserts the entry. Do not add an exception to a catalog. 2. A request with no proof header answers 401 and the server reads no body (design.md, threat model row of the runner host to the server). Change the handler if needed, and change the test "no hash header" in internal/api/runnerapi/sweep_report_test.go:268 to expect 401. Add a test that shows that the server did not read the body (a body reader that fails the test when it is read). Do not edit anything under openspec/ except tick lines. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Keep two cases apart in the route tests, one row for each: no proof header answers 401 and reads no body; a header that carries an extra scope answers 400 (design.md lines 180 and 184).
- Operator instruction 17 (before implement-step): Keep the committed work (a2ea0310d holds the last round). Two review findings are open. Fix these and change nothing else. 1. Audit of the refusals of the session check. In the shared session check of internal/api/runnerapi (internal/api/runnerapi/session.go), record one denial audit entry for each refusal: a proof of another key, a missing hash header, an unknown session and an expired session. This applies to the route PUT /runner/v1/session/sweep-report and to the job upload routes that use the same check. Write one test of the entry for each case and each route. Give a mutation proof: remove the audit call, see the tests fail, restore the call, and quote the failing line in DRIVER-NOTES.md. Remove the text "writes no audit entry" from docs/reference/runner-api.md:332 and say that these refusals write a denial entry. Change refuseReportOfLostClaim (internal/api/runnerapi/sweep_report_test.go:445) so that it asserts the entry. Do not add an exception to a catalog. 2. A request with no proof header answers 401 and the server reads no body (design.md, threat model row of the runner host to the server). Change the handler if needed, and change the test "no hash header" in internal/api/runnerapi/sweep_report_test.go:268 to expect 401. Add a test that shows that the server did not read the body (a body reader that fails the test when it is read). Do not edit anything under openspec/ except tick lines. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Keep two cases apart in the route tests, one row for each: no proof header answers 401 and reads no body; a header that carries an extra scope answers 400 (design.md lines 180 and 184). Keep the committed work (a2ea0310d holds the last round). Two review findings are open. Fix these and change nothing else. 1. Audit of the refusals of the session check. In the shared session check of internal/api/runnerapi (internal/api/runnerapi/session.go), record one denial audit entry for each refusal: a proof of another key, a missing hash header, an unknown session and an expired session. This applies to the route PUT /runner/v1/session/sweep-report and to the job upload routes that use the same check. Write one test of the entry for each case and each route. Give a mutation proof: remove the audit call, see the tests fail, restore the call, and quote the failing line in DRIVER-NOTES.md. Remove the text "writes no audit entry" from docs/reference/runner-api.md:332 and say that these refusals write a denial entry. Change refuseReportOfLostClaim (internal/api/runnerapi/sweep_report_test.go:445) so that it asserts the entry. Do not add an exception to a catalog. 2. A request with no proof header answers 401 and the server reads no body (design.md, threat model row of the runner host to the server). Change the handler if needed, and change the test "no hash header" in internal/api/runnerapi/sweep_report_test.go:268 to expect 401. Add a test that shows that the server did not read the body (a body reader that fails the test when it is read). Do not edit anything under openspec/ except tick lines. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Keep two cases apart in the route tests, one row for each: no proof header answers 401 and reads no body; a header that carries an extra scope answers 400 (design.md lines 180 and 184).
- Operator instruction 16 (before implement-step): Keep the committed work (a2ea0310d holds the last round). Two review findings are open. Fix these and change nothing else. 1. Audit of the refusals of the session check. In the shared session check of internal/api/runnerapi (internal/api/runnerapi/session.go), record one denial audit entry for each refusal: a proof of another key, a missing hash header, an unknown session and an expired session. This applies to the route PUT /runner/v1/session/sweep-report and to the job upload routes that use the same check. Write one test of the entry for each case and each route. Give a mutation proof: remove the audit call, see the tests fail, restore the call, and quote the failing line in DRIVER-NOTES.md. Remove the text "writes no audit entry" from docs/reference/runner-api.md:332 and say that these refusals write a denial entry. Change refuseReportOfLostClaim (internal/api/runnerapi/sweep_report_test.go:445) so that it asserts the entry. Do not add an exception to a catalog. 2. A request with no proof header answers 401 and the server reads no body (design.md, threat model row of the runner host to the server). Change the handler if needed, and change the test "no hash header" in internal/api/runnerapi/sweep_report_test.go:268 to expect 401. Add a test that shows that the server did not read the body (a body reader that fails the test when it is read). Do not edit anything under openspec/ except tick lines. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Keep two cases apart in the route tests, one row for each: no proof header answers 401 and reads no body; a header that carries an extra scope answers 400 (design.md lines 180 and 184). Keep the committed work (a2ea0310d holds the last round). Two review findings are open. Fix these and change nothing else. 1. Audit of the refusals of the session check. In the shared session check of internal/api/runnerapi (internal/api/runnerapi/session.go), record one denial audit entry for each refusal: a proof of another key, a missing hash header, an unknown session and an expired session. This applies to the route PUT /runner/v1/session/sweep-report and to the job upload routes that use the same check. Write one test of the entry for each case and each route. Give a mutation proof: remove the audit call, see the tests fail, restore the call, and quote the failing line in DRIVER-NOTES.md. Remove the text "writes no audit entry" from docs/reference/runner-api.md:332 and say that these refusals write a denial entry. Change refuseReportOfLostClaim (internal/api/runnerapi/sweep_report_test.go:445) so that it asserts the entry. Do not add an exception to a catalog. 2. A request with no proof header answers 401 and the server reads no body (design.md, threat model row of the runner host to the server). Change the handler if needed, and change the test "no hash header" in internal/api/runnerapi/sweep_report_test.go:268 to expect 401. Add a test that shows that the server did not read the body (a body reader that fails the test when it is read). Do not edit anything under openspec/ except tick lines. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Keep two cases apart in the route tests, one row for each: no proof header answers 401 and reads no body; a header that carries an extra scope answers 400 (design.md lines 180 and 184).
- Operator instruction 15 (before implement-step): Keep the committed work (a2ea0310d holds the last round). Two review findings are open. Fix these and change nothing else. 1. Audit of the refusals of the session check. In the shared session check of internal/api/runnerapi (internal/api/runnerapi/session.go), record one denial audit entry for each refusal: a proof of another key, a missing hash header, an unknown session and an expired session. This applies to the route PUT /runner/v1/session/sweep-report and to the job upload routes that use the same check. Write one test of the entry for each case and each route. Give a mutation proof: remove the audit call, see the tests fail, restore the call, and quote the failing line in DRIVER-NOTES.md. Remove the text "writes no audit entry" from docs/reference/runner-api.md:332 and say that these refusals write a denial entry. Change refuseReportOfLostClaim (internal/api/runnerapi/sweep_report_test.go:445) so that it asserts the entry. Do not add an exception to a catalog. 2. A request with no proof header answers 401 and the server reads no body (design.md, threat model row of the runner host to the server). Change the handler if needed, and change the test "no hash header" in internal/api/runnerapi/sweep_report_test.go:268 to expect 401. Add a test that shows that the server did not read the body (a body reader that fails the test when it is read). Do not edit anything under openspec/ except tick lines. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Keep two cases apart in the route tests, one row for each: no proof header answers 401 and reads no body; a header that carries an extra scope answers 400 (design.md lines 180 and 184). Keep the committed work (a2ea0310d holds the last round). Two review findings are open. Fix these and change nothing else. 1. Audit of the refusals of the session check. In the shared session check of internal/api/runnerapi (internal/api/runnerapi/session.go), record one denial audit entry for each refusal: a proof of another key, a missing hash header, an unknown session and an expired session. This applies to the route PUT /runner/v1/session/sweep-report and to the job upload routes that use the same check. Write one test of the entry for each case and each route. Give a mutation proof: remove the audit call, see the tests fail, restore the call, and quote the failing line in DRIVER-NOTES.md. Remove the text "writes no audit entry" from docs/reference/runner-api.md:332 and say that these refusals write a denial entry. Change refuseReportOfLostClaim (internal/api/runnerapi/sweep_report_test.go:445) so that it asserts the entry. Do not add an exception to a catalog. 2. A request with no proof header answers 401 and the server reads no body (design.md, threat model row of the runner host to the server). Change the handler if needed, and change the test "no hash header" in internal/api/runnerapi/sweep_report_test.go:268 to expect 401. Add a test that shows that the server did not read the body (a body reader that fails the test when it is read). Do not edit anything under openspec/ except tick lines. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Keep two cases apart in the route tests, one row for each: no proof header answers 401 and reads no body; a header that carries an extra scope answers 400 (design.md lines 180 and 184).
- Operator instruction 14 (before implement): Keep the committed work (a2ea0310d holds the last round). Two review findings are open. Fix these and change nothing else. 1. Audit of the refusals of the session check. In the shared session check of internal/api/runnerapi (internal/api/runnerapi/session.go), record one denial audit entry for each refusal: a proof of another key, a missing hash header, an unknown session and an expired session. This applies to the route PUT /runner/v1/session/sweep-report and to the job upload routes that use the same check. Write one test of the entry for each case and each route. Give a mutation proof: remove the audit call, see the tests fail, restore the call, and quote the failing line in DRIVER-NOTES.md. Remove the text "writes no audit entry" from docs/reference/runner-api.md:332 and say that these refusals write a denial entry. Change refuseReportOfLostClaim (internal/api/runnerapi/sweep_report_test.go:445) so that it asserts the entry. Do not add an exception to a catalog. 2. A request with no proof header answers 401 and the server reads no body (design.md, threat model row of the runner host to the server). Change the handler if needed, and change the test "no hash header" in internal/api/runnerapi/sweep_report_test.go:268 to expect 401. Add a test that shows that the server did not read the body (a body reader that fails the test when it is read). Do not edit anything under openspec/ except tick lines. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Keep two cases apart in the route tests, one row for each: no proof header answers 401 and reads no body; a header that carries an extra scope answers 400 (design.md lines 180 and 184). Keep the committed work (a2ea0310d holds the last round). Two review findings are open. Fix these and change nothing else. 1. Audit of the refusals of the session check. In the shared session check of internal/api/runnerapi (internal/api/runnerapi/session.go), record one denial audit entry for each refusal: a proof of another key, a missing hash header, an unknown session and an expired session. This applies to the route PUT /runner/v1/session/sweep-report and to the job upload routes that use the same check. Write one test of the entry for each case and each route. Give a mutation proof: remove the audit call, see the tests fail, restore the call, and quote the failing line in DRIVER-NOTES.md. Remove the text "writes no audit entry" from docs/reference/runner-api.md:332 and say that these refusals write a denial entry. Change refuseReportOfLostClaim (internal/api/runnerapi/sweep_report_test.go:445) so that it asserts the entry. Do not add an exception to a catalog. 2. A request with no proof header answers 401 and the server reads no body (design.md, threat model row of the runner host to the server). Change the handler if needed, and change the test "no hash header" in internal/api/runnerapi/sweep_report_test.go:268 to expect 401. Add a test that shows that the server did not read the body (a body reader that fails the test when it is read). Do not edit anything under openspec/ except tick lines. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Keep two cases apart in the route tests, one row for each: no proof header answers 401 and reads no body; a header that carries an extra scope answers 400 (design.md lines 180 and 184).
- Ladder round 4: step 4, implementer claude opus, reviewer claude haiku (review 2 asked for changes)
- Operator instruction 13 (before implement-step): Keep the committed work (WIP 926b9a4ba holds the last round). The change now names the files pkg/runner/runnertest/runnertest.go, sweep_claim.go and mem_test.go (the operation-store conformance suite and its Harness with the fields Sweeps and SweepStarter) and the conformance case SweepClaimPurposeOrFenceChanges: edit them. The last round did not compile because these files were out of scope: internal/store/sqlite/runner_test.go:210 and internal/store/postgres/runner_test.go:223 set Harness fields Sweeps and SweepStarter that do not exist yet. Add the fields and the case first, see the case fail, then finish item 2. The other five findings of the last review stay as listed below if not done in the code yet; check each in the code first. 1. internal/api/runnerapi/session.go:879: the finish refusal body must hold the message `a sweep has no finish` (spec scenario "No finish route"). Assert the message in TestSweepReportFinishRefused. Fix the comment at internal/api/runnerapi/sweep_report_test.go:537. 2. The purpose and the fence check must run inside the claim transaction, in the operation store, not before and after Claim in pkg/runner/sweep_claimer.go:130-156 (design.md decision 1 and the spec scenario "Purpose changes during a claim" say transaction). First add a port conformance test of this check to the operation store conformance suite, and see it fail. Then implement it in every adapter that runs the suite (the built-in memory store, SQLite, PostgreSQL). Keep the check in sweep_claimer.go as a defense-in-depth layer with a comment that names the other layer. Add one hostile test for each layer that fails when you remove that layer: the purpose changes between the read and the claim. 3. pkg/runner/sweep_claimer.go:269-274: releaseAfterStateFailure drops the release error. Log it with the operation and the runner, record the release as recordSweepRelease does for the mismatch case, and test both. 4. Delete the two files pkg/dustpan/sweep_report_test.go and pkg/dustpan/sweep_state_test.go (each holds only the package clause). Do not move tests into them. 5. internal/api/runnerpools/admin_test.go:408 TestSweepPurposeOnTeamPool: add a case for an unknown purpose (400, nothing stored) and a case for "No installation pool". 6. Add a test for the spec scenario "Valid report stored encrypted": read the stored blob and check that it holds no plain tag text. In pkg/runner/store.go:249 change the comment "The design of sweeps owns the adapter" to say the adapter is in pkg/dustpan. Do not edit anything under openspec/ except tick lines of tasks that have code and a passing run. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Run make test-changed with DUSTPAN_TEST_POSTGRES_URL (set) and quote the result in DRIVER-NOTES.md. Keep the committed work (WIP 926b9a4ba holds the last round). The change now names the files pkg/runner/runnertest/runnertest.go, sweep_claim.go and mem_test.go (the operation-store conformance suite and its Harness with the fields Sweeps and SweepStarter) and the conformance case SweepClaimPurposeOrFenceChanges: edit them. The last round did not compile because these files were out of scope: internal/store/sqlite/runner_test.go:210 and internal/store/postgres/runner_test.go:223 set Harness fields Sweeps and SweepStarter that do not exist yet. Add the fields and the case first, see the case fail, then finish item 2. The other five findings of the last review stay as listed below if not done in the code yet; check each in the code first. 1. internal/api/runnerapi/session.go:879: the finish refusal body must hold the message `a sweep has no finish` (spec scenario "No finish route"). Assert the message in TestSweepReportFinishRefused. Fix the comment at internal/api/runnerapi/sweep_report_test.go:537. 2. 
- Ladder round 2: step 2, implementer zai custom:glm-5.3-flash, reviewer claude haiku (turn implement failed: Internal error: 404 dots-studio/dots-3-note-preview:free is no longer available on OpenRouter: no provider serves this model anymore. See available models at https://openrouter.ai/models)
- Operator instruction 12 (before implement-step): Keep the committed work (WIP 926b9a4ba holds the last round). The change now names the files pkg/runner/runnertest/runnertest.go, sweep_claim.go and mem_test.go (the operation-store conformance suite and its Harness with the fields Sweeps and SweepStarter) and the conformance case SweepClaimPurposeOrFenceChanges: edit them. The last round did not compile because these files were out of scope: internal/store/sqlite/runner_test.go:210 and internal/store/postgres/runner_test.go:223 set Harness fields Sweeps and SweepStarter that do not exist yet. Add the fields and the case first, see the case fail, then finish item 2. The other five findings of the last review stay as listed below if not done in the code yet; check each in the code first. 1. internal/api/runnerapi/session.go:879: the finish refusal body must hold the message `a sweep has no finish` (spec scenario "No finish route"). Assert the message in TestSweepReportFinishRefused. Fix the comment at internal/api/runnerapi/sweep_report_test.go:537. 2. The purpose and the fence check must run inside the claim transaction, in the operation store, not before and after Claim in pkg/runner/sweep_claimer.go:130-156 (design.md decision 1 and the spec scenario "Purpose changes during a claim" say transaction). First add a port conformance test of this check to the operation store conformance suite, and see it fail. Then implement it in every adapter that runs the suite (the built-in memory store, SQLite, PostgreSQL). Keep the check in sweep_claimer.go as a defense-in-depth layer with a comment that names the other layer. Add one hostile test for each layer that fails when you remove that layer: the purpose changes between the read and the claim. 3. pkg/runner/sweep_claimer.go:269-274: releaseAfterStateFailure drops the release error. Log it with the operation and the runner, record the release as recordSweepRelease does for the mismatch case, and test both. 4. Delete the two files pkg/dustpan/sweep_report_test.go and pkg/dustpan/sweep_state_test.go (each holds only the package clause). Do not move tests into them. 5. internal/api/runnerpools/admin_test.go:408 TestSweepPurposeOnTeamPool: add a case for an unknown purpose (400, nothing stored) and a case for "No installation pool". 6. Add a test for the spec scenario "Valid report stored encrypted": read the stored blob and check that it holds no plain tag text. In pkg/runner/store.go:249 change the comment "The design of sweeps owns the adapter" to say the adapter is in pkg/dustpan. Do not edit anything under openspec/ except tick lines of tasks that have code and a passing run. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Run make test-changed with DUSTPAN_TEST_POSTGRES_URL (set) and quote the result in DRIVER-NOTES.md. Keep the committed work (WIP 926b9a4ba holds the last round). The change now names the files pkg/runner/runnertest/runnertest.go, sweep_claim.go and mem_test.go (the operation-store conformance suite and its Harness with the fields Sweeps and SweepStarter) and the conformance case SweepClaimPurposeOrFenceChanges: edit them. The last round did not compile because these files were out of scope: internal/store/sqlite/runner_test.go:210 and internal/store/postgres/runner_test.go:223 set Harness fields Sweeps and SweepStarter that do not exist yet. Add the fields and the case first, see the case fail, then finish item 2. The other five findings of the last review stay as listed below if not done in the code yet; check each in the code first. 1. internal/api/runnerapi/session.go:879: the finish refusal body must hold the message `a sweep has no finish` (spec scenario "No finish route"). Assert the message in TestSweepReportFinishRefused. Fix the comment at internal/api/runnerapi/sweep_report_test.go:537. 2. 
- Operator instruction 11 (before implement-step): Keep the committed work (WIP 926b9a4ba holds the last round). The change now names the files pkg/runner/runnertest/runnertest.go, sweep_claim.go and mem_test.go (the operation-store conformance suite and its Harness with the fields Sweeps and SweepStarter) and the conformance case SweepClaimPurposeOrFenceChanges: edit them. The last round did not compile because these files were out of scope: internal/store/sqlite/runner_test.go:210 and internal/store/postgres/runner_test.go:223 set Harness fields Sweeps and SweepStarter that do not exist yet. Add the fields and the case first, see the case fail, then finish item 2. The other five findings of the last review stay as listed below if not done in the code yet; check each in the code first. 1. internal/api/runnerapi/session.go:879: the finish refusal body must hold the message `a sweep has no finish` (spec scenario "No finish route"). Assert the message in TestSweepReportFinishRefused. Fix the comment at internal/api/runnerapi/sweep_report_test.go:537. 2. The purpose and the fence check must run inside the claim transaction, in the operation store, not before and after Claim in pkg/runner/sweep_claimer.go:130-156 (design.md decision 1 and the spec scenario "Purpose changes during a claim" say transaction). First add a port conformance test of this check to the operation store conformance suite, and see it fail. Then implement it in every adapter that runs the suite (the built-in memory store, SQLite, PostgreSQL). Keep the check in sweep_claimer.go as a defense-in-depth layer with a comment that names the other layer. Add one hostile test for each layer that fails when you remove that layer: the purpose changes between the read and the claim. 3. pkg/runner/sweep_claimer.go:269-274: releaseAfterStateFailure drops the release error. Log it with the operation and the runner, record the release as recordSweepRelease does for the mismatch case, and test both. 4. Delete the two files pkg/dustpan/sweep_report_test.go and pkg/dustpan/sweep_state_test.go (each holds only the package clause). Do not move tests into them. 5. internal/api/runnerpools/admin_test.go:408 TestSweepPurposeOnTeamPool: add a case for an unknown purpose (400, nothing stored) and a case for "No installation pool". 6. Add a test for the spec scenario "Valid report stored encrypted": read the stored blob and check that it holds no plain tag text. In pkg/runner/store.go:249 change the comment "The design of sweeps owns the adapter" to say the adapter is in pkg/dustpan. Do not edit anything under openspec/ except tick lines of tasks that have code and a passing run. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Run make test-changed with DUSTPAN_TEST_POSTGRES_URL (set) and quote the result in DRIVER-NOTES.md. Keep the committed work (WIP 926b9a4ba holds the last round). The change now names the files pkg/runner/runnertest/runnertest.go, sweep_claim.go and mem_test.go (the operation-store conformance suite and its Harness with the fields Sweeps and SweepStarter) and the conformance case SweepClaimPurposeOrFenceChanges: edit them. The last round did not compile because these files were out of scope: internal/store/sqlite/runner_test.go:210 and internal/store/postgres/runner_test.go:223 set Harness fields Sweeps and SweepStarter that do not exist yet. Add the fields and the case first, see the case fail, then finish item 2. The other five findings of the last review stay as listed below if not done in the code yet; check each in the code first. 1. internal/api/runnerapi/session.go:879: the finish refusal body must hold the message `a sweep has no finish` (spec scenario "No finish route"). Assert the message in TestSweepReportFinishRefused. Fix the comment at internal/api/runnerapi/sweep_report_test.go:537. 2. 
- Operator instruction 10 (before implement): Keep the committed work (WIP 926b9a4ba holds the last round). The change now names the files pkg/runner/runnertest/runnertest.go, sweep_claim.go and mem_test.go (the operation-store conformance suite and its Harness with the fields Sweeps and SweepStarter) and the conformance case SweepClaimPurposeOrFenceChanges: edit them. The last round did not compile because these files were out of scope: internal/store/sqlite/runner_test.go:210 and internal/store/postgres/runner_test.go:223 set Harness fields Sweeps and SweepStarter that do not exist yet. Add the fields and the case first, see the case fail, then finish item 2. The other five findings of the last review stay as listed below if not done in the code yet; check each in the code first. 1. internal/api/runnerapi/session.go:879: the finish refusal body must hold the message `a sweep has no finish` (spec scenario "No finish route"). Assert the message in TestSweepReportFinishRefused. Fix the comment at internal/api/runnerapi/sweep_report_test.go:537. 2. The purpose and the fence check must run inside the claim transaction, in the operation store, not before and after Claim in pkg/runner/sweep_claimer.go:130-156 (design.md decision 1 and the spec scenario "Purpose changes during a claim" say transaction). First add a port conformance test of this check to the operation store conformance suite, and see it fail. Then implement it in every adapter that runs the suite (the built-in memory store, SQLite, PostgreSQL). Keep the check in sweep_claimer.go as a defense-in-depth layer with a comment that names the other layer. Add one hostile test for each layer that fails when you remove that layer: the purpose changes between the read and the claim. 3. pkg/runner/sweep_claimer.go:269-274: releaseAfterStateFailure drops the release error. Log it with the operation and the runner, record the release as recordSweepRelease does for the mismatch case, and test both. 4. Delete the two files pkg/dustpan/sweep_report_test.go and pkg/dustpan/sweep_state_test.go (each holds only the package clause). Do not move tests into them. 5. internal/api/runnerpools/admin_test.go:408 TestSweepPurposeOnTeamPool: add a case for an unknown purpose (400, nothing stored) and a case for "No installation pool". 6. Add a test for the spec scenario "Valid report stored encrypted": read the stored blob and check that it holds no plain tag text. In pkg/runner/store.go:249 change the comment "The design of sweeps owns the adapter" to say the adapter is in pkg/dustpan. Do not edit anything under openspec/ except tick lines of tasks that have code and a passing run. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Run make test-changed with DUSTPAN_TEST_POSTGRES_URL (set) and quote the result in DRIVER-NOTES.md. Keep the committed work (WIP 926b9a4ba holds the last round). The change now names the files pkg/runner/runnertest/runnertest.go, sweep_claim.go and mem_test.go (the operation-store conformance suite and its Harness with the fields Sweeps and SweepStarter) and the conformance case SweepClaimPurposeOrFenceChanges: edit them. The last round did not compile because these files were out of scope: internal/store/sqlite/runner_test.go:210 and internal/store/postgres/runner_test.go:223 set Harness fields Sweeps and SweepStarter that do not exist yet. Add the fields and the case first, see the case fail, then finish item 2. The other five findings of the last review stay as listed below if not done in the code yet; check each in the code first. 1. internal/api/runnerapi/session.go:879: the finish refusal body must hold the message `a sweep has no finish` (spec scenario "No finish route"). Assert the message in TestSweepReportFinishRefused. Fix the comment at internal/api/runnerapi/sweep_report_test.go:537. 2. 
- Ladder round 1: step 1, implementer free custom:openrouter/nvidia/nemotron-3.5-super-vl:free, reviewer claude haiku (start)
- Ladder round 4: step 4, implementer claude opus, reviewer claude haiku (review 1 asked for changes)
- Operator instruction 9 (before implement-step): Keep the committed work and the files in the working tree. Six review findings are open. Fix these and change nothing else. 1. internal/api/runnerapi/session.go:879: the finish refusal body must hold the message `a sweep has no finish` (spec scenario "No finish route"). Assert the message in TestSweepReportFinishRefused. Fix the comment at internal/api/runnerapi/sweep_report_test.go:537. 2. The purpose and the fence check must run inside the claim transaction, in the operation store, not before and after Claim in pkg/runner/sweep_claimer.go:130-156 (design.md decision 1 and the spec scenario "Purpose changes during a claim" say transaction). First add a port conformance test of this check to the operation store conformance suite, and see it fail. Then implement it in every adapter that runs the suite (the built-in memory store, SQLite, PostgreSQL). Keep the check in sweep_claimer.go as a defense-in-depth layer with a comment that names the other layer. Add one hostile test for each layer that fails when you remove that layer: the purpose changes between the read and the claim. 3. pkg/runner/sweep_claimer.go:269-274: releaseAfterStateFailure drops the release error. Log it with the operation and the runner, record the release as recordSweepRelease does for the mismatch case, and test both. 4. Delete the two files pkg/dustpan/sweep_report_test.go and pkg/dustpan/sweep_state_test.go (each holds only the package clause). Do not move tests into them. 5. internal/api/runnerpools/admin_test.go:408 TestSweepPurposeOnTeamPool: add a case for an unknown purpose (400, nothing stored) and a case for "No installation pool". 6. Add a test for the spec scenario "Valid report stored encrypted": read the stored blob and check that it holds no plain tag text. In pkg/runner/store.go:249 change the comment "The design of sweeps owns the adapter" to say the adapter is in pkg/dustpan. Do not edit anything under openspec/ except tick lines of tasks that have code and a passing run. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Run make test-changed with DUSTPAN_TEST_POSTGRES_URL (set) and quote the result in DRIVER-NOTES.md. Keep the committed work and the files in the working tree. Six review findings are open. Fix these and change nothing else. 1. internal/api/runnerapi/session.go:879: the finish refusal body must hold the message `a sweep has no finish` (spec scenario "No finish route"). Assert the message in TestSweepReportFinishRefused. Fix the comment at internal/api/runnerapi/sweep_report_test.go:537. 2. The purpose and the fence check must run inside the claim transaction, in the operation store, not before and after Claim in pkg/runner/sweep_claimer.go:130-156 (design.md decision 1 and the spec scenario "Purpose changes during a claim" say transaction). First add a port conformance test of this check to the operation store conformance suite, and see it fail. Then implement it in every adapter that runs the suite (the built-in memory store, SQLite, PostgreSQL). Keep the check in sweep_claimer.go as a defense-in-depth layer with a comment that names the other layer. Add one hostile test for each layer that fails when you remove that layer: the purpose changes between the read and the claim. 3. pkg/runner/sweep_claimer.go:269-274: releaseAfterStateFailure drops the release error. Log it with the operation and the runner, record the release as recordSweepRelease does for the mismatch case, and test both. 4. Delete the two files pkg/dustpan/sweep_report_test.go and pkg/dustpan/sweep_state_test.go (each holds only the package clause). Do not move tests into them. 5. internal/api/runnerpools/admin_test.go:408 TestSweepPurposeOnTeamPool: add a case for an unknown purpose (400, nothing stored) and a case for "No installation pool". 6
- Ladder round 2: step 2, implementer opencode opencode-go/muse-spark-1.3-contributor, reviewer claude haiku (turn implement failed: Internal error: 404 dots-studio/dots-3-note-preview:free is no longer available on OpenRouter: no provider serves this model anymore. See available models at https://openrouter.ai/models)
- Operator instruction 8 (before implement-step): Keep the committed work and the files in the working tree. Six review findings are open. Fix these and change nothing else. 1. internal/api/runnerapi/session.go:879: the finish refusal body must hold the message `a sweep has no finish` (spec scenario "No finish route"). Assert the message in TestSweepReportFinishRefused. Fix the comment at internal/api/runnerapi/sweep_report_test.go:537. 2. The purpose and the fence check must run inside the claim transaction, in the operation store, not before and after Claim in pkg/runner/sweep_claimer.go:130-156 (design.md decision 1 and the spec scenario "Purpose changes during a claim" say transaction). First add a port conformance test of this check to the operation store conformance suite, and see it fail. Then implement it in every adapter that runs the suite (the built-in memory store, SQLite, PostgreSQL). Keep the check in sweep_claimer.go as a defense-in-depth layer with a comment that names the other layer. Add one hostile test for each layer that fails when you remove that layer: the purpose changes between the read and the claim. 3. pkg/runner/sweep_claimer.go:269-274: releaseAfterStateFailure drops the release error. Log it with the operation and the runner, record the release as recordSweepRelease does for the mismatch case, and test both. 4. Delete the two files pkg/dustpan/sweep_report_test.go and pkg/dustpan/sweep_state_test.go (each holds only the package clause). Do not move tests into them. 5. internal/api/runnerpools/admin_test.go:408 TestSweepPurposeOnTeamPool: add a case for an unknown purpose (400, nothing stored) and a case for "No installation pool". 6. Add a test for the spec scenario "Valid report stored encrypted": read the stored blob and check that it holds no plain tag text. In pkg/runner/store.go:249 change the comment "The design of sweeps owns the adapter" to say the adapter is in pkg/dustpan. Do not edit anything under openspec/ except tick lines of tasks that have code and a passing run. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Run make test-changed with DUSTPAN_TEST_POSTGRES_URL (set) and quote the result in DRIVER-NOTES.md. Keep the committed work and the files in the working tree. Six review findings are open. Fix these and change nothing else. 1. internal/api/runnerapi/session.go:879: the finish refusal body must hold the message `a sweep has no finish` (spec scenario "No finish route"). Assert the message in TestSweepReportFinishRefused. Fix the comment at internal/api/runnerapi/sweep_report_test.go:537. 2. The purpose and the fence check must run inside the claim transaction, in the operation store, not before and after Claim in pkg/runner/sweep_claimer.go:130-156 (design.md decision 1 and the spec scenario "Purpose changes during a claim" say transaction). First add a port conformance test of this check to the operation store conformance suite, and see it fail. Then implement it in every adapter that runs the suite (the built-in memory store, SQLite, PostgreSQL). Keep the check in sweep_claimer.go as a defense-in-depth layer with a comment that names the other layer. Add one hostile test for each layer that fails when you remove that layer: the purpose changes between the read and the claim. 3. pkg/runner/sweep_claimer.go:269-274: releaseAfterStateFailure drops the release error. Log it with the operation and the runner, record the release as recordSweepRelease does for the mismatch case, and test both. 4. Delete the two files pkg/dustpan/sweep_report_test.go and pkg/dustpan/sweep_state_test.go (each holds only the package clause). Do not move tests into them. 5. internal/api/runnerpools/admin_test.go:408 TestSweepPurposeOnTeamPool: add a case for an unknown purpose (400, nothing stored) and a case for "No installation pool". 6
- Operator instruction 7 (before implement): Keep the committed work and the files in the working tree. Six review findings are open. Fix these and change nothing else. 1. internal/api/runnerapi/session.go:879: the finish refusal body must hold the message `a sweep has no finish` (spec scenario "No finish route"). Assert the message in TestSweepReportFinishRefused. Fix the comment at internal/api/runnerapi/sweep_report_test.go:537. 2. The purpose and the fence check must run inside the claim transaction, in the operation store, not before and after Claim in pkg/runner/sweep_claimer.go:130-156 (design.md decision 1 and the spec scenario "Purpose changes during a claim" say transaction). First add a port conformance test of this check to the operation store conformance suite, and see it fail. Then implement it in every adapter that runs the suite (the built-in memory store, SQLite, PostgreSQL). Keep the check in sweep_claimer.go as a defense-in-depth layer with a comment that names the other layer. Add one hostile test for each layer that fails when you remove that layer: the purpose changes between the read and the claim. 3. pkg/runner/sweep_claimer.go:269-274: releaseAfterStateFailure drops the release error. Log it with the operation and the runner, record the release as recordSweepRelease does for the mismatch case, and test both. 4. Delete the two files pkg/dustpan/sweep_report_test.go and pkg/dustpan/sweep_state_test.go (each holds only the package clause). Do not move tests into them. 5. internal/api/runnerpools/admin_test.go:408 TestSweepPurposeOnTeamPool: add a case for an unknown purpose (400, nothing stored) and a case for "No installation pool". 6. Add a test for the spec scenario "Valid report stored encrypted": read the stored blob and check that it holds no plain tag text. In pkg/runner/store.go:249 change the comment "The design of sweeps owns the adapter" to say the adapter is in pkg/dustpan. Do not edit anything under openspec/ except tick lines of tasks that have code and a passing run. Do not remove an existing //nolint line. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Shell: no $VAR or command substitution, no awk, use sed -n and the edit tool. Do not run git commands that change the working tree. Run make test-changed with DUSTPAN_TEST_POSTGRES_URL (set) and quote the result in DRIVER-NOTES.md. Keep the committed work and the files in the working tree. Six review findings are open. Fix these and change nothing else. 1. internal/api/runnerapi/session.go:879: the finish refusal body must hold the message `a sweep has no finish` (spec scenario "No finish route"). Assert the message in TestSweepReportFinishRefused. Fix the comment at internal/api/runnerapi/sweep_report_test.go:537. 2. The purpose and the fence check must run inside the claim transaction, in the operation store, not before and after Claim in pkg/runner/sweep_claimer.go:130-156 (design.md decision 1 and the spec scenario "Purpose changes during a claim" say transaction). First add a port conformance test of this check to the operation store conformance suite, and see it fail. Then implement it in every adapter that runs the suite (the built-in memory store, SQLite, PostgreSQL). Keep the check in sweep_claimer.go as a defense-in-depth layer with a comment that names the other layer. Add one hostile test for each layer that fails when you remove that layer: the purpose changes between the read and the claim. 3. pkg/runner/sweep_claimer.go:269-274: releaseAfterStateFailure drops the release error. Log it with the operation and the runner, record the release as recordSweepRelease does for the mismatch case, and test both. 4. Delete the two files pkg/dustpan/sweep_report_test.go and pkg/dustpan/sweep_state_test.go (each holds only the package clause). Do not move tests into them. 5. internal/api/runnerpools/admin_test.go:408 TestSweepPurposeOnTeamPool: add a case for an unknown purpose (400, nothing stored) and a case for "No installation pool". 6
- Ladder round 1: step 1, implementer free custom:openrouter/nvidia/nemotron-3-ultra-550b-a55b:free, reviewer claude haiku (start)
- 4.1: confirmed by the driver: go test ./pkg/dustpan/ -run TestSweepClaimFlow -count=1
- Operator instruction 6 (before implement): Keep the committed work (WIP 245d0dbc5 and my two untick commits) and the files that the last run left in the working tree. The spec is decided (OD 4308): task 4.1 is the flow test TestSweepClaimFlow in the NEW file pkg/dustpan/sweep_claim_flow_test.go over the built-in server handlers, with the sweep seeded through unmanaged.ScanStore; no e2e file. Build the open tasks: 1.4 conformance cases of CompleteScan and ScanReportKey in the unmanaged conformance suite (names TestMem/CompleteScan and TestUnmanagedScanStoreConformance/CompleteScan, and TestUnmanagedCompleteScanEndsTheClaim); 1.5 TestSweepClaimEvents in pkg/runner/sweep_claimer_test.go and TestSweepState in pkg/dustpan/sweep_state_test.go; 2.5 the report store and scope reader in the NEW file pkg/dustpan/sweep_report.go; 2.6 CompleteScan checks; 2.7; 2.8 SweepStateStore with MarkClaimed and MarkReleased; Sweeps wired in pkg/dustpan/runners.go; 3.1; 4.1; 4.2. Write each test first. Tick a task only when its code exists and its check run passes; quote each run in DRIVER-NOTES.md. A review finding that is outside this scope may be closed with the answer DEFERRED n: why. Security code: one hostile-case table for each layer and a test that fails when each guard is removed. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Do not run git commands that change the working tree. Keep the committed work (WIP 245d0dbc5 and my two untick commits) and the files that the last run left in the working tree. The spec is decided (OD 4308): task 4.1 is the flow test TestSweepClaimFlow in the NEW file pkg/dustpan/sweep_claim_flow_test.go over the built-in server handlers, with the sweep seeded through unmanaged.ScanStore; no e2e file. Build the open tasks: 1.4 conformance cases of CompleteScan and ScanReportKey in the unmanaged conformance suite (names TestMem/CompleteScan and TestUnmanagedScanStoreConformance/CompleteScan, and TestUnmanagedCompleteScanEndsTheClaim); 1.5 TestSweepClaimEvents in pkg/runner/sweep_claimer_test.go and TestSweepState in pkg/dustpan/sweep_state_test.go; 2.5 the report store and scope reader in the NEW file pkg/dustpan/sweep_report.go; 2.6 CompleteScan checks; 2.7; 2.8 SweepStateStore with MarkClaimed and MarkReleased; Sweeps wired in pkg/dustpan/runners.go; 3.1; 4.1; 4.2. Write each test first. Tick a task only when its code exists and its check run passes; quote each run in DRIVER-NOTES.md. A review finding that is outside this scope may be closed with the answer DEFERRED n: why. Security code: one hostile-case table for each layer and a test that fails when each guard is removed. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Do not run git commands that change the working tree. Keep the committed work (WIP 245d0dbc5 and my two untick commits) and the files that the last run left in the working tree. The spec is decided (OD 4308): task 4.1 is the flow test TestSweepClaimFlow in the NEW file pkg/dustpan/sweep_claim_flow_test.go over the built-in server handlers, with the sweep seeded through unmanaged.ScanStore; no e2e file. Build the open tasks: 1.4 conformance cases of CompleteScan and ScanReportKey in the unmanaged conformance suite (names TestMem/CompleteScan and TestUnmanagedScanStoreConformance/CompleteScan, and TestUnmanagedCompleteScanEndsTheClaim); 1.5 TestSweepClaimEvents in pkg/runner/sweep_claimer_test.go and TestSweepState in pkg/dustpan/sweep_state_test.go; 2.5 the report store and scope reader in the NEW file pkg/dustpan/sweep_report.go; 2.6 CompleteScan checks; 2.7; 2.8 SweepStateStore with MarkClaimed and MarkReleased; Sweeps wired in pkg/dustpan/runners.go; 3.1; 4.1; 4.2. Write each test first. Tick a task only when its code exists and its check run passes; quote each run in DRIVER-NOTES.md. A review finding that is outside this scope may be closed with the answer DEFERRED n: why. Security code: one hostile-case table for each layer and a test that fails wh
- Ladder round 4: step 4, implementer claude opus, reviewer claude haiku (gates: gates failed (golangci-lint (touched packages and their importers), unit tests (short, no database)))
- Ladder round 3: step 3, implementer claude sonnet, reviewer claude haiku (gates: gates failed (go build, go vet (touched packages and their importers), golangci-lint (touched packages and their importers), semgrep, unit tests (short, no database))
- Ladder round 2: step 2, implementer opencode opencode-go/muse-spark-1.3-contributor, reviewer claude haiku (gates: gates failed (golangci-lint (touched packages and their importers), semgrep, unit tests (short, no database)))
- Operator instruction 5 (before implement): Keep the committed work (WIP 245d0dbc5 and my two untick commits). The spec is decided (OD 4308): task 4.1 is the flow test TestSweepClaimFlow in the NEW file pkg/dustpan/sweep_claim_flow_test.go over the built-in server handlers, with the sweep seeded through unmanaged.ScanStore; no e2e file. Build the open tasks: 1.4 conformance cases of CompleteScan and ScanReportKey in the unmanaged conformance suite (names TestMem/CompleteScan and TestUnmanagedScanStoreConformance/CompleteScan, and TestUnmanagedCompleteScanEndsTheClaim); 1.5 TestSweepClaimEvents in pkg/runner/sweep_claimer_test.go and TestSweepState in pkg/dustpan/sweep_state_test.go; 2.5 the report store and scope reader in the NEW file pkg/dustpan/sweep_report.go; 2.6 CompleteScan checks; 2.7; 2.8 SweepStateStore with MarkClaimed and MarkReleased; Sweeps wired in pkg/dustpan/runners.go; 3.1; 4.1; 4.2. Write each test first. Tick a task only when its code exists and its check run passes; quote each run in DRIVER-NOTES.md. A review finding that is outside this scope may be closed with the answer DEFERRED n: why. Security code: one hostile-case table for each layer and a test that fails when each guard is removed. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Do not run git commands that change the working tree. Keep the committed work (WIP 245d0dbc5 and my two untick commits). The spec is decided (OD 4308): task 4.1 is the flow test TestSweepClaimFlow in the NEW file pkg/dustpan/sweep_claim_flow_test.go over the built-in server handlers, with the sweep seeded through unmanaged.ScanStore; no e2e file. Build the open tasks: 1.4 conformance cases of CompleteScan and ScanReportKey in the unmanaged conformance suite (names TestMem/CompleteScan and TestUnmanagedScanStoreConformance/CompleteScan, and TestUnmanagedCompleteScanEndsTheClaim); 1.5 TestSweepClaimEvents in pkg/runner/sweep_claimer_test.go and TestSweepState in pkg/dustpan/sweep_state_test.go; 2.5 the report store and scope reader in the NEW file pkg/dustpan/sweep_report.go; 2.6 CompleteScan checks; 2.7; 2.8 SweepStateStore with MarkClaimed and MarkReleased; Sweeps wired in pkg/dustpan/runners.go; 3.1; 4.1; 4.2. Write each test first. Tick a task only when its code exists and its check run passes; quote each run in DRIVER-NOTES.md. A review finding that is outside this scope may be closed with the answer DEFERRED n: why. Security code: one hostile-case table for each layer and a test that fails when each guard is removed. Lint: internal/fakecred, static sentinel errors, helper functions for complexity, no nolint. Do not run git commands that change the working tree.
- Ladder round 1: step 1, implementer free custom:openrouter/baidu/ernie-5.5-flash-preview:free, reviewer claude haiku (start)
- Operator instruction 4 (before implement): Keep the committed work (WIP 245d0dbc5). Task 2.7 now says to leave pkg/backup/devstrip_coverage_test.go as it is: do not add report_key to the coverage table; the rest of 2.7 is done. Finish the open tasks (2.7 check, 3.1, 4.1, 4.2) to the merged spec. Security code: one table of hostile cases for each layer (port adapter, service, handler), and for each guard a test that fails when the guard is removed. Lint: internal/fakecred for fake credentials, static sentinel errors, helper functions for complexity, no nolint. Run the gates early. Do not run git commands that change the working tree. Ch
- Ladder round 1: step 2, implementer opencode opencode-go/muse-spark-1.3-contributor, reviewer claude haiku (infrastructure failure (start-failed))
- 1.4: confirmed by the driver: go test ./internal/unmanaged/unmanagedtest/ -run 'TestMem/(CompleteScan|ScanReportKey)' -count=1
- 1.5: confirmed by the driver: go test ./pkg/runner/ ./pkg/dustpan/ -run 'TestSweepClaimEvents|TestSweepState' -count=1
- 2.6: confirmed by the driver: go test ./internal/unmanaged/unmanagedtest/ ./internal/store/sqlite/ -run 'TestMem/(CompleteScan|ScanReportKey)|TestUnmanagedScanStoreConformance/(CompleteScan|ScanReportKey)|TestUnmanagedCompleteScanEndsTheClaim' -count=1
- 2.8: confirmed by the driver: go test ./pkg/runner/ ./pkg/dustpan/ -run 'TestSweepClaimEvents|TestSweepState|TestSweep' -count=1
- Ladder round 4: step 4, implementer claude opus, reviewer claude haiku (gates: gates failed (scope: the change edits only files that its tasks or design name, go vet (touched packages and their importers), golangci-lint (touched packages and t))
- Ladder round 3: step 3, implementer claude sonnet, reviewer claude haiku (gates: gates failed (golangci-lint (touched packages and their importers)))
- Ladder round 2: step 2, implementer commandcode custom:deepseek/deepseek-v4.1-flash, reviewer claude haiku (gates: gates failed (go build, go vet (touched packages and their importers), golangci-lint (touched packages and their importers), unit tests (short, no database)))
- Operator instruction 3 (before implement): Keep the committed work (WIP 76094a15f, handler, claimer and tests with a fake report store). Build to the merged spec: task 2.5 (SweepReportStore, SweepScopeReader, ErrReportTooLarge), the new port method ScanStore.CompleteScan and the read ScanReportKey (task 2.6), the report_key column in the one schema file per dialect (task 2.7, no migration), the claim state moves (SweepStateStore, tasks 1.5 and 2.8: dispatch only if queued, then claim through ScanStore.AdvanceScan right after the durable claim, and release after the durable release), the storetest conformance cases (task 1.4) on SQLite 
- Ladder round 1: step 1, implementer opencode opencode/big-pickle, reviewer claude haiku (start)
- Ladder round 3: step 3, implementer claude sonnet, reviewer claude haiku (review 2 asked for changes)
- Ladder round 2: step 2, implementer opencode opencode-go/muse-spark-1.3-contributor, reviewer claude haiku (review 1 asked for changes)
- 2.5: confirmed by the driver: go test ./pkg/runner/ ./pkg/dustpan/ -run TestSweep -count=1
- Operator instruction 2 (before implement): Keep the committed work (WIP 72f54fa03). The spec is decided: the report route is PUT /session/sweep-report only; it ends the sweep; there is no finish route. New task 2.5: the ports SweepReportStore and SweepScopeReader and the sentinel runner.ErrReportTooLarge (wraps ErrInvalid, mapped to 413) in pkg/runner/sweep_claimer.go, implemented in the NEW file pkg/dustpan/sweep_report.go; set Sweeps in pkg/dustpan/runners.go (task 2.1). Security code: one table of hostile cases for each layer (port adapter, service, handler), and for each guard a test that fails when the guard is removed. Lint: inte
- Ladder round 3: step 3, implementer claude sonnet, reviewer claude haiku (review 1 asked for changes)
- Ladder round 2: step 2, implementer commandcode custom:deepseek/deepseek-v4.1-flash, reviewer claude haiku (gates-continue-1: gates failed (go vet (touched packages and their importers), golangci-lint (touched packages and their importers), unit tests (short, no database)))
- 1.1: confirmed by the driver: go test ./pkg/runner/ -run TestSweepClaimer -count=1
- 1.2: confirmed by the driver: go test ./internal/api/runnerapi/ -run TestSweepReport -count=1
- 1.3: confirmed by the driver: go test ./internal/api/runnerpools/ -run TestSweepPurposeOnTeamPool -count=1 -v
- 2.1: confirmed by the driver: go test ./pkg/runner/ ./internal/api/runnerapi/ -count=1
- 2.2: confirmed by the driver: go test ./internal/api/runnerapi/ -run TestSweepReport -count=1
- 2.4: confirmed by the driver: make docs-lint
- 0.1: confirmed by the driver: the notes hold the section for the pull request body
- Operator instruction 1 (before implement): Security code: write one table of hostile cases for each layer (port adapter, service, handler), and for each guard a test that fails when the guard is removed. Lint: use internal/fakecred for fake credentials (gosec G101); use static sentinel errors (err113); use helper functions for the complexity findings (gocognit, cyclop); follow gofmt, gci and golines; add no nolint. Run the gates early. Do not run git commands that change the working tree. Security code: write one table of hostile cases for each layer (port adapter, service, handler), and for each guard a test that fails when the guard 

- Ladder round 1: step 1, implementer opencode opencode/flint-40b-free, reviewer claude haiku (start)

## Confirmed against the code

- runner.SweepKind(pool) at pkg/runner/runner.go:152 (func SweepKind) returns the durable kind unmanaged.sweep.<pool ID>.
- internal/api/runnerapi/protocol_review_test.go:22 (func TestReleaseGoesThroughTheClaimer) proves that a release of a claim with no job session runs the release rules of the claimer.
- internal/errcode/catalog_runner.go:10 (RunnerInvalid) names a runner request that has an empty or bad field.
- internal/api/runnerapi/protocol.go:536 (func claimSweep) calls the sweep claimer of the pool with the sweep purpose, and pkg/dustpan/runners.go:205 sets Sweeps: nil in the server wiring.

## Differences from main

- The proposal says that the launcher opens its session on the existing session route with the handoff of the sweep claim (`openspec/changes/add-job-session-paths-runner-sweep-claimer-wiring/proposal.md:34`). Main refuses that exchange: `sessionResponse` answers 400 `invalid` for a sweep claim (`internal/api/runnerapi/session.go:343`), and `TestSweepExchangeIsRefused` (`internal/api/runnerapi/session_guard_test.go:366`) pins the refusal. No task changes it, so this change keeps it. `TestSweepClaimFlow` opens the session with the handoff token through the runner store (`pkg/dustpan/sweep_claim_flow_test.go:226`), as `launchSweep` in `session_guard_test.go:386` does. Until a change serves a sweep session, a real launcher cannot upload a report.
- Task 2.5 says that the scope reader uses `unmanaged.ScanStore.Scan` and `Targets`. The scope reader of the sweeps (`pkg/dustpan/sweep_report.go:485`, `sweepScopeReader`) reads the pool store and the namespace service, because its port `runner.SweepScopeReader` reads the purpose of the pool and the fences. The target read lives in `targetOf` of the report store (`pkg/dustpan/sweep_report.go:387`), which uses `unmanaged.ScanStore.Targets`. The two reads together cover what the task names; the split follows the two ports of task 2.5.

## For the pull request description

- The claimer is new: the port runner.SweepClaimer exists on main and no adapter implements it.
- `unmanaged.ScanStore` embeds the new `ScanTargetStore` (its four target methods, moved with no change). Task 2.6 adds `CompleteScan` and `ScanReportKey` as direct methods of `ScanStore`. Without the embed, `ScanStore` has ten entries, and the `interfacebloat` limit in `.golangci.yml` is 8.
- The report route is new: `PUT /runner/v1/session/sweep-report`, as ADR 131 decision 3 gives it. The route is an upload under the session key, and it checks the signed hash of the body.
- The change adds no sweep finish route: the report upload ends the claim and the sweep (`runner.SweepClaimer.Report`, `unmanaged.ScanStore.CompleteScan`).
- The server wires the claimer: `pkg/dustpan/runners.go` sets `Sweeps` when the sweep store (`WithScanStore`, set by each built-in store), the blob store, the durable store and the secret key store are set.
- The report store (`pkg/dustpan/sweep_report.go`) checks the report while the blob store reads it, so the server holds at most one line (64 KiB) of a report in memory. It refuses a report with no header or a blank first line (`unmanaged.ErrInvalidReport`, wrapped in `runner.ErrInvalid` so that the protocol answers 400). It reads a line with a bounded buffer, so a line with no newline stops at 64 KiB. It deletes the staged blob when the write fails, when a check fails, when the blob store stops before the end of the sealed stream, and when `CompleteScan` fails.
- Usability gap: the session route refuses the exchange of a sweep claim (see "Differences from main"), so a real launcher cannot upload a report yet. `docs/reference/runner-api.md` says so.
- The claim reads the pool purpose and checks the fence in the claim transaction (design decision 1). The NEW port `runner.SweepClaimStore.ClaimSweep` (in `pkg/runner/store.go`) reads the pool, checks it with the NEW `runner.CheckSweepClaim` (purpose `sweeps`, the namespace of the fence, each kind is `runner.SweepKind(pool)`), checks the fence and claims the oldest sweep of the pool, all in one transaction. The SQLite and PostgreSQL `Runners` stores implement it, because they hold the pools and the durable operations in one database. `dustpan.RunnerStores` now includes the port. The conformance cases are in `pkg/runner/runnertest/sweep_claim.go`, and the reference store, SQLite and PostgreSQL run them. The claimer keeps its reads of the pool before and after the claim as defense-in-depth layers, with comments that name the store check. A refusal of the claim transaction gives no work (204), with no release, and the claimer logs it with the runner.
- The report handler writes an audit entry (`runner.sweep.report.refused`) for each refusal with a status below 500. It also refuses a report store that returns before the end of the body (401 `bad-proof`). The port cannot drop a staged report, so the report store must read the body to its end before it commits.
- The report bounds (413), the line format (400) and the second upload (409, the claim ended) are rules of the report store in `pkg/dustpan/sweep_report.go`. `TestSweepReport` and `TestSweepReportReader` cover them; the handler tests cover the 400, 401, 409 and 413 answers with a fake store.
- Refusals in `pkg/runner/sweep_claimer.go` (owner, lease, pool ID, purpose, fence) check values that the server builds from the stored pool, not request input, and a domain package has no audit port. The poll handler answers them. They are not caller refusals, so they write no audit entry.
- The fix round adds the `runner.ErrReportTooLarge` sentinel (wraps
  `ErrInvalid`) and its 413 mapping with the protocol error shape. The
  report handler refuses a declared body above 1 GiB before it reads, and
  stops the stream past the bound at the handler even when the store reads
  without a bound. The report store still owns the line, record, tag and
  scope bounds, the header and scope-subset checks, the cut-stream drop,
  the second-upload refusal and the sweep advance: none of that exists
  yet, and the docs page still says the route is not served.
- A lost claim after a takeover answers 409 from the session store in
  `checkSession`, before the report handler runs, exactly as for a step
  or a log chunk. The handler writes no audit entry for a refusal that
  never reaches it, and the protocol answers hold the sentence of the
  sentinel only.

## Review round 3 (25 Nov 2026)

- Not covered, open until the report store exists (see `SPEC-FINDING.md`): the scenarios "Upload ends the
  sweep", "Scope outside the target", "Malformed line" (beyond the fake-store 400), "Valid report stored
  encrypted", header and scope subset, cut stream, tag and scope caps, the 64 KiB line bound, "Unknown purpose"
  (400), "No installation pool" and "Sweep runner polls under the pool". Tasks 1.2, 2.2 and 2.5 are unticked.
- design.md still states that the purpose is read in the claim transaction. The claimer reads it before the
  claim and again after it (`pkg/runner/sweep_claimer.go`, `Claim`); a change between the recheck and the commit
  is not closed. The person who edits design.md must record this.
- Fixed: audit entry for a `phaseOf` refusal in the report handler, `signedHashReader` now records the match
  (a store that drops the read error gets 401), audit entry `runner.sweep.claim.released` at the poll handler
  (`runner.ErrSweepClaimRefused`), `ErrClaimLost` tests for `Renew` and `Release`, audit assertions for each
  handler guard, docs sentence narrowed, internal references removed from comments.
- Not changed: the body of the finish refusal holds the sentinel sentence only, as every protocol answer does
  (`internal/api/runnerapi/errors.go` `sentenceOf`); the spec text `a sweep has no finish` is the log text. Change
  the spec, or decide to put wrap text into protocol answers.

## Not applicable

- 3.1: the change adds only the runner protocol route `PUT /runner/v1/session/sweep-report`, which is outside `/api/dustpan/v1` and not in `internal/api/apidesc/openapi.json`. `go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description` and `make clients-generate` change no file in Git, and `make clients-check` passes.

## Review triage (fix round, 25 Nov 2026)

Fixed, with the check that proves each guard:

- `pkg/runner/sweep_claimer.go`: added the `ErrReportTooLarge` sentinel; it
  wraps `ErrInvalid`, so the `SweepClaimer.Report` contract in
  `pkg/runner/store.go` stays true. `pkg/runner/store.go` names it in the
  `Report` doc.
- `internal/api/runnerapi/errors.go`: `classifyProtocolOther` maps
  `runner.ErrReportTooLarge` to 413 with the protocol error shape (code
  `invalid`, per the error table the proposal re-states). The case stays
  before the `ErrInvalid` case. Check: the new `report above the bound`
  case of `TestSweepReport` answers 413; with the mapping disabled it
  answers 400.
- `internal/api/runnerapi/sweep_report.go`: the handler checks the declared
  size (`r.ContentLength` above `unmanaged.MaxReportBytes`) before it reads
  a byte, and streams the body through the new `sweepBoundReader`, which
  returns an error wrapping `ErrReportTooLarge` past the bound. The store
  counts the stream too. Checks: `TestSweepReportHandlerChecks/declared
  size above the bound` (413, zero store calls; 204 without the check) and
  `TestSweepBoundReader` (passthrough, exact-boundary EOF, overflow).
- `internal/api/runnerapi/sweep_report.go`: the `len(c.contentSHA256)`
  guard now has its own test through the new `SweepReportPut` hook in
  `internal/api/runnerapi/export_internal_test.go`, which calls the handler
  alone and skips the proof check like `PutLog` does. Without the guard the
  case answers 401, not 400.
- `pkg/runner/sweep_claimer_test.go`: the `kind with no sweep prefix gets
  no work` case pins the `!ok` check of `sweepPoolID`. Without it the kind
  `rp-1` claims the pool. Check: the case fails when the check is removed.
- `internal/api/runnerapi/sweep_report_test.go`: `TestSweepReportFinishRefused`
  pins the `No finish route` scenario (400 `invalid` for a finish of a sweep
  session). The answer holds the sentence of the sentinel only, as every
  protocol answer does; the wrap text `a sweep has no finish`
  (`internal/api/runnerapi/session.go:879`) lives in the log line, not the
  body. `TestSweepSessionHasNoSteps/finish` covers the same refusal
  generically.

Not fixed, with the reason at the file and line:

- Lost-claim audit (`sweep_report.go:27`, `sweep_report_test.go` lost claim):
  the 409 after a takeover comes from the session store
  (`internal/store/sqlite/runner.go:1501`, `Session` returns
  `runner.ErrClaimLost` for a claim that is not live), so `checkSession`
  refuses it in the wrapper and `sweepReport` never runs. No sweep-report
  audit entry is possible there, as for a bad proof or a missing hash
  header, and as for the lost-claim step and log paths
  (`internal/api/runnerapi/session.go:583-587` answers `jobPhaseOf`
  errors with no entry). Recording on the `phaseOf` path was tried and
  reverted: the cited scenario cannot reach it. The test pins 409 with
  zero store calls and says where the refusal happens.
- Wrapper refusals (`proof of another key`, `no hash header` pinning
  `audited: false`): correct as is. `enforce`
  (`internal/api/runnerapi/enforce.go:68-69`) refuses them before the
  handler runs, so the handler has no session or claim to name, and the
  session scenarios of `session_test.go` pin the same behavior (401, no
  entry) for every route.
- Release record at the poll handler (`sweep_claimer.go:203`): not added.
  The domain package has no audit port and no logger, the poll handler
  cannot tell a pre-claim refusal (no claim happened) from a post-claim
  release without a port change that no task asks for, and the job path
  sets the precedent: a cleanup release after a failed record is silent
  unless the release itself fails, and then it logs at Warn
  (`internal/api/runnerapi/protocol.go:519-522`, `562-565`). The runner
  sees the returned error, and the durable operation keeps its own claim
  history.
- `pkg/dustpan/sweep_report.go` and `Sweeps` wiring (`pkg/dustpan/runners.go:205`):
  blocked, see `Actions for a person`. Task 2.5 is unticked again: its
  check (`-run TestSweep` in `pkg/dustpan`) matches only the unrelated
  retention-sweep tests, so it cannot prove the work.
- Spec scenarios owned by the missing report store (malformed line beyond
  the fake-store 400 case, header and scope subset, cut stream, tag and
  scope caps, incomplete scope, upload ends the sweep): no new handler
  tests. The handler pins its answers with the fake store (400, 409, 413);
  the parsing, bounds, drop and advance rules live in the store that does
  not exist yet.

## Actions for a person

- Decide the scope of the denial entry of the shared session check. It covers
  the upload routes only (`refuseSession` in
  `internal/api/runnerapi/session.go`, the `isUpload` gate), as the operator
  instruction says. A review asks for one entry on each session route (step
  begin and end, finish, plan commit). Remove the gate and change
  `TestSessionRefusalOnAJobRouteWritesNoEntry` if the answer is yes.
  (Done in a later round: the gate is gone and each session route writes an entry.)
- None of the questions about the denial entry of a sweep refusal is open (see
  "Round K15" below).
- Change the Check of task 2.9 in
  `openspec/changes/add-job-session-paths-runner-sweep-claimer-wiring/tasks.md`
  to: "Check: `go test ./pkg/dustpan/ -run 'TestSweepDenial' -count=1` passes."
  The tests `TestSweepDenialStaleFenceInstallationScope`,
  `TestSweepDenialForeignFenceOwnNamespace` and
  `TestSweepDenialForeignFenceUnknownSweep` are in
  `pkg/dustpan/sweep_state_internal_test.go`. The command in the task, on
  `./pkg/runner/`, matches no test.
  (Done on main: the Check of task 2.9 now names `./pkg/dustpan/`.)
- Add the answer of a server with no sweep store to the endpoint line in
  `openspec/changes/add-job-session-paths-runner-sweep-claimer-wiring/design.md:79`.
  Exact text: "Endpoint: `PUT /runner/v1/session/sweep-report` answers 204,
  400, 401, 409 and 413 with the protocol error shape, and 404 `not-found`
  on a server that has no sweep store. No finish route."
  The handler answers 404 from `runner.ErrNotFound`
  (`internal/api/runnerapi/sweep_report.go:64`), and
  `TestSweepClaimFlowWithoutScanStore` checks it.

## Review fix round (29 Nov 2026, fourth)

- `internal/api/runnerapi/sweep_report.go`, `recordSweepClaimFailure`: an
  error that wraps only `durable.ErrNoWork` (an idle poll) now writes no
  entry. Before, it fell through to the `server-failure` entry, so each idle
  poll of a sweep pool wrote one. A refused claim also wraps `ErrNoWork`, but
  its sentinel branch runs first, so it keeps its entry. I kept the call in
  the `ErrNoWork` branch of `claimSweep` for that reason: removing the call
  would lose the record of a refused claim.
  `TestSweepNoWorkWritesNoRelease` now also expects no
  `runner.sweep.claim.refused` entry. Before the fix it failed:
  `sweep_report_test.go:934: claim refusal entries = [{At:... }]`.
- `internal/api/runnerapi/protocol.go`: the comment of `claimSweep` now says
  that an unmatched error answers 500 and writes one denial entry with the
  reason `server-failure`, and that an idle poll writes no entry.
- `pkg/dustpan/sweep_report.go`: when the target of the sweep is gone or not
  readable, the new helper `claimedTarget` fails the sweep under the live
  claim and writes one denial entry before it returns the error. New case
  `runTargetGone` in `TestSweepReport`. Before the fix it failed:
  `status = "running" after a refusal, want failed`.
- `pkg/dustpan/sweep_state_internal_test.go`: new case `runDispatchedClaimed`
  (a sweep moved to dispatched with `AdvanceScan`, then `MarkClaimed`): the
  status is running, one claim entry and no dispatch entry of the runner.
  With the `ScanQueued` guard changed to dispatch always, it failed:
  `MarkClaimed on a dispatched sweep: sweep takes no such event`. I put the
  guard back.
- `docs/reference/runner-api.md`: a server without the four stores gives no
  sweep work, and a report gets 404 `not-found`.
- Not changed: the report is sealed with `secret.NewScope(namespace,
  operation)` (`pkg/dustpan/sweep_report.go`, `write`). A `secret.Scope` is
  always a namespace and an ID (`pkg/secret/secret.go:80`); no scope covers a
  whole namespace. Each sealer in the repository uses the ID of its object,
  and `pkg/dustpan/sinks.go:35` calls such a key "the data key of the
  namespace" too.
- Checks: `go build ./...`; `gofmt -l` (clean); `golangci-lint run
  --allow-serial-runners ./pkg/dustpan/ ./internal/api/runnerapi/` (no
  issues); `go test -short -count=1 ./pkg/dustpan/ ./internal/api/runnerapi/
  ./pkg/runner/` (3288 passed); `make docs-lint` (exit 0).

## Review fix round (29 Nov 2026, third)

- `internal/unmanaged/ports.go`: `CompleteScan` and `ScanReportKey` move into
  `ScanTargetStore`, as design.md "Structure" and task 2.6 say. `ScanStore`
  keeps the same method set, so no caller changes.
- `internal/api/runnerapi/sweep_report.go`: the comment on the hash check after
  `Report` now says that the check only detects a mismatch. It runs after the
  store returns, so it cannot undo an end of the sweep. The check stays.
- `docs/reference/runner-api.md`: the report paragraph says that a crash between
  the upload and the end of the sweep can leave the encrypted report without a
  reference, and that no cleanup deletes it yet.
- `pkg/dustpan/sweep_state.go`, `sweepDenials.record`: when the namespace of the
  sweep is not known (no home reader, or the operation or its pool is not
  found), the fence of the caller can be foreign. The entry now goes to the
  installation scope (`serverAppend`), with the namespace of that fence in the
  reason. Before, it went into the namespace of the caller's fence. With no
  installation store, nothing is written and the warn line stays.
- New test `TestSweepDenialForeignFenceUnknownSweep`: an empty claim under the
  fence of another namespace writes zero entries there, and one entry in the
  installation scope. The cases with no known sweep (`runEmptyID`, `runCRLFID`,
  `runReleaseCRLFID`, `runUnknown`, and `runLostClaimOperation` in the report
  tests) now expect the entry in the installation scope and none in the
  namespace. I did not run the new test against the old code. By reading the
  old code, it writes the entry into the foreign namespace, so the test fails.
- Checks: `go build ./...`; `golangci-lint run --allow-serial-runners` on
  `./pkg/dustpan/...`, `./internal/unmanaged/...`, `./internal/api/runnerapi/...`
  (no issues); `go test -short -count=1` on those packages and
  `./internal/store/sqlite/...` (3296 passed); `make docs-lint` (0 hard).

## Round K15

- The PM adds the split to the spec. (`ScanStore` embeds `ScanTargetStore`.)
- A denial under a stale fence goes to the installation scope
  (`sweepDenials.entriesAppend`, `pkg/dustpan/sweep_state.go`). The entry names
  the namespace, the stale version and the refusal. The warn line stays.
  `TestSweepDenialStaleFenceInstallationScope` is in
  `pkg/dustpan/sweep_state_internal_test.go`, not in `pkg/runner`: the runner
  tests use fakes and cannot read an audit entry.
- A denial under a foreign fence goes to the namespace of the sweep, under its
  current fence. `sweepHome` finds it from the durable operation of the claim
  (operation kind, pool, namespace). `runForeignFence` expects the entry in
  `ns`; `TestSweepDenialForeignFenceOwnNamespace` expects none in the foreign
  namespace.
- The guard `sweep == ""` in `checkSweepID` stays, with a defense-in-depth
  comment. `TestCheckSweepIDEmpty` reaches it directly.

## Review fix round (29 Nov 2026, second)

- `docs/reference/runner-api.md`: the session check writes a denial entry on
  each session route (an upload, a step, a finish). The Sweeps section now
  says that the exchange of a sweep claim answers the sweep assignment, and
  that the step, log and finish routes get 400 `invalid` for a sweep session.
- `pkg/dustpan/sweep_report.go`: a `stagedKey` refusal fails the sweep under
  the key of the operation, so the sweep ends as failed with one fail entry.
  `runStagedKeyRefusal` now calls `requireSweepFailed`. Before the fix:
  `status = "running" after a refusal, want failed`.
- `pkg/dustpan/sweep_state_internal_test.go`: the new case `runReleaseCRLFID`
  sends CR and LF to `MarkReleased`, and `runCRLFID` now checks the error and
  the reason of the denial. With the ID check of `MarkReleased` removed:
  `MarkReleased with CR and LF = invalid sweep: sweep ID "scn\r\nx...` (the
  error is no longer `runner.ErrSweepState`).
- `internal/api/runnerapi/sweep_report.go`: a phase error of a runner that the
  lookup does not find writes the refusal entry in the installation scope.
  Test `TestSweepReportNeedsASweepSession/.../runner_that_is_gone`. Before the
  fix: `sweep_report_test.go:411: sweep report refusal entries = [], want 1`.
- `internal/api/runnerapi/session_refusal_audit_test.go`: the new test
  `TestSessionBodyRefusalOnAJobRouteWritesEntry` sends a body above the bound
  to renew, step begin, step end and finish, and expects one entry with the
  reason `body`. Each route gets its own server, because the denial limiter
  puts this refusal and the "no release" refusal under one key. With the
  `refuseSession` call removed: `session_refusal_audit_test.go:595: session
  refusal entries = [], want 1`.
- `internal/api/runnerapi/protocol.go`: the comment of `claimSweep` says that
  a claimer error that matches no refusal sentinel is a server failure: 500,
  no audit entry, and a log line. The new test
  `TestSweepClaimServerFailureWritesNoEntry` pins it.
- Not changed: `ScanTargetStore` in `internal/unmanaged/ports.go`.
  `.golangci.yml:605` sets `interfacebloat` to 8, and `ScanStore` on main has
  8 methods. With `CompleteScan` and `ScanReportKey` it has 10, so one flat
  interface fails lint, and the rules forbid a `//nolint` and a config change.
  `CompleteScan` and `ScanReportKey` are declared on `ScanStore` itself, as
  the spec says. Only the four target methods moved to the embedded part.
- Not changed: the stale-fence denial and ruling 6 (see "Actions for a
  person").

## Review fix round (29 Nov 2026)

- `internal/api/runnerapi/session.go` `signedHash`: a release refusal and a
  body-read refusal on a job route now go through `refuseSession` (reasons
  `release` and `body`). `runJobRouteRefusal` sends a request with no release
  on each job route and expects a third entry.
- `internal/unmanaged/scan.go` `checkCompletionReportKey`: a key with no
  attempt segment is refused. The `CompleteScanInvalid` table has the row "key
  with no attempt segment".
- `internal/unmanaged/ports.go`: `ScanTargetStore` stays. I removed it, and
  `interfacebloat` then failed on `ScanStore` (too many methods with
  `CompleteScan` and `ScanReportKey`). The config must not change, so the split
  is needed; a comment on the type now says why.
- Comments in `pkg/dustpan/sweep_state.go` and the `AdvanceScan` doc now say
  that each state move writes an entry.
- Not fixed: the stale-fence denial entry (see "Actions for a person").

## Review fix round (28 Nov 2026): guard tests of the report key

- `pkg/dustpan/sweep_report.go` (`write`): the `blob.ParseKey` check has a
  defense-in-depth comment. It names the layers that it does not rely on
  (`stagedKey`, the blob store, `CompleteScan`).
- `pkg/dustpan/sweep_report_internal_test.go`:
  - `TestStagedKeyRefusesABadKey` calls `stagedKey` with the sweep IDs `..`,
    `../escape` and the empty ID, and with the namespace `..`. It expects
    `runner.ErrInvalid` and no key. When the guard was removed, all 4 rows
    failed (`stagedKey("acme", "../escape") = "namespaces/acme/sweeps/../es...`).
  - `TestSweepReport` "a write with a key that is not a blob key is
    refused" calls `write` with the key `../escape`. It expects
    `runner.ErrInvalid`, no read of the body and no report blob. When the guard
    was removed, the row failed (`write with the key ../escape = write the
    sweep report blob: pu...`).
- `internal/api/runnerapi/sweep_report_test.go`: the row "header that carries
  an extra scope" is now "store refuses an extra scope". The report store
  makes the subset check, not the handler, so this row proves only the answer
  and the audit entry. A comment points to `TestSweepReport` "a scope outside
  the target is refused" in `pkg/dustpan`, which proves the check.
- Not changed: the `isUpload` gate at `internal/api/runnerapi/session.go:258`.
  The review also says that the PM must decide it first. The decision is under
  "Actions for a person".
- Checks: `go test -short -count=1 ./internal/api/runnerapi/ ./pkg/dustpan/`
  (2824 passed), `golangci-lint run` on both packages (no issues), `gofmt -l`
  (clean), `make subtestcheck` (passes).

## Finish round (27 Nov 2026, operator instruction 4)

- 2.7: `make generate` leaves no diff (`git status --porcelain` shows only
  `DRIVER-NOTES.md`), so `sqlc diff` is clean. `go test ./pkg/backup/
  ./internal/store/sqlite/ -run 'Unmanaged|Backup|Devstrip' -count=1`
  passes (both packages ok). `pkg/backup/devstrip_coverage_test.go` is
  unchanged, as the task now asks.
- 3.1: `go test ./pkg/dustpan -run TestAPIDescriptionGolden
  -update-api-description -count=1` passes and changes no file.
  `make clients-generate` writes 14 files under `clients/typescript` with
  no Git diff (`git status --porcelain` clean except `DRIVER-NOTES.md`).
  `make clients-check` passes. No generated file changes, as expected:
  the change adds only the runner protocol route
  `PUT /runner/v1/session/sweep-report`, which is outside
  `/api/dustpan/v1` and not in `internal/api/apidesc/openapi.json`.
- 4.1 and 4.2: replaced by the next section.

## Finish round (26 Nov 2026, operator instruction 6)

Runs of this round, quoted:

- 2.7: `make generate` ran sqlc and the generators, and `git status
  --porcelain` after it lists no new file and no generated file, so
  `sqlc diff` is clean. `go test -count=1 ./pkg/backup/
  ./internal/store/sqlite/ -run 'Unmanaged|Backup|Devstrip'`: "Go test:
  207 passed in 2 packages". Ticked.
- 3.1: `go test ./pkg/dustpan -run TestAPIDescriptionGolden
  -update-api-description -count=1`: "1 passed". `make clients-check`:
  "ok opendustpan.org/opendustpan/internal/clientgen/cli". `git status
  --porcelain internal/api/apidesc clients` prints nothing: the change adds
  no route under `/api/dustpan/v1`, so no generated file changes. Ticked.
- 4.1: `go test -count=1 ./pkg/dustpan/ -run
  'TestSweepClaimFlow|TestSweepReport|TestSweepState'`: "Go test: 31 passed
  in 1 packages". The test opens the session with the handoff token through
  the runner store, because the session route refuses a sweep claim (see
  "Differences from main"). Ticked.
- 2.5 fix (report store): the new cases of `TestSweepReport` (no header,
  blank first line, late malformed line, cut stream, blob store that stops
  early, one blob for a valid report, `runner.ErrInvalid` for a malformed
  line) and `TestSweepReportReader` (each bound and line rule) failed before
  the fix ("a report with no header is refused: nil error", "a blob store
  that stops early leaves no blob: nil error", "malformed line = invalid
  sweep report: ...") and pass after it.
- 4.2: not ticked; `make check` runs in CI. Fast checks of this round:
  `go build ./...` passes. `go vet` on `./pkg/dustpan/ ./pkg/runner/
  ./internal/unmanaged/... ./internal/store/sqlite/
  ./internal/store/postgres/` passes. `golangci-lint run
  --allow-serial-runners` on `./pkg/dustpan/ ./pkg/runner/
  ./internal/api/runnerapi/` (and before the fix also on
  `./internal/unmanaged/... ./internal/store/sqlite/
  ./internal/store/postgres/`): "No issues found". `go test -short
  -count=1` on `./pkg/dustpan/ ./internal/api/runnerapi/`: "2718 passed in
  2 packages"; before the fix, on the eight touched packages: "2380 passed
  in 8 packages". `make subtestcheck` and `make semgrep` pass.
  `make docs-lint` fails only on the `.repowise/decisions.yaml` drift from
  the main merge ("adr-decisions: .repowise/decisions.yaml is not the output
  of the ADRs"); `make adr-decisions` is not an allowed target here.
  `docs/reference/runner-api.md` now gives the served route, the state
  moves, the bounds and the session gap. Usability walk: the gap of the
  session route blocks a real launcher (see "Actions for a person").

## Review fix round (26 Nov 2026): purpose and fence in the claim transaction

- Finding "purpose and fence checks run before and after the claim": fixed.
  The conformance cases came first. With a `ClaimSweep` in the reference
  store that had no check, `go test -run 'TestReferenceStore/a_sweep_claim'
  ./pkg/runner/runnertest/` failed 5 cases ("ClaimSweep of a pool for jobs =
  <nil>, want runner request is not valid", "ClaimSweep with a stale fence =
  <nil>, want ... namespace changed ...", the unknown pool, the fence of
  another namespace and the kind of another pool). With the checks: the
  reference store passes 61 cases, and `go test -count=1 -timeout 60m -run
  'TestRunnersConformance|TestDurable|TestUnmanaged' ./internal/store/sqlite/`
  passes 202 tests. The PostgreSQL suites skip here (no database), and CI runs
  them. The PostgreSQL durable claim moved into the helper `claimNext`, so
  `DurableOperations.Claim` and `Runners.ClaimSweep` share it.
- Hostile tests for each layer: `TestCheckSweepClaim` (the domain rule),
  the runnertest cases (the store transaction), `TestSweepClaimer` (the
  claimer pre-check and the release after the post-check), and
  `TestSweepClaimerStoreRefusal` (a store refusal gives 204 with no release
  and no state move).
- Finding "installation pool in a test comment": fixed in
  `internal/api/runnerpools/admin_test.go`. `rg -n -i 'installation pool'
  pkg/runner internal/api/runnerpools` finds nothing.
- Checks of this round: `go build ./...` passes. `go vet` on the touched
  packages and their importers passes. `golangci-lint run
  --allow-serial-runners ./pkg/runner/... ./pkg/dustpan/
  ./internal/store/sqlite/ ./internal/store/postgres/
  ./internal/api/runnerpools/ ./internal/servertest/ ./load/`: "No issues
  found". `go test -short -count=1` on `./pkg/runner/... ./pkg/dustpan/
  ./internal/api/runnerapi/ ./internal/api/runnerpools/
  ./internal/store/postgres/`: "3639 passed in 7 packages". `make
  subtestcheck` and `make semgrep` pass. `make docs-lint` ran after the
  edit of `docs/reference/runner-api.md`, but its output was too long to
  read inside the worktree, so its final result is not recorded here. The
  driver gate runs it.

## Review fix round (28 Nov 2026): back to AdvanceScan, and the other findings

- Reverted by the spec (task 2.8, "Add no method to `unmanaged.ScanStore`"):
  `ScanStore.AdvanceScanRecorded` is gone from the port, both SQL adapters,
  the memory adapter, the conformance suite and the state store. The state
  store calls `AdvanceScan`, so dispatch, claim and release write no entry of
  their own; the end of the sweep writes its entry. The round "the record of
  a state move shares its transaction" below is superseded by this.
- Superseded by the round of 26 Nov 2026 below: `CompleteScan` and
  `ScanReportKey` are now direct methods of `ScanStore`, and only the four
  target methods stay in the embedded `ScanTargetStore`.
- `sweepClaimEntry` sets no source address and no user agent.
- `CompleteScan` appends its entry for each end event, also for the uploaded
  report that moves the sweep to `matching` (SQLite, PostgreSQL, memory). The
  case "CompleteScan appends the entry of an uploaded report" forces the append
  to fail and expects the sweep to stay running; it skips where an adapter
  cannot force the failure (the memory adapter).
- `CheckCompletion` and the claim checks of the adapters refuse a claim with no
  operation. New rows "no claim token" and "claim with no operation".
- `stagedKey` adds a random value for each call. `StoreSweepReport` checks the
  live claim of the operation before it writes a byte. `CompleteScan` checks
  the claim again (defense in depth). Tests: lost claim writes no blob and
  reads no body, second upload keeps the first blob, stale fence leaves no
  blob, `TestStagedKeyIsUniquePerCall`.
- The poll handler writes `runner.sweep.claim.refused` for a refusal before a
  claim exists (`ErrInvalid`, `ErrNotFound`, `ErrFenced`, also through
  `ErrNoWork`). Test `TestSweepClaimRefusalIsRecorded`.
- The claimer removes CR and LF from the runner and the operation in its log
  lines. Test `TestSweepClaimerLogsHoldNoCRLF`.
- `Release` treats `durable.ErrNotFound` from `Get` as success. Test
  `TestSweepReleaseOfGoneOperation`. The two `MarkClaimed` subtest names are
  swapped back to match their errors.
- Not changed: the session check audit of non-upload routes (main's behavior).

## Review fix round (26 Nov 2026): the record of a state move shares its transaction

- Finding "the audit record of each state move is appended after the move
  commits": fixed. The new port method
  `unmanaged.ScanStore.AdvanceScanRecorded` applies the move as
  `AdvanceScan` does and appends the entry at each move, in the transaction
  of the move. The memory, SQLite and PostgreSQL adapters implement it.
  `pkg/dustpan/sweep_state.go` calls it and no longer appends through
  `audit.Store`, so the wiring in `pkg/dustpan/runners.go` no longer opens
  the audit store for the claimer.
- Tests first: the conformance case "sweep store: AdvanceScanRecorded
  appends the entry of each move with the move" forces the audit append to
  fail (`Harness.FailAudit`, a trigger in SQLite and PostgreSQL) on the
  claim move and expects the sweep to stay dispatched. With the SQLite
  method set to append at an end status only, it failed ("claim with a
  forced error after the write: nil error, want an error"); with the fix it
  passes. The new `TestSweepState` case "a failed record leaves the sweep
  where it was" gives the state store a sweep store whose recorded move
  fails, and expects the error, a queued sweep and no record. The old
  code (move, then a separate append) would return no error there.
- Checks: `go build ./...` passes. `go vet` on `./pkg/dustpan/
  ./internal/unmanaged/... ./internal/store/sqlite/
  ./internal/store/postgres/` passes. `golangci-lint run
  --allow-serial-runners` on those packages: "No issues found". `go test
  -short -count=1` on those packages and `./pkg/runner/...`: "1972 passed in
  8 packages". `make subtestcheck` passes, `gofmt -l` lists nothing. The
  PostgreSQL suites skip here (no database); CI runs them.
- The design's Risks section still says that the events dispatch, claim and
  release append no entry. A person must update it (see "Actions for a
  person").

## Review fix round (26 Nov 2026): the session check audits its refusals, and a missing proof header gets 401

Operator instruction, on top of commit a2ea0310d. Two review findings.

**Finding 1: refusals of the shared session check write no audit entry.**

- `internal/api/runnerapi/session.go`: every refusal of `checkSession` and of
  `signedHash` (the upload branch) now goes through `refuseSession`. The
  helper writes one denial entry with the action `runner.session.refused`
  through `h.refusals.Record`, and returns the same error. It runs only for
  the upload routes (`isUpload`), and not for a server error (status 500).
- The reasons: `proof-key` (a proof of another key), `hash-header` (a
  missing or malformed hash header), `session-unknown` (an unknown session),
  `session-expired` (the claim of the session is no longer live: the store
  returns `ErrClaimLost`), `session-retired`, `proof-header` (no proof
  header, or a malformed one), and `release`. A proof of another key names
  the runner of the session, its namespace and its claim. The other reasons
  name no runner: they use the unverified subject `unverified-launcher` in the
  installation scope.
- The wrong-kind refusal keeps its own entry (`recordWrongKind`), so it is
  still one entry. The credentials route keeps its current behavior: the
  session check of that route is not an upload, so it writes no entry, and
  its comment at `session_credentials.go:362` stays true.
- `docs/reference/runner-api.md`: the sentence that said the check writes no
  audit entry now says that each refusal writes a denial entry with the
  action `runner.session.refused`.
- Tests: `internal/api/runnerapi/session_refusal_audit_test.go` has
  `TestSessionRefusalIsRecorded`, one row for each of the four cases on each
  of the three upload routes (log, plan upload, sweep report). Each row
  checks the one entry, its reason, its subject and its scope, and that no
  sweep or log entry was written for the same refusal.
- `refuseReportOfLostClaim` (`sweep_report_test.go`) now asserts the entry,
  with the reason `session-expired`.

**Finding 2: a request with no proof header answers 401, and the server reads
no body.**

- `contentHash` (`session.go`): a missing hash header is now `ErrBadProof`
  (401). A header that is present but is no hash stays `ErrInvalid` (400).
  `session_test.go:1066-1068` ("header that is no hash") still expects 400,
  and it passes.
- The check of an upload never reads the body. `TestUploadNoProofReadsNoBody`
  calls the handler directly with a body reader (`unreadBody`) that fails the
  test when it is read. It runs on the three upload routes and checks 401
  bad-proof and the entry `proof-header`.
- `sweep_report_test.go`, `TestSweepReport`: the row "no hash header" now
  expects 401 with no store call. Two new rows: "no proof header" (401, no
  store call), and "header that carries an extra scope" (400). The extra
  scope row returns the error of `unmanaged.CheckHeaderScopes`, wrapped as
  the report store wraps it (`runner.ErrInvalid`), so the row exercises the
  real scope check. The scope rule is in the report body (its header line),
  not in an HTTP header.
- `checkRefusalReasons()` in `sweep_report_test.go` maps the rows that the
  shared check refuses to their reason. These rows check the session entry
  and no sweep entry.

**Mutation proof (finding 1).** I put `return err // MUTATION: audit call
removed` in front of the recorder call in `refuseSession`, so the call did not
run. Then I ran `go test ./internal/api/runnerapi/ -run
'TestSessionRefusalIsRecorded|TestUploadNoProofReadsNoBody|TestSweepReport'`:
23 subtests failed on the entry check. The failing lines:

- First run, on the code before the lint fixes: `session_refusal_audit_test.go:167:
  session refusal entries = [], want 1` (and the same line at `:239`),
  `sweep_report_test.go:171: session refusal entries = [], want 1` (the
  "proof of another key", "no hash header" and "no proof header" rows of
  `TestSweepReport`), and `sweep_report_test.go:407: session refusal entries =
  [], want 1` (`TestSweepReportNeedsASweepSession/lost claim`).
- Second run, on the final code: `session_refusal_audit_test.go:162:
  session refusal entries = [], want 1` (`TestSessionRefusalIsRecorded/sqlite/
  sweep_report/proof_of_another_key`) and `session_refusal_audit_test.go:250:
  session refusal entries = [], want 1` (`TestUploadNoProofReadsNoBody/sqlite/
  log`).

The call that I removed, restored afterwards, is the line
`h.refusals.Record(r.Context(), r, p, refusal.Denial{` in `refuseSession`
(`internal/api/runnerapi/session.go:283`). The mutation marker is gone.

**Checks run here:**

- `go test ./internal/api/runnerapi/ -count=1 -timeout 60m`: "656 passed in 1
  packages".
- `go vet ./internal/api/runnerapi/`: no output.
- `golangci-lint run --allow-serial-runners ./internal/api/runnerapi/`: "No
  issues found".
- `gofmt -l internal/api/runnerapi`: no output.

**Notes for the reviewer:**

- The session entries go through the shared denial limiter (`Record`). One
  entry is written per window for a principal, an action and an object kind.
  Unauthenticated refusals share the key `unverified-launcher`, so a flood of
  them writes one entry per window and counts the rest. This is the bound
  that the other refusal entries already have.
- An expired session names no runner, because the store does not return the
  session row when its claim is no longer live. The entry lands in the
  installation scope.
- `design.md` lines 180 and 184 are unchanged, and nothing under `openspec/`
  was edited.

## Review fix round (26 Nov 2026): port shape, audit reader, guard tests

**Fixed:**

- `internal/store/sqlite/wal_test.go` is back to the text on main, with its
  `//nolint:contextcheck` line and the `storetest.StageAs` call. This change
  does not touch the file.
- `CompleteScan` and `ScanReportKey` are direct methods of `ScanStore` again,
  as task 2.6 says. `ScanReportStore` is gone. The four target methods stay in
  the embedded `ScanTargetStore`, because `interfacebloat` (`max: 8`) counts
  ten methods otherwise. `golangci-lint` reports no issues.
- The conformance `Harness` has the reader `Audited`. The memory adapter sets
  it, and `testCompleteScanUploaded` checks that the uploaded completion
  appends its entry. The SQL adapters set it to nil: their `FailAudit` case
  proves the append. Mutation: without the append in the memory
  `CompleteScan`, the case fails with "audit entries after the upload = 2,
  want 3".
- `TestSweepReleaseReadFailure` (pkg/runner): a store error from `Get` after
  the durable release returns "read the sweep of the claim" and applies no
  state event.
- Session check (internal/api/runnerapi/session_refusal_audit_test.go):
  a subject above the bound and an empty subject (`proof-header`), the release
  refusals (`release`: no header, a bad value, a newer version), the store
  reasons (`session-retired`, `session-store`), the 500 and 503 gate (no
  entry), and the `isUpload` gate (a refusal on renew, step begin, step end
  and finish writes no entry). A mutation of each guard fails its test.
- pkg/dustpan: `TestSweepReport` has rows for a claim of another owner and of
  another operation (each `durable.ErrClaimLost`, no blob, body not read).
  `TestSweepScopeReader` and `TestSweepScopeReaderFence` cover `Scope` and
  `Fence` with hostile kinds and an unknown pool.
  `TestSweepClaimFlowWithoutScanStore` builds the server without
  `WithScanStore`: the poll answers 204, and the report route answers 404.
  A mutation of each guard fails its test.

**Not changed, with the reason:**

- The claim refusals of the claimer (`scopeOf`, `storeRefusal`) already get an
  audit entry: `recordSweepClaimFailure`
  (internal/api/runnerapi/sweep_report.go:162) writes
  `runner.sweep.claim.refused` for `ErrInvalid`, `ErrNotFound` and
  `ErrFenced`. `TestSweepClaimRefusalIsRecorded`
  (internal/api/runnerapi/sweep_report_test.go:718) checks one entry for each.
  `ErrSweepClaimRefused` means "claimed, then released", so a refusal before
  a claim must not carry it. `TestSweepClaimerStoreRefusal` checks that the
  error keeps the sentinel that the handler audits.
- The refused reports get an audit entry in the handler:
  `recordSweepRefusal` (internal/api/runnerapi/sweep_report.go:116) writes
  `runner.sweep.report.refused` for each client refusal of the report store
  (a bad line, a scope outside the target, a size over the bound, a lost
  claim). The rows of `reportCases` (sweep_report_test.go:248) check it. A
  `CompleteScan` failure of the server is a 500 and writes no entry, as for
  the other routes.
- The claim moves (dispatch, claim, release) write no entry of their own.
  Task 2.8 says to use `AdvanceScan` and to add no method to `ScanStore`, and
  `AdvanceScan` appends its entry only at an end status.

**Checks run here:** `go build ./...` (no output); `go test -short` on
pkg/dustpan (2101 passed); `go test` on internal/api/runnerapi (697 passed);
`go test` on internal/unmanaged/... and pkg/runner/... (398 passed);
`go test ./internal/store/sqlite/ -run 'TestUnmanaged|Backup|WAL'` (129
passed); `golangci-lint` on all touched packages ("No issues found");
`gofmt -l` (no output); `make subtestcheck` (passes). The PostgreSQL suites
skip here.

## Review fix round (28 Nov 2026): operator instruction 19 — two findings

**Finding 1: `saveScan` reads `s` and changes it through `&s` in one expression.**

- `internal/store/sqlite/unmanaged_scans.go` and
  `internal/store/postgres/unmanaged_scans.go`: the call
  `saveScan(ctx, q, scanWrite{..., s: s, reportKey: completionUpdate(&s, c)})`
  now calls `reportKey := completionUpdate(&s, c)` on its own line before the
  `saveScan` call, and passes `reportKey` in the literal.
- Check: `go build ./...` passes, `go vet` on both store packages passes,
  `gofmt -l` lists nothing, `golangci-lint run` on both packages reports no
  issues. `go test ./internal/store/sqlite/ -run 'TestUnmanagedScanStoreConformance/(CompleteScan|ScanReportKey)|TestUnmanagedCompleteScanEndsTheClaim' -count=1` passes; PostgreSQL runs the same names in CI.
- `internal/store/sqlite/wal_test.go` is untouched: it is as main has it, with
  its `//nolint:contextcheck` line still in place.

**Finding 2: the sweep finish refusal writes no audit entry.**

- `internal/api/runnerapi/session.go` (`sp.sweep` branch of `finish`): the
  refusal now calls `h.recordSweepRefusal(r, c, sp.pool.Namespace, err)`
  before `h.writeError(ctx, w, err)`, with `err = fmt.Errorf("finish of a
  sweep session: %w", errSweepNoFinish)`.
- `internal/api/runnerapi/sweep_report_test.go` (`TestSweepReportFinishRefused`):
  the test now uses `newSweepEnvWith(t, b, nil)` so it gets the audit log, and
  asserts exactly one `runner.sweep.report.refused` entry.
- Mutation proof: I removed the `recordSweepRefusal` call from
  `session.go`. The test failed:
  `sweep_report_test.go:611: sweep report refusal entries = [], want 1`.
  I restored the call, and the test passes again.

## Review fix round (28 Nov 2026): refused reports fail the sweep, and the pre-claim refusal sentinel

**Finding: a refused report leaves the sweep running and the claim open.**

- `pkg/dustpan/sweep_report.go` (`StoreSweepReport`): when `write` refuses a
  report (a bound, the format, the scopes, a cut stream, a failed seal or a
  failed blob write), the store now calls `failSweep`, which runs
  `CompleteScan` with `ScanEventFail` under the live claim, and then drops the
  staged blob. The reason of the completion and of its audit entry is a fixed
  sentence per refusal class (`refusalReason`), so a hostile report cannot put
  its bytes into the audit log; the log of the server holds the error itself.
  The entry (`sweepFailEntry`) names the runner, the operation and the token,
  with the outcome of a failure.
- The spec names this for each refusal scenario: "drops the staged report and
  fails the sweep" (`specs/runner-sweep-claimer/spec.md`, scenarios "Over-bound
  line refused", "Tag and scope limits", "Scope outside the target", "No
  header", "Malformed line"), and "fails the sweep through `CompleteScan` with
  the event fail" for "Cut stream".
- A refusal before the write (a lost claim, a stale fence, a read of the sweep
  that fails) still completes nothing: the fail completion under a lost claim
  or a stale fence would refuse itself. The claim then ends at its lease, and
  the stale fence cannot write by design.
- `pkg/dustpan/sweep_report_internal_test.go`: `requireRefusedReport` now
  asserts `ScanFailed` and reads the audit log back: exactly one
  `runner.sweep.report` entry with the failure outcome and the runner as the
  subject (`requireSweepFailed`). `runForeignScope` and `runMalformedLine`
  call it too, so each refusal class (bounds, format, scope, cut stream, blob
  store) reads its entry back. `runNoHeader` is one call now, because the
  first call ends the claim.
- New case "a blob store that refuses the write leaves no blob"
  (`failBlobs`): a `Put` that fails refuses the report, leaves no blob and
  fails the sweep.
- Mutation proof: I removed the `failSweep` call. `go test ./pkg/dustpan/
  -run 'TestSweepReport$'` failed on 9 subtests with
  `sweep_report_internal_test.go:818: status = "running" after a refusal,
  want failed`. I restored the call, and the test passes.

**Finding: reader caps.** `TestSweepReportReader` has the rows "a record above
the tag cap" (51 tags, `ErrInvalidReport`), "a record at the tag cap" (50 tags,
valid) and "a header above the scope cap" (1,001 scopes, `ErrInvalidReport`),
built by `recordWithTags` and `headerWithScopes`.

**Finding: `sweep_claim_flow_test.go` accepts 200 or 204.** The upload now
asserts 204.

**Finding: the pre-claim refusal sentinel.** The claim "the poll handler writes
no audit entry for these refusals" is wrong as it stands:
`recordSweepClaimFailure` (`internal/api/runnerapi/sweep_report.go:156`) writes
`runner.sweep.claim.refused` for every refusal that wraps `ErrInvalid`,
`ErrNotFound` or `namespace.ErrFenced`, and `TestSweepClaimRefusalIsRecorded`
(`internal/api/runnerapi/sweep_report_test.go:723`) reads one entry back per
refusal class. The sentinel still makes the classification precise, so I added
it:

- `pkg/runner/sweep_claimer.go`: the NEW sentinel `ErrSweepClaimDenied` names a
  claim that the server refused before it took any claim.
  `Claim` wraps a refusal of the scope read with it through the new
  `scopeRefusal`, which also gives the poll `durable.ErrNoWork` (204), as the
  spec scenario "Purpose mismatch gets no work" says; a scope store failure
  stays a failure of the server with no sentinel. `CheckSweepClaim` wraps each
  refusal with the sentinel and keeps `ErrInvalid`. `storeRefusal` wraps the
  refusal of the claim transaction with the sentinel and keeps `ErrNoWork`.
  `ErrSweepClaimRefused` still means "claimed, then refused and released".
- `internal/api/runnerapi/sweep_report.go` (`recordSweepClaimFailure`): the
  sentinel branch is first; the `ErrInvalid`/`ErrNotFound`/`ErrFenced` check
  stays as the defense in depth of the classification.
- `pkg/runner/sweep_claimer_test.go`: `checkClaimResult` pins the sentinel
  against a new `denied` field of `claimCase` (the refusals carry it; the
  defects "no owner" and "lease that is not positive", and the released
  claims, carry none). `TestSweepClaimerStoreRefusal` pins
  `ErrSweepClaimDenied == wantNoWork`. `requireNothingClaimed` stays at five
  arguments and keeps its release-record check.
  `TestSweepPreClaimRefusalIsRecorded` has one case per refusal (a pool of
  another purpose, a kind of another pool, a kind that is not a sweep kind, a
  pool that is gone, a claim transaction that refuses the purpose or the
  fence) and asserts the sentinel, `ErrNoWork`, the runner in the log, and no
  claim, release and state move. Its "a scope store that fails" case asserts
  the store error with no sentinel (`fakeScopes.scopeErr`, the new error field
  of the fake).

**Finding: `fakeScopes.Fence` never fails.** `fakeScopes.fenceErr` is the new
field, and `TestSweepClaimerFenceReadFails` asserts that a fence read that
fails refuses the report, the release and the renewal, and that each changes
nothing.

**Finding: the `MarkReleased` error branch has no test.**
`TestSweepReleaseStateError` asserts that a generic `MarkReleased` error is
the error of the release, after the durable release took effect.

**Findings rejected, with the reason:**

- Store-level denial entries for the report refusals (`pkg/dustpan/
  sweep_report.go`): the handler already writes `runner.sweep.report.refused`
  for each client-status refusal (`recordSweepRefusal`,
  `internal/api/runnerapi/sweep_report.go:116`), and the rows of
  `reportCases` (`internal/api/runnerapi/sweep_report_test.go:248`) read one
  entry back per class with `requireSweepRefusal`. The refusal classes that
  the store refuses with a client status are the same classes, so a store
  entry would write a second record per refusal. The sweep-level record is
  the fail entry of the fail completion, which this round adds with a read
  back per class. The paths that answer 500 (a read of the sweep that fails,
  a completion that fails) write no entry, as for every server error on the
  other routes.
- Store-level denial entries for the state moves (`pkg/dustpan/sweep_state.go:
  45`, `:71`): a refused move reaches the poll as no work
  (`durable.ErrNoWork`) with `runner.ErrSweepClaimRefused`, and the handler
  writes `runner.sweep.claim.released` (`recordSweepRelease`,
  `internal/api/runnerapi/sweep_report.go:192`). The runnerapi reads that
  entry back (`TestSweepStateFailureReleaseIsRecorded`,
  `sweep_report_test.go:686`), and `TestSweepStateFailureIsRecorded`
  (`pkg/runner/sweep_claimer_test.go`) pins the wrap. A denial entry in the
  state store would also fire for a release of a sweep that ended, which the
  claimer treats as success, so it would record normal operations as denials.

**Task 2.5 wording.** Recorded under "Differences from main": the scope reader
reads pools and namespaces; the target read is in `targetOf`
(`pkg/dustpan/sweep_report.go:387`), which uses `unmanaged.ScanStore.Targets`.

**wal_test.go.** `internal/store/sqlite/wal_test.go` is back to the text on
main (`git diff origin/main -- internal/store/sqlite/wal_test.go` is empty),
with its `//nolint:contextcheck` line and the `storetest.StageAs` call.

**Tasks ticked this round.** 2.7: `make generate` leaves no diff
(`git status --porcelain` lists only the files of this change), and
`go test ./pkg/backup/ ./internal/store/sqlite/ -run 'Unmanaged|Backup|Devstrip'
-count=1` passes. 3.1: `go test ./pkg/dustpan -run TestAPIDescriptionGolden
-update-api-description -count=1` passes and changes no file, `make
clients-generate` writes no Git diff, and `make clients-check` passes. The
sweep route is under `/runner/v1`, outside `internal/api/apidesc/openapi.json`
(see "Not applicable"). 4.2 stays unticked: CI runs `make check`.

**Checks of this round.** `go build ./...` passes. `go test -count=1` on
`./pkg/runner/...` and `./internal/api/runnerapi/` passes; `go test -short
-count=1` on `./pkg/dustpan/` passes. `gofmt -l` lists nothing.
`golangci-lint run --allow-serial-runners` on `./pkg/dustpan/... ./pkg/runner/...
./internal/api/runnerapi/... ./internal/store/sqlite/...
./internal/store/postgres/...`: 0 issues. `make subtestcheck` passes. The
PostgreSQL suites skip here; CI runs them.


