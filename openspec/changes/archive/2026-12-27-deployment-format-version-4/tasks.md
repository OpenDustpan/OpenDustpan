## 1. Server

- [x] 1.1 Return the features of the envelope from the shape check, with the bounds, in `pkg/stack/deployment_shape.go`, and store them in `pkg/stack/updates.go`, `pkg/stack/delta.go` and `pkg/stack/journal_build.go`. Check: `TestDeploymentShapeReturnsTheFeaturesOfAnEnvelope`.
- [x] 1.2 Answer the features in the two exports, in `internal/api/pulumi/updates.go`. Check: `TestExportNamesTheFeaturesOfAFullSave`, `TestExportNamesTheFeaturesOfAnEnvelope` and `TestImportKeepsTheFeatures`.
- [x] 1.3 Advertise version 4 in `internal/api/pulumi/pulumi.go`. Check: `TestCapabilitiesNameTheSchemaVersion`.
- [x] 1.4 Refuse a list over a bound for each save and for an import. Check: `TestSavesRefuseFeaturesOverALimit`.

## 2. User path

- [x] 2.1 Add the e2e step `TestPulumiFeaturesOfAStack` in `e2e/pulumi_features_test.go`. Check: `go test -tags e2e -run TestPulumiFeaturesOfAStack ./e2e/` passes with `E2E_SERVER=binary` and without it.
- [x] 2.2 Describe the features and the CLI version in `docs/guides/state-versions.md`, with a release note. Check: `make docs-lint` passes.
- [x] 2.3 Usability check: the refusal of the CLI names the feature, and `pulumi up` says to update the CLI. `pulumi destroy` of v3.200.0 names the feature only. The guide gives both texts. Check: the e2e step reads both.

## 3. Comparison with the CLI

- [x] 3.1 Compare the version and the features of a replay with the export of the CLI, in `pkg/stack/replayertest`, and record the cases of the three releases again. Check: `TestReplayerConformance`, `TestCorpusSequenceOrder` and `TestNormalize`.
