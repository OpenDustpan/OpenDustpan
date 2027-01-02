The bug class is "the server expires an order without a currently authorized, attributable principal". The structure that prevents it is a separate `Expirer` with unexported fields in `internal/changeordersvc`: only `NewExpirer` builds it, and the constructor refuses a missing store, namespace list, authorizer, denial log, or invalid service principal. A nil clock uses `time.Now`, and a nil logger discards logs. The expirer holds `identity.Principal` from the closed housekeeping-purpose list; it accepts no instance ID or caller identity. The only write method it calls is `changeorder.Store.ExpireChangeOrder`, which requires a namespace fence and at least one audit entry.

A separate bug class is "a stale list expires a newly written or closed order". The existing domain and store structure prevents it: `Order.Expire` rejects a recent write and a terminal or applying state before the service builds an entry, and each SQL adapter reads and checks the current order in its own write transaction. A race therefore keeps the order and appends no expiry entry. No new compatibility or conversion path is added.

golangci-lint `exhaustruct` checks the audit literals and configuration literals. The existing store conformance suite checks both SQL adapters. Guard-removal tests cover the remaining authorization, namespace, audit, and schedule guards; no suppression or new analyzer is added.

## Expiry run

1. List every namespace. A list error fails the run before any expiry.
2. For each namespace, list nonterminal states in keyset pages of at most 100. The bound of 11 pages covers the domain limit of 1,000 open orders. A list error counts a failed namespace and the run continues with the next namespace.
3. Refuse a listed order whose namespace differs from the filter namespace. This hostile-store guard prevents a fence from one namespace being used for an order of another.
4. Call `Order.Expire(now)`. A recent write or applying state counts as kept and causes no authorization check or write. Another domain error counts as failed.
5. Immediately before the store call, authorize `changeorder:expire` on `identity.NamespaceObject(namespace)` as `housekeeping:changeorder-expiry`. Any error fails closed. Append exactly one `denied` entry under that namespace fence, stop the namespace for the rest of this run, and continue with the next namespace. The entry reason distinguishes a refusal from an undecided check but contains no driver error text.
6. Call `ExpireChangeOrder` with the namespace fence and one success entry. Success counts as expired. `ErrTransition` and `ErrFinished` count as kept because a concurrent write won the race. Another error counts as failed and the run continues.
7. Stop immediately when the run context ends. Per-namespace denials and failures are counted in the JSON result and logged; the next hourly run retries them.

Checking immediately before each order also handles a grant revoked during a run: earlier committed expiries remain valid, the refused order and all later orders in that namespace stay unchanged, and only one denial entry is written for that namespace in that run.

## Audit entries

Both outcomes use action `changeorder:expire`, object `namespace:<name>`, object ID `<change order ID>`, principal kind `service`, and subject `housekeeping:changeorder-expiry`. They never use `@server`, an instance ID, a token ID, a title, a description, or a unit name.

A success entry has kind `change`, outcome `success`, channel `api`, the expiry time, and changes `changeOrder`, `revision`, and `idleDays`. The store appends it in the expiry transaction. A denial entry has outcome `denied`, no changes, and a fixed reason that names the principal and action or says that the server could not decide. The expirer appends it directly through the audit port, without the HTTP denial limiter, so one refusal cannot be hidden by request limiting.

## Durable wiring

`changeordersvc.ReconcileName` is `changeorder.reconcile`; `ReconcileVersion` is 1 and `ReconcileInterval` is one hour. The durable kind has the same name and version and one step named `run`. The step calls the expirer with the server clock, returns the JSON result, and returns an error only when the run itself fails. `pkg/dustpan` omits both schedule and kind when no change-order expirer is configured.

## Layers of the security code

| Layer | Hostile input | Test and removal evidence |
| --- | --- | --- |
| Closed principal and role | wrong subject, person kind, missing purpose, or an action granted to another role | `TestChangeOrderExpiryPrincipalAndAction`, `TestHousekeepingRoles`, and the stored-principal baseline tests; removing the purpose or role makes them fail |
| Namespace grant | revoked grant, another principal's grant, and installation reach both true and false | `TestRevokeOfTheStoredGrantStopsChangeOrderExpiry` on real SQLite; removing the namespace role or grant makes it fail |
| Expirer authorization | refusal and non-denial authorizer error sent directly to the expirer | `TestExpireIdleDeniesNamespace`; skipping the authorizer call makes it fail, and the test reads exactly one `denied` entry |
| Namespace isolation | a broken store returns an order of another namespace | `TestExpireIdleRefusesForeignOrder`; removing the namespace comparison makes it fail |
| Concurrent write | a write or close between list and expiry | existing `changeordertest.RunStore` expiry races on SQLite and PostgreSQL; removing the transactional recheck makes them fail |
| Transactional audit | expiry write with its entry, and failure of the entry/write | existing store conformance plus `TestExpireIdleAudit`; removing the entry makes `changeorder.CheckWrite` and the test fail |
| Denial audit failure | audit append returns an error | `TestExpireIdleReportsDenialAppendFailure`; ignoring the append error makes it fail |
| Durable wiring | no expirer, a configured expirer, and the production principal | `TestChangeOrderReconcileSchedule` and `TestChangeOrderExpiryAPI`; removing the schedule or kind append fails the schedule test, and replacing the principal fails the real-server test |
| End-to-end production path | real server, stored grant, revoke, and reconcile step | `TestChangeOrderExpiryAPI` on SQLite and PostgreSQL in CI |

## Contract

```go
// package internal/changeordersvc

const (
	ReconcileName     = "changeorder.reconcile"
	ReconcileVersion  = 1
	ReconcileInterval = time.Hour
)

type ExpireResult struct {
	Expired int `json:"expired"`
	Kept    int `json:"kept"`
	Denied  int `json:"denied"`
	Failed  int `json:"failed"`
}

type ExpirerConfig struct {
	Store        changeorder.Store
	Namespaces   ExpiryNamespaces
	Entries      ExpiryDenialLog
	Housekeeping identity.Principal
	Authorizer   identity.Authorizer
	Now          func() time.Time // nil means time.Now
	Logger       *slog.Logger     // nil means a discard logger
}

func NewExpirer(cfg ExpirerConfig) (*Expirer, error) // ErrMissingDependency for a missing or invalid dependency
func (s *Expirer) ExpireIdle(ctx context.Context, now time.Time) (ExpireResult, error)
```

`ExpiryNamespaces` has `List(context.Context) ([]namespace.Namespace, error)`. `ExpiryDenialLog` has `Append(context.Context, namespace.Fence, audit.Entry) (audit.Entry, error)`. `ExpireIdle` returns an error when it cannot list namespaces or when `ctx` ends; per-order and per-namespace failures are counts in `ExpireResult`. The existing `changeorder.Store` signature and errors do not change.

The only stored-schema change is one row in the existing `principals` insert in each dialect's `0168_baseline.sql`: ID `prn-housekeeping-changeorder-expiry`, subject and display name `housekeeping:changeorder-expiry`, kind `service`, source `builtin`, and timestamps 0. Roles and grants remain code and runtime writes; no new table, column, index, or numbered migration is added.
