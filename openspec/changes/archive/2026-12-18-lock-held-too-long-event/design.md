## Context

The inventory projection shows each locked unit with its tool lock (`Entry.Lock`: holder, operation, since) and the manual lock that covers it (`Entry.ManualLock`: kind, object, holder, reason, since). Both SQL adapters fill both fields. The notification outbox keeps one notification for each scope and dedupe key. So the check needs no new table and no new store method.

## Decisions

1. **One check, tool-neutral.** `internal/lockwatchsvc.Service.CheckAll` lists the namespaces, reads the limit of each one, pages the locked units of the namespace with `inventory.UnitQuery{States: [locked], RestrictStates: true}`, and appends the notifications of the namespace in one `Outbox.Append` with the fence of the namespace. It never reads a tool model.
2. **One notification for each lock, by structure.** The dedupe key is `lock.held-too-long/tool/<unit ID>/<since in Unix ms>` for a tool lock and `lock.held-too-long/manual/<kind>/<object>/<since in Unix ms>` for a manual lock. The outbox skips a second notification with the same key, whatever the number of runs or instances. A lock that is taken again has a new `since`, so a new key. A manual lock on a collection or a namespace gives one key, whatever the number of units it covers. No added check is needed for these rules: the key makes a second row impossible.
3. **The limit is a setting, read at each run.** `lock.heldTooLongLimit`, level namespace, kind string (a Go duration), default `1h0m0s`, database layer, `ApplyLive`. `ParseLimit` refuses a value with spaces, a value that is not a duration, and a value outside 1 minute to 720 hours. The settings resource runs it as the declaration check, and the check of the locks runs it again on the effective value at use.
4. **A lock is held too long when its age is more than the limit.** A lock at exactly the limit is not.
5. **Fail closed.** A limit that does not parse, a read failure and a row that fails a check send nothing for that row or namespace. `CheckAll` returns the joined errors, so the durable runner counts a failed run, and the other namespaces still run. A namespace fence that moved (`namespace.ErrFenced`) is no failure: the next run looks again.
6. **The object of the notification.** A tool lock names the unit (`identity.UnitObject`, object ID = unit ID). A manual lock names its object: the unit, the collection (`<namespace>/<collection>`) or the namespace (object ID = namespace ID). A person who can read the object can read the notification. The inventory row of a collection lock carries no collection ID, so the object ID of a collection lock is empty; the dedupe key holds the time of the lock, so a collection that is removed and made again with the same name and a new lock gets a new key.
7. **Defense in depth on the namespace.** The inventory query names the namespace, and the store filters by it. The check refuses a row of another namespace and a manual lock object of another namespace again, so a store with a broken filter never puts a notification of one namespace in the scope of another. Each guard has a removal test.

## Contract

```go
package lockwatchsvc

const SettingLimit = "lock.heldTooLongLimit"
const DefaultLimit = time.Hour
const MinLimit = time.Minute
const MaxLimit = 30 * 24 * time.Hour
const ScheduleName = "lock-held-too-long"
const Kind durable.Kind = ScheduleName
const Version = 1
const Interval = time.Minute

var ErrConfig error // New: a required dependency is nil
var ErrLimit error  // ParseLimit and the check: a limit that is not a duration in the bounds

func ParseLimit(value string) (time.Duration, error)
func SettingDeclarations() []setting.Declaration

type Namespaces interface { ListNamespaces(ctx context.Context) ([]namespace.Namespace, error) }
type Settings interface { Effective(ctx context.Context, scope setting.Scope, key string) (setting.Item, error) }
type Outbox interface { Append(ctx context.Context, fence namespace.Fence, ns []notify.Notification) error }

type Config struct {
	Namespaces Namespaces
	Units      inventory.UnitQuerier
	Settings   Settings
	Outbox     Outbox
	Now        func() time.Time
	Log        *slog.Logger
}

func New(cfg Config) (*Service, error)
func (s *Service) CheckAll(ctx context.Context) error
func (s *Service) Check(ctx context.Context, ns *namespace.Namespace) error
```

```go
package notify

const LockHeldTooLong Type = "lock.held-too-long" // replaces LockHeldLong "lock.held-long"
```

The notification: type `lock.held-too-long`, severity `warning`, subject `@server`, recipients the administrators of the namespace. Attributes: `lock` (`tool` or `manual`), `unit` and `operation` (tool lock), `kind`, `object` and `reason` (manual lock), `holder`, `since` (RFC 3339), `age` (Go duration, whole seconds), `limit` (Go duration).

The settings route is on main: `GET` and `PATCH /api/dustpan/v1/namespaces/{namespace}/settings`, actions `namespace:read-settings` and `namespace:manage-settings`. A refused value answers `400 settings.value-invalid`.

No stored schema changes.
