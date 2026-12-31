# Tasks

- [x] 1.1 SECURITY. The server has the list of routes, the gate and the rule. Check: `TestJobRouteGateRefusesAlone`, `TestJobRouteRuleRefusesAlone`, `TestJobTokenRouteOffTheList`.
- [x] 1.2 SECURITY. A test fails for a route with no decision. Check: `TestEachRouteHasAJobTokenDecision`.
- [x] 1.3 SECURITY. A job token reads its own job with no name of a person, and no other job. Check: `TestJobTokenReadsItsOwnJob`, `TestDocumentForTheOwnJobNamesNoPerson`.
- [x] 1.4 The CLIs run with the list. Check: `TestJobTokenRunsOpenTofu`, `TestJobTokenRunsPulumi`.
- [x] 1.5 The guide lists the routes. Check: `TestJobTokenGuideListsTheRoutes`, `make docs-lint`.
