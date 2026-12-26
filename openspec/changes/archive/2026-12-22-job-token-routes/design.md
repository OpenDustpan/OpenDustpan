# Design

## The list

`jobTokenRoutes` in `pkg/dustpan` returns the ServeMux patterns. The server puts them
into a ServeMux and matches each request against it. So the list reads a method, a path
and an escaped slash as the routers of the server do. An empty list opens no route.

An entry gives no right. The list of actions of the phase, the unit of the job and the
grants of the starter decide each request after the list.

## Two layers

1. The gate runs after the server knows the caller and before any handler. It refuses a
   principal with any mark of a job token on a route off the list. It also covers a
   handler that checks no action. It writes the audit entry and the answer.
2. The rule of the routes is around the rule of job tokens. The server marks the context
   of a request on a listed route. The rule refuses each decision for a job token in a
   context with no mark. It covers a credential that the gate does not read, and it fails
   closed for a call outside a request.

## The audit entry

The entry has the action `caller:use-route` and the unit of the job as its object, so it
is in the log of that namespace. The reason names the pattern of the route. It never holds
the path, because a path can hold a secret. The limiter key holds a hash of the pattern, so the
refusals on one route do not hide those on another one.

## The own job

The route wrapper of the jobs API compares the job in the path with the job of the token
before any lookup. The handler compares the job that the lookup found. The wrapper asks
`job:read` on the unit, and it does not ask `namespace:read`, which no job token has.

The function that makes the document for a job names each field that it keeps. A new field
is not in the document until a change decides about it, because the linter refuses a literal
with a missing field.

## Decisions about the routes

A route needs no entry in the test when one of its actions is not on the list of a job
token: that action is the decision. Each other route is on the list, or the test has the
reason for its refusal.

## Layers and hostile tests

| Layer | Attack | Test |
| --- | --- | --- |
| The list | A new route with no decision, or a pattern of the list that matches a refused route | `TestEachRouteHasAJobTokenDecision` |
| The gate alone | A handler that checks nothing, one mark of a job token, another method, an escaped slash | `TestJobRouteGateRefusesAlone` |
| The rule alone | A request that the gate let pass | `TestJobRouteRuleRefusesAlone` |
| The complete server | A read that a person with the same rights can make, a path with a secret | `TestJobTokenRouteOffTheList` |
| The guards behind the list | Each write that the server refused before | The tests that use `setupJobTokenGuards` |
| The own job | Another job of the same unit, an unknown job | `TestJobTokenReadsItsOwnJob` |
| The document | Each field that can hold a name | `TestDocumentForTheOwnJobNamesNoPerson` |
| The real CLIs | A route that a CLI needs and the list does not have | `TestJobTokenRunsOpenTofu`, `TestJobTokenRunsPulumi` |
