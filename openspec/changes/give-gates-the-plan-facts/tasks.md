# Tasks

## 1. The producer

- [x] 1.1 Add `RunProducer` to the NEW file `pkg/gate/gatetest/run_producer.go`. Check: `TestProducerConformance`.
- [x] 1.2 Add the NEW package `internal/planfacts`. Each guard has a hostile case in `TestProduceUnknownPlan`, `TestProduceUnknownKind` or `TestProduceToolWithNoReader`, and the case fails when the guard is removed. A plan that is not known gives no refusal of its own, so it has no denial entry: the reconcile writes the entry of the decision. Check: `go test ./internal/planfacts`.
- [x] 1.3 Wire it in the NEW file `pkg/dustpan/gateproducers.go`. Check: `TestGateProducersReadThePlans` and `TestGateServiceHasTheProducers`.
- [x] 1.4 Describe the facts in `docs/reference/gate-config-api.md`, the safe condition first. Check: `make docs-lint`.

## 2. The visible unknown

- [x] 2.1 The decision and the record name each gate that read a group that is not available and did not match. The job answer shows it to a caller who may read the gates. Check: `TestChangePlannedNamesTheGateThatCouldNotCheck`, `TestGetJobNamesTheGatesOfTheDecision` and `TestGetJobHidesTheGates`.
- [x] 2.2 The answer of a save warns about a `deny` or an approval gate that cannot match while a group is not available. Check: `TestNeededGroups`, `TestGatePutWarnsAboutFactsThatTheGateNeeds` and the step `gateRoutesWarnings` of `TestGateRoutes`.

## 3. The proof with the real tools

- [ ] 3.1 An e2e step runs a real `tofu destroy` plan through the launcher, and a gate on `context.plan.destroy` ends the job. It needs the facts of the group `change`. Check: the step fails when the server has no producer.
- [ ] 3.2 Usability check from the docs page alone.
