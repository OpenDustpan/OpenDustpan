package tokenwarnsvc_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/tokenwarnsvc"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

const day = 24 * time.Hour

var errRead = errors.New("private-canary")

type source struct {
	notify.Outbox

	listed, current accesstoken.Token
	owner           principal.Principal
	now             time.Time
	rows            []notify.Notification
	fail            string
	gets, reads     int
	lists, authz    int
	// allow is the number of authorizer calls that the fixture allows. A
	// negative value allows each call.
	allow   int
	authErr error
	entries []audit.Entry
	// home is the namespace of the service principal, and homeErr the error of
	// its read. asked is the name of the last read.
	home    namespace.Namespace
	homeErr error
	asked   namespace.Name
	// twice lists the token two times.
	twice bool
	// once makes fail and homeErr end after the first token.
	once bool
	logs *bytes.Buffer
}

const subject = "housekeeping:token-sweep"

func (f *source) Authorize(_ context.Context, p identity.Principal, action identity.Action, obj identity.Object) error {
	f.authz++
	if p.Subject != subject || action != identity.ActionServerManageTokenPolicy || obj != identity.ServerObject() {
		return identity.ErrDenied
	}

	if f.allow >= 0 && f.authz > f.allow {
		return f.authErr
	}

	return nil
}

func (*source) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	var none identity.Scope

	return none, identity.ErrDenied
}

func (f *source) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	if f.fail == "audit" {
		return audit.Entry{}, errRead
	}

	if f.fail == "maintenance" {
		return audit.Entry{}, maintenance.ErrInMaintenance
	}

	f.entries = append(f.entries, e)

	return e, nil
}

func fixture() *source {
	var f source
	f.now = time.Date(2026, 8, 1, 5, 0, 0, 0, time.UTC)
	f.owner.ID, f.owner.Kind, f.owner.Subject = "prn-owner", principal.KindPerson, "subject-canary"
	f.current.ID, f.current.PrincipalID, f.current.Name = "tok-test", f.owner.ID, "build"
	f.current.CreatedAt, f.current.ExpiresAt = f.now.Add(-day), f.now.Add(13*day)
	f.current.Kind, f.current.CreatedBy = accesstoken.KindPersonal, "maker-canary"
	f.listed = f.current
	f.logs = new(bytes.Buffer)
	f.allow, f.authErr = -1, identity.ErrDenied

	return &f
}

func (f *source) List(_ context.Context, req accesstoken.PageRequest) (accesstoken.Page, error) {
	f.lists++
	if f.fail == "list" || req.Filter != accesstoken.FilterExpiring || req.PrincipalID != "" || req.Limit <= 0 {
		return accesstoken.Page{}, errRead
	}

	if f.fail == "cursor" {
		if f.lists > 5 {
			return accesstoken.Page{}, errRead
		}

		return accesstoken.Page{Items: nil, Total: 1, NextCursor: "next"}, nil
	}

	if req.Cursor == "" {
		return accesstoken.Page{Items: nil, Total: 1, NextCursor: "next"}, nil
	}

	items := []accesstoken.Token{f.listed}
	if f.twice {
		items = append(items, f.listed)
	}

	return accesstoken.Page{Items: items, Total: int64(len(items)), NextCursor: ""}, nil
}

func (f *source) Get(_ context.Context, id string) (accesstoken.Token, error) {
	if f.once && f.gets == 1 {
		f.fail, f.homeErr = "", nil
	}

	f.gets++
	if f.fail == "removed" {
		return f.current, accesstoken.ErrNotFound
	}

	if f.fail == "get" || id != f.listed.ID {
		return accesstoken.Token{}, errRead
	}

	return f.current, nil
}

func (f *source) GetPrincipal(_ context.Context, id string) (principal.Principal, error) {
	f.reads++
	if f.fail == "owner" || id != f.current.PrincipalID {
		return principal.Principal{}, errRead
	}

	if f.fail == "deleted" {
		return f.owner, principal.ErrNotFound
	}

	if f.fail == "expires" {
		f.now = f.current.ExpiresAt
	}

	return f.owner, nil
}

func (f *source) WritableHere(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	f.asked = name

	return f.home, f.homeErr
}

func (f *source) Append(_ context.Context, fence namespace.Fence, ns []notify.Notification) error {
	var want namespace.Fence
	if len(ns) == 1 && !ns[0].Scope.IsServer() {
		want = f.home.Fence()
	}

	if f.fail == "maintenance" {
		return maintenance.ErrInMaintenance
	}

	if f.fail == "append" || fence != want || len(ns) != 1 {
		return errRead
	}

	for i := range f.rows {
		if f.rows[i].DedupeKey == ns[0].DedupeKey {
			return nil
		}
	}

	f.rows = append(f.rows, ns[0])

	return nil
}

func (f *source) Notification(_ context.Context, scope notify.Scope, id string) (notify.Notification, error) {
	if f.fail == "count" {
		return notify.Notification{}, errRead
	}

	for i := range f.rows {
		if f.rows[i].ID == id && f.rows[i].Scope == scope {
			row := f.rows[i]
			switch f.fail {
			case "row ID":
				row.ID = "ntf-other"
			case "row scope":
				row.Scope = notify.NewNamespaceScope("ns-other", "other")
			case "row key":
				row.DedupeKey = "other"
			default:
				// Return the stored row unchanged.
			}

			return row, nil
		}
	}

	return notify.Notification{}, notify.ErrNotFound
}

func (f *source) service(t *testing.T) *tokenwarnsvc.Service {
	t.Helper()

	s, err := tokenwarnsvc.New(f.config())
	if err != nil {
		t.Fatal(err)
	}

	return s
}

func (f *source) config() tokenwarnsvc.Config {
	purpose, _ := principal.HousekeepingPurposeNamed("token-sweep")

	return tokenwarnsvc.Config{
		Tokens: f, Owners: f, Namespaces: f, Outbox: f, Logger: slog.New(slog.NewTextHandler(f.logs, nil)),
		Principal: principal.Housekeeping(purpose), Authorizer: f, Audit: f,
		Now: func() time.Time { return f.now },
	}
}

func TestTokenWarningNeedsDependencies(t *testing.T) {
	t.Parallel()

	for _, change := range []func(*tokenwarnsvc.Config){
		func(c *tokenwarnsvc.Config) { c.Namespaces = nil },
		func(c *tokenwarnsvc.Config) { c.Authorizer = nil },
		func(c *tokenwarnsvc.Config) { c.Audit = nil },
		func(c *tokenwarnsvc.Config) {
			var none identity.Principal
			c.Principal = none
		},
		func(c *tokenwarnsvc.Config) { c.Owners = nil },
		func(c *tokenwarnsvc.Config) { c.Tokens = nil },
		func(c *tokenwarnsvc.Config) { c.Now = nil },
		func(c *tokenwarnsvc.Config) { c.Logger = nil },
		// An outbox that cannot read a row back is not enough.
		func(c *tokenwarnsvc.Config) { c.Outbox = struct{ notify.Outbox }{Outbox: c.Outbox} },
	} {
		cfg := fixture().config()
		change(&cfg)
		if s, err := tokenwarnsvc.New(cfg); err == nil || s != nil {
			t.Fatal("service made without a dependency")
		}
	}
}

func TestTokenWarningsDenied(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		allow   int
		authErr error
		reason  string
	}{
		{"denied before the scan", 0, identity.ErrDenied, "denied: " + subject + " may not "},
		{"undecided before the scan", 0, errRead, "denied: the authorizer could not decide for " + subject},
		{"denied at the outbox write", 1, identity.ErrDenied, "denied: " + subject + " may not "},
		{"undecided at the outbox write", 1, errRead, "denied: the authorizer could not decide for " + subject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := fixture()
			f.allow, f.authErr = tc.allow, tc.authErr
			count, err := f.service(t).Run(t.Context())
			if count != 0 || len(f.rows) != 0 {
				t.Fatalf("Run = %d, want no warning", count)
			}

			if tc.allow == 0 && (f.lists != 0 || f.gets != 0 || f.reads != 0) {
				t.Fatal("a denied run read tokens or owners")
			}

			checkDenied(t, f, err, tc.reason)
		})
	}
}

func checkDenied(t *testing.T, f *source, err error, reason string) {
	t.Helper()

	if !errors.Is(err, identity.ErrDenied) || strings.Contains(err.Error(), errRead.Error()) {
		t.Fatalf("Run error = %v, want a denial without the authorizer error text", err)
	}

	if len(f.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(f.entries))
	}

	e := f.entries[0]
	if e.Outcome != audit.OutcomeDenied || e.Subject != subject || e.Namespace != audit.ServerScope ||
		e.Action != tokenwarnsvc.AuditAction || e.Object != tokenwarnsvc.AuditObject ||
		e.PrincipalKind != audit.PrincipalKindService ||
		!strings.HasPrefix(e.Reason, reason) {
		t.Fatalf("audit entry = %+v", e)
	}
}

func TestTokenWarningsDeniedAuditFails(t *testing.T) {
	t.Parallel()

	f := fixture()
	f.allow, f.fail = 0, "audit"
	_, err := f.service(t).Run(t.Context())
	if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, tokenwarnsvc.ErrAudit) || f.lists != 0 ||
		len(f.rows) != 0 {
		t.Fatal("a denied run with a failed audit did not fail closed")
	}
}

// TestTokenWarningsMaintenance proves that a write that the maintenance mode
// refuses keeps its cause, so that the runner waits and counts no failure.
func TestTokenWarningsMaintenance(t *testing.T) {
	t.Parallel()

	for name, allow := range map[string]int{"warning": -1, "entry of a denied run": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := fixture()
			f.allow, f.authErr, f.fail = allow, identity.ErrDenied, "maintenance"

			_, err := f.service(t).Run(t.Context())
			if !errors.Is(err, maintenance.ErrInMaintenance) || errors.Is(err, tokenwarnsvc.ErrAudit) != (allow == 0) {
				t.Fatalf("Run error = %v, want ErrInMaintenance, and ErrAudit for the entry of a denied run", err)
			}
		})
	}
}

// TestTokenWarningsStopAtARepeatedCursor proves that a store that answers its
// own cursor again cannot keep the run in a loop.
func TestTokenWarningsStopAtARepeatedCursor(t *testing.T) {
	t.Parallel()

	f := fixture()
	f.fail = "cursor"

	if _, err := f.service(t).Run(t.Context()); err == nil || f.lists != 2 {
		t.Fatalf("Run error = %v after %d pages, want an error after 2", err, f.lists)
	}
}

// TestTokenWarningNameIsHostile sends names that a restored row can hold. The
// stored name must show no hidden character, and never a secret prefix.
func TestTokenWarningNameIsHostile(t *testing.T) {
	t.Parallel()

	split := accesstoken.SecretPrefix[:2] + "\u200b" + accesstoken.SecretPrefix[2:]

	for name, tc := range map[string]struct{ in, want string }{
		"line breaks":         {"a\r\nb", "ab"},
		"NUL, ESC and DEL":    {"a\x00\x1b\x7fb", "ab"},
		"C1 control":          {"a\u0085b", "ab"},
		"direction override":  {"a\u202eb", "ab"},
		"isolate":             {"a\u2066b", "ab"},
		"zero width":          {"a\u200b\u200d\ufeffb", "ab"},
		"line separator":      {"a\u2028\u2029b", "ab"},
		"invalid UTF-8":       {"a\xffb", ""},
		"secret prefix":       {"x " + accesstoken.SecretPrefix + "canary", ""},
		"split secret prefix": {"x " + split + "canary", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := fixture()
			f.current.Name = tc.in
			f.listed = f.current

			if count, err := f.service(t).Run(t.Context()); count != 1 || err != nil {
				t.Fatalf("Run = %d, %v, want one warning", count, err)
			}

			if got := f.rows[0].Attributes["token.name"]; got != tc.want {
				t.Fatalf("stored name = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTokenWarningsAllowedWriteNoAuditEntry(t *testing.T) {
	t.Parallel()

	f := fixture()
	count, err := f.service(t).Run(t.Context())
	if err != nil || count != 1 || len(f.entries) != 0 || f.authz != 2 {
		t.Fatalf("Run = %d, %v, authorizer calls %d, want one warning after two checks", count, err, f.authz)
	}
}

func TestTokenWarningsDue(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		left  time.Duration
		level string
	}{
		{20 * day, ""},
		{14*day + time.Millisecond, ""},
		{14 * day, "soon"},
		{13 * day, "soon"},
		{3*day + time.Millisecond, "soon"},
		{3 * day, "imminent"},
		{2 * day, "imminent"},
		{time.Millisecond, "imminent"},
		{0, ""},
		{-time.Millisecond, ""},
	} {
		t.Run(tc.left.String(), func(t *testing.T) {
			t.Parallel()

			checkDue(t, tc.left, tc.level)
		})
	}
}

func checkDue(t *testing.T, left time.Duration, level string) {
	t.Helper()
	f := fixture()
	f.current.ExpiresAt = f.now.Add(left)
	f.listed = f.current
	count, err := f.service(t).Run(t.Context())
	if err != nil || count != len(f.rows) {
		t.Fatal("wrong count or error")
	}

	if level == "" {
		if count != 0 || f.gets != 0 || f.reads != 0 {
			t.Fatal("read or appended for a token outside the warning period")
		}

		return
	}

	if count != 1 || f.rows[0].Attributes["level"] != level {
		t.Fatal("wrong level")
	}

	if (level == "imminent") != (f.rows[0].Severity == notify.SeverityCritical) {
		t.Fatal("wrong severity")
	}
}

func TestTokenWarningsRefused(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(*source)
		reads  int
	}{
		{"kind changed", func(f *source) { f.current.Kind = accesstoken.KindService }, 0},
		{"jwt", func(f *source) { f.current.Kind = accesstoken.KindJWTExchange }, 0},
		{"mtls", func(f *source) { f.current.Kind = accesstoken.KindMTLSExchange }, 0},
		{"removed", func(f *source) { f.fail = "removed" }, 0},
		{"revoked", func(f *source) { f.current.RevokedAt = f.now }, 0},
		{"disabled", func(f *source) { f.current.DisabledAt = f.now }, 0},
		{"rotated", func(f *source) { f.current.ReplacedBy = "tok-next" }, 0},
		{"token ID", func(f *source) { f.current.ID = "tok-other" }, 0},
		{"owner changed", func(f *source) { f.current.PrincipalID = "prn-other" }, 0},
		{"expiry changed", func(f *source) { f.current.ExpiresAt = f.now.Add(day) }, 0},
		{"unknown kind", func(f *source) { f.current.Kind = "unknown" }, 0},
		{"expiry during owner read", func(f *source) { f.fail = "expires" }, 1},
		{"owner disabled", func(f *source) { f.owner.DisabledAt = f.now }, 1},
		{"deleted", func(f *source) { f.fail = "deleted" }, 1},
		{"wrong owner", func(f *source) { f.owner.ID = "prn-other" }, 1},
		{"wrong kind", func(f *source) { f.owner.Kind = principal.KindService }, 1},
		{"wrong namespace", func(f *source) { f.owner.Namespace = "other" }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := fixture()
			tc.change(f)
			count, err := f.service(t).Run(t.Context())
			if count != 0 || err != nil || len(f.rows) != 0 || f.reads != tc.reads {
				t.Fatal("unexpected lookup, error or notification")
			}

			if f.gets != 1 {
				t.Fatal("missing check of the current token")
			}
		})
	}
}

func TestTokenWarningsAreDeduped(t *testing.T) {
	t.Parallel()

	f := fixture()
	a, b := f.service(t), f.service(t)
	run := func(s *tokenwarnsvc.Service, want int) {
		t.Helper()
		if got, err := s.Run(t.Context()); err != nil || got != want {
			t.Fatalf("Run = %d, want %d", got, want)
		}
	}
	run(a, 1)
	run(a, 0)
	run(b, 0)
	f.now = f.now.Add(10 * day)
	run(b, 1)
	f.current.ExpiresAt = f.current.ExpiresAt.Add(time.Hour)
	f.listed = f.current
	run(a, 1)
	f.current.ReplacedBy = "tok-next"
	f.listed = f.current
	run(b, 0)
}

func TestTokenWarningHoldsNoSecret(t *testing.T) {
	t.Parallel()

	f := fixture()
	f.current.Name = "team " + accesstoken.SecretPrefix + "private-canary"
	f.listed = f.current
	count, err := f.service(t).Run(t.Context())
	if count != 1 || err != nil || f.rows[0].Attributes["token.name"] != "" {
		t.Fatal("a secret prefix crossed the outbox boundary")
	}
}

func TestTokenWarningFields(t *testing.T) {
	t.Parallel()

	f := fixture()
	f.current.Name = "\r\n" + strings.Repeat("x", 1000)
	f.listed = f.current
	if count, err := f.service(t).Run(t.Context()); count != 1 || err != nil {
		t.Fatal("missing warning")
	}

	n := f.rows[0]
	want := map[string]string{
		"token.id": f.current.ID, "token.name": strings.Repeat("x", notify.MaxAttributeLen),
		"token.expires-at": f.current.ExpiresAt.Format(time.RFC3339), "level": "soon",
	}
	recipient := notify.Recipient{Principal: f.owner.ID, Group: "", Admins: false}
	if n.Validate() != nil || !maps.Equal(n.Attributes, want) ||
		!slices.Equal(n.Recipients, []notify.Recipient{recipient}) {
		t.Fatal("wrong attributes or recipients")
	}

	checkMetadata(t, &n, f)
}

func checkMetadata(t *testing.T, n *notify.Notification, f *source) {
	t.Helper()

	if n.Type != notify.TokenExpiryWarning || n.Scope != notify.ServerScope() || n.Subject != history.ServerSubject {
		t.Fatal("wrong warning type, scope or subject")
	}

	if strings.Contains(n.ID, "canary") || !strings.HasPrefix(n.ID, notify.IDPrefix) {
		t.Fatal("unexpected notification ID")
	}

	checkEnvelope(t, n, f)
}

func checkEnvelope(t *testing.T, n *notify.Notification, f *source) {
	t.Helper()
	key := "tok-test:soon:" + strconv.FormatInt(f.current.ExpiresAt.UnixMilli(), 10)
	if n.Object != notify.NotificationsObject(n.Scope) || n.ObjectID != "" || n.Agent != "" || len(n.Links) != 0 ||
		n.Summary != "A personal access token expires soon." || n.Severity != notify.SeverityWarning ||
		n.At != f.now || n.Sequence != 0 || n.DedupeKey != key {
		t.Fatal("unexpected notification metadata")
	}
}

func TestTokenWarningsOutboxError(t *testing.T) {
	t.Parallel()

	for _, op := range []string{"list", "get", "owner", "append"} {
		f := fixture()
		f.fail = op
		count, err := f.service(t).Run(t.Context())
		if err == nil || err.Error() != "token warnings: "+op+" failed" || count != 0 || len(f.rows) != 0 {
			t.Fatalf("unexpected result for %s", op)
		}
	}
}

func TestTokenWarningCountFailure(t *testing.T) {
	t.Parallel()

	for _, failure := range []string{"count", "row ID", "row scope", "row key"} {
		checkCountFailure(t, failure)
	}
}

func checkCountFailure(t *testing.T, failure string) {
	t.Helper()

	f := fixture()
	f.fail = failure
	s := f.service(t)
	count, err := s.Run(t.Context())
	if err == nil || err.Error() != "token warnings: count failed" || count != 0 || len(f.rows) != 1 {
		t.Fatal("expected a count failure after commit")
	}

	f.fail = ""
	if added, retryErr := s.Run(t.Context()); added != 0 || retryErr != nil || len(f.rows) != 1 {
		t.Fatal("a retry after a count failure duplicated the warning")
	}
}

func TestTokenWarningBeforeLookup(t *testing.T) {
	t.Parallel()

	for _, change := range []func(*accesstoken.Token){
		func(tok *accesstoken.Token) { tok.ID = "bad" },
		func(tok *accesstoken.Token) { tok.PrincipalID = "bad" },
		func(tok *accesstoken.Token) { tok.ID = "tok-" + accesstoken.SecretPrefix + "canary" },
		func(tok *accesstoken.Token) { tok.PrincipalID = "prn-" + accesstoken.SecretPrefix + "canary" },
		func(tok *accesstoken.Token) { tok.Kind = accesstoken.KindJWTExchange },
		func(tok *accesstoken.Token) { tok.ReplacedBy = "tok-other" },
		func(tok *accesstoken.Token) { tok.RevokedAt = tok.CreatedAt },
		func(tok *accesstoken.Token) { tok.DisabledAt = tok.CreatedAt },
	} {
		f := fixture()
		change(&f.listed)
		count, err := f.service(t).Run(t.Context())
		if err != nil || count != 0 || f.gets != 0 || f.reads != 0 || len(f.rows) != 0 {
			t.Fatal("read or appended for an ineligible token")
		}
	}
}
