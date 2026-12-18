## 1. Authorize and audit

- [x] 1.1 Authorize the registry publish action in `Service.Publish` before a staged file is read or removed, and write the denied or failure entry in the installation scope. Test: `TestPublish_AuthorizesAtService`, `TestPublish_AuthorizerFailureRefuses`, `TestPublish_DeniedWritesAuditEntry`.
- [x] 1.2 Write a denied entry with a fixed reason for a provider publish body that is not valid. Test: `TestProviderPublish_MalformedBodyWritesEntry`.
- [x] 1.3 Count the second read of the reach setting in the round-trip budget of "registry publish".
