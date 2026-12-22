package tokenwarnsvc_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/tokenwarnsvc"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

var errHomeRead = errors.New("private-canary of the namespace store")

// serviceFixture is fixture with a token of a service principal of shop.
func serviceFixture() *source {
	f := fixture()
	f.owner.Kind, f.owner.Namespace, f.owner.Subject = principal.KindService, "shop", "svc:shop/deploy"
	f.current.Kind, f.current.CreatedAt = accesstoken.KindService, f.now.Add(-30*day)
	f.listed = f.current
	f.home.ID, f.home.Name, f.home.FailoverVersion = "ns-shop-1", "shop", 4

	return f
}

// TestServiceTokenWarning proves that a token of a service principal gives one
// warning in the scope of its namespace, under the fence of the namespace, and
// none in the scope of the server.
func TestServiceTokenWarning(t *testing.T) {
	t.Parallel()

	f := serviceFixture()
	s := f.service(t)

	for _, want := range []int{1, 0} {
		if count, err := s.Run(t.Context()); count != want || err != nil {
			t.Fatalf("Run = %d, %v, want %d", count, err, want)
		}
	}

	n := f.rows[0]
	if n.Validate() != nil || n.Type != notify.ServiceTokenExpiryWarning || f.asked != "shop" ||
		n.Scope != notify.NewNamespaceScope("ns-shop-1", "shop") || n.Object != "shop" || n.ObjectID != "ns-shop-1" ||
		n.Severity != notify.SeverityWarning || len(n.Recipients) != 0 {
		t.Fatalf("warning = %+v, want one of the namespace shop with no personal recipient", n)
	}

	checkServiceAttributes(t, n)
}

// checkServiceAttributes checks that n names the token, its expiry and its
// service principal, and nothing else.
func checkServiceAttributes(t *testing.T, n notify.Notification) {
	t.Helper()

	got := make([]string, 0, len(n.Attributes))
	for name, value := range n.Attributes {
		got = append(got, name+"="+value)
	}

	slices.Sort(got)

	want := []string{
		"level=soon", "principal.id=prn-owner", "principal.subject=svc:shop/deploy",
		"token.expires-at=2026-08-14T05:00:00Z", "token.id=tok-test", "token.name=build",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("attributes = %v, want %v", got, want)
	}
}

// TestServiceTokenWarningRefused sends each state that gives no warning.
func TestServiceTokenWarningRefused(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*source){
		"a principal of the installation": func(f *source) { f.owner.Namespace = "" },
		"a person with a service token":   func(f *source) { f.owner.Kind = principal.KindPerson },
		"a disabled principal":            func(f *source) { f.owner.DisabledAt = f.now },
		"a deleted principal":             func(f *source) { f.fail = "deleted" },
		"a deleted namespace":             func(f *source) { f.homeErr = namespace.ErrNotFound },
		"another primary installation":    func(f *source) { f.homeErr = namespace.ErrNotHome },
		"a rotated token":                 func(f *source) { f.current.ReplacedBy = "tok-next" },
		"a revoked token":                 func(f *source) { f.current.RevokedAt = f.now },
		"a personal token of a service principal": func(f *source) {
			f.current.Kind = accesstoken.KindPersonal
			f.listed = f.current
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := serviceFixture()
			change(f)

			if count, err := f.service(t).Run(t.Context()); count != 0 || err != nil || len(f.rows) != 0 {
				t.Fatalf("Run = %d, %v with %d rows, want none", count, err, len(f.rows))
			}
		})
	}
}

// TestServiceTokenWarningFailure proves that a namespace that takes no warning
// fails the run with a fixed text, and does not stop the warning of the next
// token.
func TestServiceTokenWarningFailure(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*source){
		"the read of the namespace": func(f *source) { f.homeErr = errHomeRead },
		"another namespace":         func(f *source) { f.home.Name = "other" },
		"a namespace with no ID":    func(f *source) { f.home.ID = "" },
		"the append":                func(f *source) { f.fail = "append" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := serviceFixture()
			change(f)
			f.twice = true

			count, err := f.service(t).Run(t.Context())
			if count != 0 || err == nil || err.Error() != "token warnings: namespace failed" {
				t.Fatalf("Run = %d, %v, want the fixed error", count, err)
			}

			if f.reads != 2 {
				t.Fatalf("the run read %d owners, want both", f.reads)
			}

			if logs := f.logs.String(); !strings.Contains(logs, "namespace=shop") || strings.Contains(logs, "canary") {
				t.Fatalf("logs = %s, want the namespace and no error text", logs)
			}
		})
	}
}

// TestServiceTokenWarningHoldsNoSecret proves that a name with the prefix of a
// token secret crosses no boundary.
func TestServiceTokenWarningHoldsNoSecret(t *testing.T) {
	t.Parallel()

	f := serviceFixture()
	f.current.Name = accesstoken.SecretPrefix + "private-canary"
	f.owner.Subject = "svc:shop/" + accesstoken.SecretPrefix + "private-canary"
	f.listed = f.current

	if count, err := f.service(t).Run(t.Context()); count != 1 || err != nil {
		t.Fatalf("Run = %d, %v, want 1", count, err)
	}

	for k, v := range f.rows[0].Attributes {
		if strings.Contains(v, "canary") {
			t.Errorf("attribute %s holds a secret prefix", k)
		}
	}
}

// TestTokenWarningAfterAFailure proves that a failure of one token does not
// stop the warning of the next one, and that the run still fails.
func TestTokenWarningAfterAFailure(t *testing.T) {
	t.Parallel()

	for _, fail := range []string{"get", "owner", "append", "namespace"} {
		t.Run(fail, func(t *testing.T) {
			t.Parallel()

			f := serviceFixture()
			f.twice, f.once, f.fail = true, true, fail

			if fail == "namespace" {
				f.homeErr = errHomeRead
			}

			if count, err := f.service(t).Run(t.Context()); count != 1 || err == nil || len(f.rows) != 1 {
				t.Fatalf("Run = %d, %v with %d rows, want one warning and an error", count, err, len(f.rows))
			}
		})
	}
}

// TestTokenWarningStopsWhenCanceled proves that a run with a done context does
// not read the next token.
func TestTokenWarningStopsWhenCanceled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	f := serviceFixture()
	f.twice, f.fail = true, "get"

	if _, err := f.service(t).Run(ctx); err == nil || f.gets != 1 {
		t.Fatalf("Run = %v after %d reads, want an error after one", err, f.gets)
	}
}

// TestTokenWarningStopsAtADenial proves that a grant that is revoked during the
// scan ends the run at the first token. The run then writes one audit entry, and
// no later error hides the denial.
func TestTokenWarningStopsAtADenial(t *testing.T) {
	t.Parallel()

	f := serviceFixture()
	f.twice, f.allow = true, 1

	if _, err := f.service(t).
		Run(t.Context()); !errors.Is(err, identity.ErrDenied) || f.gets != 1 ||
		len(f.entries) != 1 {
		t.Fatalf(
			"Run = %v after %d reads with %d audit entries, want a denial after one with one",
			err,
			f.gets,
			len(f.entries),
		)
	}
}

// TestTokenWarningStopsInMaintenance proves that the maintenance mode ends the
// run at the first token, so that no later error hides it.
func TestTokenWarningStopsInMaintenance(t *testing.T) {
	t.Parallel()

	f := serviceFixture()
	f.twice, f.fail = true, "maintenance"

	if _, err := f.service(t).Run(t.Context()); !errors.Is(err, maintenance.ErrInMaintenance) || f.gets != 1 {
		t.Fatalf("Run = %v after %d reads, want the maintenance error after one", err, f.gets)
	}
}

// TestTokenWarningKeepsTheErrorOfANamespaceApart proves that a denial and a
// maintenance error of the namespace store do not count as those of the run. If
// they did, one namespace could stop the warnings of all the others.
func TestTokenWarningKeepsTheErrorOfANamespaceApart(t *testing.T) {
	t.Parallel()

	for name, homeErr := range map[string]error{
		"denied": identity.ErrDenied, "in maintenance": maintenance.ErrInMaintenance, "audit failed": tokenwarnsvc.ErrAudit,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := serviceFixture()
			f.twice, f.homeErr = true, fmt.Errorf("read the namespace: %w", homeErr)

			if _, err := f.service(t).
				Run(t.Context()); err == nil || errors.Is(err, homeErr) || f.gets != 2 ||
				len(f.entries) != 0 {
				t.Fatalf("Run = %v after %d reads with %d audit entries, want the fixed error after both with none",
					err, f.gets, len(f.entries))
			}
		})
	}
}

// TestShortServiceTokenWarning proves that a service token gives no warning for
// a level that it had when it was made, and still gives the next level.
func TestShortServiceTokenWarning(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		age, left time.Duration
		want      int
	}{
		"8 hours, for one run":       {time.Hour, 7 * time.Hour, 0},
		"10 days, 8 days left":       {2 * day, 8 * day, 0},
		"10 days, 2 days left":       {8 * day, 2 * day, 1},
		"30 days, 8 days left":       {22 * day, 8 * day, 1},
		"3 days, the shortest level": {day, 2 * day, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := serviceFixture()
			f.current.CreatedAt, f.current.ExpiresAt = f.now.Add(-tc.age), f.now.Add(tc.left)
			f.listed = f.current

			if count, err := f.service(t).Run(t.Context()); count != tc.want || err != nil {
				t.Fatalf("Run = %d, %v, want %d", count, err, tc.want)
			}
		})
	}
}
