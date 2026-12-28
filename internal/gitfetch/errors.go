package gitfetch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/egress/egresshttp"
	"opendustpan.org/opendustpan/internal/gitwire"
	"opendustpan.org/opendustpan/internal/logtext"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
)

// ActionFetch is the action of the audit entry of a refused fetch.
const ActionFetch = source.ActionFetch

// The classes of a refusal, in the reason of its audit entry.
const (
	// ReasonAddressRefused: the outbound address rules refused the address
	// of the repository, as it is written or as its name resolved.
	ReasonAddressRefused = "address-refused"
	// ReasonAPIAddressRefused: the outbound address rules refused the API
	// address of the forge connection when the fetch asked for a token.
	ReasonAPIAddressRefused = "api-address-refused"
	// ReasonRedirect: the Git host answered with a redirect.
	ReasonRedirect = "redirect"
)

// forgeError maps an error of the Forge port to the errors of the port
// source.Fetcher. A connection or a repository that is not there, a
// credential that the forge refuses and a forge with no token for the git
// protocol fail the fetch for good. A forge that does not answer can pass, also when
// the error is a forge.ErrAuth too: then the credential was not refused.
func forgeError(op string, err error) error {
	cause := fmt.Errorf("%s: %w", op, err)

	// A refused address stays refused, whatever else the error says.
	if errors.Is(err, forge.ErrUnavailable) && !errors.Is(err, forge.ErrAddressRefused) {
		return cause
	}

	for _, final := range []error{
		forge.ErrConnectionNotFound, forge.ErrNotFound, forge.ErrAuth, forge.ErrUnsupported, forge.ErrInvalid,
		forge.ErrRefused,
	} {
		if !errors.Is(err, final) {
			continue
		}

		texts := []string{op, final.Error()}

		// The text of err itself can hold an address or an error of the database.
		for _, detail := range []error{
			forge.ErrNoRegistration, forge.ErrInstallationNotAssigned, forge.ErrKeyNotOpened, forge.ErrAddressRefused,
		} {
			if errors.Is(err, detail) {
				texts = append(texts, detail.Error())
			}
		}

		return source.Failed(strings.Join(texts, ": "), cause)
	}

	return cause
}

// fail maps the error of a fetch of the target t to the errors of the port,
// and writes the audit entry of a refusal.
func (f *Fetcher) fail(ctx context.Context, r *source.Request, t target, err error) error {
	var (
		status *gitwire.StatusError
		write  *gitwire.WriteError
	)

	// The Git host controls a part of the text of most errors, and it got the
	// token. An error whose text holds the token is replaced before any other
	// use: the class stays, the text goes.
	err = t.redact(err)

	switch {
	case errors.Is(err, forge.ErrAddressRefused):
		// The address of the entry is the one of the repository. The text of
		// err names no address.
		f.refused(ctx, r, ReasonAPIAddressRefused, t.url)
		f.logCause(ctx, r, t, err)

		return err
	case errors.Is(err, source.ErrFetchFailed):
		return err
	case errors.As(err, &write):
		// An error of the writer is not an error of the Git host, also when
		// the writer is a client of a network service.
		return fmt.Errorf("fetch the source: %w", err)
	case errors.Is(err, gitwire.ErrRedirect), errors.Is(err, egress.ErrRefused):
		return f.refuse(ctx, r, t, err)
	case errors.Is(err, gitwire.ErrTooLarge):
		return fmt.Errorf("%w: %w", source.ErrTooLarge, err)
	case errors.Is(err, gitwire.ErrRemote), errors.Is(err, gitwire.ErrUnsupported), errors.Is(err, gitwire.ErrInvalid):
		return source.Failed(wireText(err), err)
	case errors.As(err, &status):
		return statusError(status)
	case isTransport(err) && !errors.Is(err, gitwire.ErrStalled) && ctx.Err() == nil:
		// The cause can name an address. It goes to the log of the server,
		// and the caller gets one text for every cause.
		f.logCause(ctx, r, t, err)

		return ErrConnection
	default:
		return fmt.Errorf("fetch the source: %w", err)
	}
}

// errAddress is the reason of a refused address of a repository.
var errAddress = errors.New("the address of the repository is not allowed")

// redactedClasses are the classes of an error of the git client that redact
// keeps, in the order that it checks them.
func redactedClasses() []error {
	return []error{
		gitwire.ErrRemote, gitwire.ErrProtocol, gitwire.ErrUnsupported, gitwire.ErrInvalid, gitwire.ErrRedirect,
		gitwire.ErrTooLarge, gitwire.ErrStalled,
	}
}

// redact returns err when its text does not hold the token of t in one of
// its forms. Otherwise it returns a new error of the same class of the git
// client, with no text and no error of the chain of err, so that no format
// verb can print the token.
func (t target) redact(err error) error {
	if !t.leaks(err.Error()) {
		return err
	}

	for _, class := range redactedClasses() {
		if errors.Is(err, class) {
			return fmt.Errorf("%w: the text of the error held the token and is removed", class)
		}
	}

	return errRedacted
}

// errRedacted replaces an error of no class of the git client whose text held
// the token.
var errRedacted = errors.New("the fetch failed, and the text of its error held the token and is removed")

// wireText returns the text for the job of an error of the git client: its class, and
// the message of a Git host that refused the fetch. The rest of the text of err can
// hold the address of the request, which can be an internal one, so it stays out. fail
// removed the token from err before.
func wireText(err error) string {
	for _, class := range []error{gitwire.ErrUnsupported, gitwire.ErrInvalid} {
		if errors.Is(err, class) {
			return class.Error()
		}
	}

	class := gitwire.ErrRemote.Error()
	_, message, _ := strings.Cut(err.Error(), class)

	return class + message
}

// failed returns the error of a fetch that failed for good, with the text of err for
// the job. The caller gives an error whose whole text is fixed.
func failed(err error) error {
	return source.Failed(err.Error(), err)
}

// refuse writes the audit entry of a fetch that the redirect rule or the
// outbound address rules refused, and returns the error of the port.
func (f *Fetcher) refuse(ctx context.Context, r *source.Request, t target, err error) error {
	switch {
	case errors.Is(err, gitwire.ErrRedirect):
		f.refused(ctx, r, ReasonRedirect, t.url)

		return failed(gitwire.ErrRedirect)
	case errors.Is(err, egresshttp.ErrDialRefused):
		f.refused(ctx, r, ReasonAddressRefused, t.url)
		f.logCause(ctx, r, t, err)

		return ErrConnection
	default:
		// The rules refused the address as it is written, before a name
		// lookup. The reason can say so: it tells nothing about a network.
		f.refused(ctx, r, ReasonAddressRefused, r.Repository)

		return failed(errAddress)
	}
}

// isTransport reports whether err is an error of the connection to the Git
// host: an error of the HTTP client before the answer, or an error of the
// network while the answer arrives.
func isTransport(err error) bool {
	var (
		before *url.Error
		during *net.OpError
	)

	return errors.As(err, &before) || errors.As(err, &during)
}

// logCause writes the cause of a failed connection to the log of the server.
// The caller of the fetch does not get it.
func (f *Fetcher) logCause(ctx context.Context, r *source.Request, t target, err error) {
	f.a.logger.WarnContext(ctx, "the connection to the Git host failed",
		slog.String("namespace", string(r.Namespace)), slog.String("connection", logtext.Clean(r.Connection)),
		slog.String("host", hostOf(t.url)), slog.String("cause", logtext.Clean(err.Error())))
}

// hostOf returns the host of the address, cleaned for a log line or an audit
// entry, or an empty text for an address that does not parse.
func hostOf(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}

	return logtext.Clean(u.Host)
}

// statusError maps an HTTP status of the Git host. The Git host answers 401,
// 403 or 404 for a repository that is not there or that the credential
// cannot read, and the fetch fails for good. Another status can pass.
func statusError(status *gitwire.StatusError) error {
	switch status.Code {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return failed(status)
	default:
		return fmt.Errorf("fetch the source: %w", status)
	}
}

// auditTimeout is the longest time of the write of one audit entry.
const auditTimeout = 10 * time.Second

// refused writes the audit entry of a fetch that a rule refused. The entry
// holds the class of the refusal and the host of the address, and no
// credential and no part of an answer of the Git host. A failure of the
// append does not change the refusal: it is counted.
func (f *Fetcher) refused(ctx context.Context, r *source.Request, reason, address string) {
	// The fetch is refused also when its context ended, so the entry does
	// not use the time limit of the fetch. It has a limit of its own.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditTimeout)
	defer cancel()

	n, err := f.a.namespaces.GetNamespace(ctx, r.Namespace)
	if err != nil {
		f.a.auditLost()

		return
	}

	if _, err = f.a.audit.Append(ctx, n.Fence(), f.denial(r, reason, hostOf(address))); err != nil {
		f.a.auditLost()
	}
}

// denial returns the audit entry of a refused fetch of r, from the entry of
// the caller.
func (f *Fetcher) denial(r *source.Request, reason, host string) audit.Entry {
	e := f.entry
	e.At = f.a.now().UTC()
	e.Namespace = r.Namespace
	e.Action = ActionFetch
	e.Object = identity.NamespaceObject(r.Namespace).String()
	e.ObjectID = logtext.Clean(r.Connection)
	e.Kind = audit.KindSecurity
	e.Outcome = audit.OutcomeDenied
	e.Reason = "the server refused the fetch of the source: " + reason
	e.Changes = []audit.Change{{Key: "host", Old: nil, New: host, Layer: "", TakesEffect: ""}}

	return e
}
