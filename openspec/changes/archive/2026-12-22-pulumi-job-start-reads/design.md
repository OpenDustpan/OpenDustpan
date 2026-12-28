# Design

`identity.JobTokenRule` gets `JobOrganization`. It takes no name from the
request. It reads the unit of the job, and it decides the read with the same code
as the start-up read of OpenTofu.

The Pulumi adapter has the route scope `ScopeStartupRead`. On such a route, a
principal with any mark of a job token goes to `serveJobStartup`. The handler of a
person never runs for it. The answer has a type of its own.

## Layers and hostile tests

| Layer | Attack | Test |
| --- | --- | --- |
| The rule of job tokens | An ended job, a starter with no grant, a principal with one mark | `TestJobTokenStartupRead` |
| The adapter | An authorizer that allows everything and names no job | `TestJobTokenReadsItsOrganization` |
| The adapter | A principal with one mark of a job token | `TestPrincipalWithOneJobMarkGetsNoPersonAnswer` |
| The adapter | A new route with the scope of the start-up read | `TestJobStartupAnswerKnowsOnlyItsPaths` |
| The answer header | A grant ID with a line break | `TestJobTokenReadsItsOrganization` |
