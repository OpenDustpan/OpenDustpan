# Authorize a provider publish in the service

`Service.Publish` calls `authorizeProviderPublish` after it reads the namespace and before it reads or removes a staged file. The function has the shape of `authorizePluginPublish`: a denial returns an error that wraps `identity.ErrDenied`, an authorizer failure returns `registry.ErrAuthorizeFailed` and logs the cause only. Each refusal writes one entry in the installation scope through the shared denial limiter. The entry names the subject, the action, the namespace and the provider.

The route check stays. The service check costs one more read of the reach setting for each publish, so the round-trip budget of "registry publish" grows by that read.

The route writes the entry of a malformed body through the refusal recorder of the plugin route, with its own fixed reason.

## ADR check

No ADR is touched.
