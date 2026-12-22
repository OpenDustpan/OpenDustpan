## 1. Failing tests first

- [x] 1.1 SECURITY. Test the decision with no answer, a fault, a deny and an approval. Check: go test ./pkg/gate -run 'TestDecideOnlyErrors|TestApplyBreakGlass' passes.
- [x] 1.2 SECURITY. Test the use of a pass with and without the mark, next to a deny, a final gate and an answer that is not trusted. Check: go test ./pkg/gate -run TestBreakGlassPassesUnansweredGates passes.

## 2. Build

- [x] 2.1 Keep the mark in both store dialects. Check: the conformance suite of the pass port passes on each dialect.
- [x] 2.2 Set the mark at the issue from the record. Check: go test ./internal/gatepasssvc -run TestIssueForUnansweredGates passes.
- [x] 2.3 Name the unanswered gates in the record, the warnings and the audit entries.

## 3. Definition of done

- [x] 3.1 Update the API description, the clients and the guides.
- [x] 3.2 SECURITY. Each guard has a removal test.
