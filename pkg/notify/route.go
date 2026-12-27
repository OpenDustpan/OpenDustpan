package notify

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
)

// Bounds of sinks and subscriptions.
const (
	// SinkIDPrefix starts every sink ID.
	SinkIDPrefix = "snk-"
	// SubscriptionIDPrefix starts every subscription ID.
	SubscriptionIDPrefix = "sub-"
	// MaxFilterEntries caps the types, the objects and the tools of a
	// filter.
	MaxFilterEntries = 50
	// MaxNameLen caps the name of a sink, in bytes.
	MaxNameLen = 100
	// MaxAddressLen caps the email address of a sink, in bytes.
	MaxAddressLen = 254
	// MaxSinkSecrets caps the secret items of a sink: the URL of a webhook
	// and its active signing keys.
	MaxSinkSecrets = MaxSigningSecrets + 1
	// MaxSigningSecrets caps the active signing secrets of a webhook sink.
	// Two let an operator add a new secret, move the receiver to it, and
	// then remove the old one, with no delivery that the receiver refuses.
	MaxSigningSecrets = 2
	// MaxRefLen caps a secret ref of a sink, in bytes.
	MaxRefLen = 100
)

// SinkKind names the kind of a sink.
type SinkKind string

// Kinds of a sink. An adapter of the Sender port serves each kind.
const (
	// SinkEmail sends an email to the address Target, or to the email
	// contacts of the recipients of a notice.
	SinkEmail SinkKind = "email"
	// SinkChat posts a message to the incoming webhook URL of a chat tool.
	// The URL holds the token of the webhook, so it is the first secret item
	// of the sink. A platform that needs an access token besides the URL has
	// it as the second item. Target holds only the host of the URL (see
	// ChatHost), so a read of the sink shows the host and never the URL.
	SinkChat SinkKind = "chat"
	// SinkWebhook posts the notification as JSON to an https URL, signed
	// with each active signing key of the sink (see Sign). The URL can hold
	// a token, so it is the first secret item of the sink, before the
	// signing keys. Target holds only the host of the URL (see WebhookHost),
	// so a read of the sink shows the host and never the URL.
	SinkWebhook SinkKind = "webhook"
)

// ChatPlatforms returns the chat platforms that a chat sink can name, in
// the order of their adapters. The package chat holds the same list as the
// type chat.Platform; a test in that package keeps the two lists equal.
func ChatPlatforms() []string {
	return []string{"slack", "teams", "mattermost", "matrix"}
}

// Sink is a destination of notifications in a scope. Target is an email
// address, or the host of the URL of a chat webhook or of a webhook.
// Platform names the chat platform of a chat sink and is empty for any
// other kind. A change of the platform is a new sink. SecretRefs name the
// stored secrets of the sink, in order: the URL of a chat webhook; or the
// URL of a webhook, then its one or two active signing keys. The API
// never answers a secret, and the dispatcher reads them only to deliver.
// A ref names one value for good: the API stores each new secret value
// under a new ref. It never writes a new value under an existing ref
// (see Subscriptions.PutSink). The URL of a chat webhook or of a webhook
// is a secret item, and Target holds only its host, so a new value under
// the same ref could send to another receiver of the same host. With one value for
// each ref, a sink whose kind, target and refs did not change sends to
// the same place.
type Sink struct {
	ID         string
	Scope      Scope
	Kind       SinkKind
	Name       string
	Platform   string
	Target     string
	SecretRefs []string
	CreatedBy  string
	Version    int64
}

// Validate returns ErrInvalid for a sink that breaks a bound, for a chat
// sink with no known platform, for a sink of another kind with a platform,
// for a webhook that has not a URL item and one or two signing keys, for a
// chat sink that has not a URL item and at most one access token item, and for a target that does
// not fit the kind. The host of a webhook sink or of a chat sink must pass
// egress.CheckURL for https only: the error then also matches
// egress.ErrRefused.
//
// Validate is the check for a sink that is already stored: the read of a
// row and the restore of a backup. It does not apply the host allowlist of
// ValidateWrite, so that a stored sink whose host was valid before the
// allowlist still lists, sends and restores.
func (s Sink) Validate() error {
	if err := s.validFields(); err != nil {
		return err
	}

	if err := s.validPlatform(); err != nil {
		return err
	}

	switch s.Kind {
	case SinkEmail:
		return validAddress(s.Target, len(s.SecretRefs))
	case SinkChat:
		return s.validChat()
	case SinkWebhook:
		return s.validWebhook()
	default:
		return fmt.Errorf("%w: unknown sink kind %q", ErrInvalid, s.Kind)
	}
}

// validRefs returns ErrInvalid for too many secret refs, for a ref that is not
// an identifier and for a ref that repeats.
func validRefs(refs []string) error {
	if len(refs) > MaxSinkSecrets || slices.ContainsFunc(refs, badRef) {
		return fmt.Errorf("%w: a sink has at most %d secrets, each an identifier of at most %d bytes", ErrInvalid,
			MaxSinkSecrets, MaxRefLen)
	}

	if sorted := slices.Sorted(slices.Values(refs)); len(slices.Compact(sorted)) != len(refs) {
		return fmt.Errorf("%w: each secret of a sink has its own identifier", ErrInvalid)
	}

	return nil
}

// ValidateWrite is Validate plus the host allowlist of WebhookHost and
// ChatHost. The write of a sink (create, replace and the store of a sink)
// and the test of a sink use it. It returns ErrInvalid for a host that is
// not an ASCII DNS name or an IP literal with an optional numeric port.
func (s Sink) ValidateWrite() error {
	if err := s.Validate(); err != nil {
		return err
	}

	return s.validAllowedHost()
}

// HostNeedsUpdate reports whether s is a webhook or chat sink that Validate
// accepts but whose host fails the allowlist of ValidateWrite. The sink still
// sends, and a replace of it needs a host that passes the allowlist.
func (s Sink) HostNeedsUpdate() bool {
	return s.validAllowedHost() != nil
}

// errHostForm says which hosts the allowlist accepts.
const errHostForm = "the host must be an ASCII DNS name or an IP address, with an optional numeric port"

// asInvalid returns err when it matches ErrInvalid, and else err wrapped in
// ErrInvalid, so that an error holds the sentinel once.
func asInvalid(err error) error {
	if errors.Is(err, ErrInvalid) {
		return err
	}

	return fmt.Errorf("%w: %w", ErrInvalid, err)
}

// badRef reports whether ref is not a valid secret ref of a sink.
func badRef(ref string) bool {
	return !ident.Valid(ref, MaxRefLen)
}

// NoURLRefPrefix starts the ref of the placeholder item that a migration puts
// first in a webhook sink that had its URL as plain text. The placeholder has
// no value, so it never opens. The migration SQL holds the same prefix: do
// not change it.
const NoURLRefPrefix = "itm-nourl-"

// maxChatSecrets is the most secret items of a chat sink: the URL and an
// access token.
const maxChatSecrets = 2

// ValidAccessToken reports whether token can be the access token of a chat
// sink: 1 to MaxSecretLen bytes, each a printable ASCII character other than
// a space, so that it holds no line break, no space and no control
// character. The sink service and the chat sender both call it.
func ValidAccessToken(token []byte) bool {
	if len(token) == 0 || len(token) > MaxSecretLen {
		return false
	}

	for _, b := range token {
		if b <= ' ' || b >= 0x7f {
			return false
		}
	}

	return true
}

// MaxSecretLen caps the value of a secret item of a sink, in bytes.
const MaxSecretLen = 4096

// SinkSecret is a new secret item of a sink in plaintext: its ref and its
// value. A value is a signing key of a webhook, or the URL of a chat
// webhook. Only the API holds it, to seal it with SinkSealer.Seal. No
// port carries it.
type SinkSecret struct {
	Ref   string
	Value []byte
}

// ValidateSecrets returns ErrInvalid for new secret items of s with an
// empty ref, a ref that s.SecretRefs does not hold, a ref that two items
// share, or a value that is empty or longer than MaxSecretLen.
func (s Sink) ValidateSecrets(secrets []SinkSecret) error {
	seen := make([]string, 0, len(secrets))

	for _, sec := range secrets {
		switch {
		case sec.Ref == "" || !slices.Contains(s.SecretRefs, sec.Ref) || slices.Contains(seen, sec.Ref):
			return fmt.Errorf("%w: each new secret of a sink has its own ref of the sink", ErrInvalid)
		case len(sec.Value) == 0 || len(sec.Value) > MaxSecretLen:
			return fmt.Errorf("%w: a secret of a sink has 1 to %d bytes", ErrInvalid, MaxSecretLen)
		}

		seen = append(seen, sec.Ref)
	}

	return nil
}

// SendsElsewhere reports whether s sends to another place than the stored
// sink with the target and the secret refs: a new target or a new URL, and for
// a chat sink also a new access token. The signing keys of a webhook sink are
// not its place. A key proves to the receiver who sent a request, so a person
// can rotate the keys while each approved subscription keeps sending.
func (s Sink) SendsElsewhere(target string, refs []string) bool {
	if s.Target != target {
		return true
	}

	if s.Kind != SinkWebhook {
		return !slices.Equal(s.SecretRefs, refs)
	}

	// Defense in depth: Validate keeps one URL item first in each webhook
	// sink. This check stays so that a sink that skipped it counts as another
	// place, and suspends.
	return len(refs) == 0 || len(s.SecretRefs) == 0 || s.SecretRefs[0] != refs[0]
}

// SigningKeyIDs returns the IDs of the signing keys of a webhook sink, the
// oldest first, and nil for every other sink. An ID is no secret.
func (s Sink) SigningKeyIDs() []string {
	if s.Kind != SinkWebhook || len(s.SecretRefs) < 2 {
		return nil
	}

	return slices.Clone(s.SecretRefs[1:])
}

// validFields returns ErrInvalid for an ID, a scope, a name or a list of secret
// refs that breaks a bound that each kind of sink has.
func (s Sink) validFields() error {
	switch {
	case !strings.HasPrefix(s.ID, SinkIDPrefix):
		return fmt.Errorf("%w: a sink ID starts with %q", ErrInvalid, SinkIDPrefix)
	case s.Scope.Validate() != nil || s.Name == "" || len(s.Name) > MaxNameLen:
		return fmt.Errorf("%w: a sink needs a scope and a name of 1 to %d bytes", ErrInvalid, MaxNameLen)
	default:
		return validRefs(s.SecretRefs)
	}
}

// validAllowedHost applies the host allowlist to the target of a webhook or
// chat sink. Any other kind has no host.
func (s Sink) validAllowedHost() error {
	if s.Kind != SinkChat && s.Kind != SinkWebhook {
		return nil
	}

	if _, err := hostOf("https://"+s.Target+"/", "target"); err != nil {
		return fmt.Errorf("a %s sink: %w", s.Kind, asInvalid(err))
	}

	return nil
}

// validPlatform returns ErrInvalid for a chat sink with no platform or with a
// platform that ChatPlatforms does not list, and for a sink of another kind
// that has a platform.
func (s Sink) validPlatform() error {
	switch {
	case s.Kind == SinkChat && !slices.Contains(ChatPlatforms(), s.Platform):
		return fmt.Errorf("%w: a chat sink needs a platform: %s", ErrInvalid, strings.Join(ChatPlatforms(), ", "))
	case s.Kind != SinkChat && s.Platform != "":
		return fmt.Errorf("%w: only a chat sink has a platform", ErrInvalid)
	default:
		return nil
	}
}

// validWebhook returns ErrInvalid for a webhook sink whose target is not a
// host that the egress rules accept, and for a webhook sink that has not
// exactly a URL item and one or two signing keys. It does not apply the
// host allowlist: see ValidateWrite.
func (s Sink) validWebhook() error {
	if n := len(s.SecretRefs); n < 2 || n > MaxSinkSecrets {
		return fmt.Errorf("%w: a webhook sink has a URL item and one or two signing keys", ErrInvalid)
	}

	return s.validHost()
}

// validChat returns ErrInvalid for a chat sink whose target is not a host
// that the egress rules accept, or that has not a URL item and at most one
// access token item. The first item holds the URL of the webhook, and the
// second item, when there is one, holds the access token that the sender
// sends in a header. Whether a platform takes a token is not a rule of this
// package: the service that writes the sink asks the renderer of the
// platform. It does not apply the host allowlist: see ValidateWrite.
func (s Sink) validChat() error {
	if n := len(s.SecretRefs); n < 1 || n > maxChatSecrets {
		return fmt.Errorf("%w: a chat sink has a URL item and at most one access token item", ErrInvalid)
	}

	return s.validHost()
}

// validHost returns ErrInvalid for a target that is not a bare host, in
// lower case, that egress.CheckURL accepts for https only. It does not
// apply the host allowlist: see ValidateWrite.
func (s Sink) validHost() error {
	// A stored target passes when the egress rules accept it as the host of
	// an https URL and it is the host that the URL has: the check that the
	// server made before the host allowlist.
	if err := egress.CheckURL("https://"+s.Target+"/", egress.HTTPSOnly); err != nil {
		return fmt.Errorf("%w: a %s sink: %w", ErrInvalid, s.Kind, err)
	}

	var host string
	if u, err := url.Parse("https://" + s.Target + "/"); err == nil && u != nil {
		host = strings.ToLower(u.Host)
	}

	if host != s.Target {
		return fmt.Errorf("%w: the target of a %s sink is a host, not a URL", ErrInvalid, s.Kind)
	}

	return nil
}

// ChatHost returns the host of the URL of a chat webhook, in lower case,
// with its port when the URL has one. It returns an error that matches
// egress.ErrRefused for a URL that egress.CheckURL refuses for https only,
// and an error that matches ErrInvalid for a host that is not an ASCII DNS
// name or an IP literal, with an optional numeric port. The API stores the
// URL as the secret item of the sink and the host as its Target. The chat
// adapter sends only when the host of the URL in the item is the Target.
//
// It also returns an error that matches ErrInvalid for a URL with a path
// segment that leaves its place once the sender decodes it: a segment that
// holds an encoded slash, backslash, question mark or number sign or a control
// character, or that is a dot or two dots (also as %2e). The sender sends the
// access token of a platform to the path of the URL and adds a path to it, so
// a segment such as %2F..%2F must not reach another path on the host. The error
// never holds the URL.
func ChatHost(raw string) (string, error) {
	host, err := hostOf(raw, "chat webhook")
	if err != nil {
		return "", err
	}

	if pathErr := checkChatPath(raw); pathErr != nil {
		return "", pathErr
	}

	return host, nil
}

// outOfPlace reports whether r, in a decoded path segment, lets the segment
// leave its place: a slash, a backslash, a question mark, a number sign or a
// control character.
func outOfPlace(r rune) bool {
	return r == '/' || r == '\\' || r == '?' || r == '#' || r < 0x20 || r == 0x7f
}

// checkChatPath returns ErrInvalid for a URL whose path has a segment that
// decodes to a dot, to two dots, or to text with a slash, a backslash, a
// question mark, a number sign or a control character.
//
// Defense in depth: the sender builds the request path from the same URL and
// keeps the encoded bytes, and the sink service checks the URL when a person
// saves it. This check stays so that the URL of a sink that a restore left
// behind cannot lead a request to another path on the host.
func checkChatPath(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u == nil {
		return fmt.Errorf("chat webhook: %w: the URL does not parse", ErrInvalid)
	}

	for segment := range strings.SplitSeq(u.EscapedPath(), "/") {
		decoded, decodeErr := url.PathUnescape(segment)

		if decodeErr != nil || decoded == "." || decoded == ".." || strings.ContainsFunc(decoded, outOfPlace) {
			return fmt.Errorf("chat webhook: %w: a segment of the path of the URL leaves its place", ErrInvalid)
		}
	}

	return nil
}

// WebhookHost returns the host of the URL of a webhook, in the shape that
// ChatHost gives for a chat webhook. The API stores the URL as the first
// secret item of the sink and the host as its Target. It returns an error
// that matches egress.ErrRefused for a URL that egress.CheckURL refuses for
// https only, and an error that matches ErrInvalid for a host that is not
// an ASCII DNS name or an IP literal. The error never holds the URL.
func WebhookHost(raw string) (string, error) { return hostOf(raw, "webhook") }

// hostOf returns the lowercase host of raw, with its port when raw has one.
// what names the URL in an error. The host must pass egress.CheckURL for
// https only and validHostPort. Raw Unicode hosts are refused, not
// converted: only the punycode form of a name passes, because the function
// must not change an input to make it valid.
func hostOf(raw, what string) (string, error) {
	if err := egress.CheckURL(raw, egress.HTTPSOnly); err != nil {
		return "", fmt.Errorf("%s: %w", what, err)
	}

	u, err := url.Parse(raw)
	if err != nil || u == nil {
		return "", fmt.Errorf("%s: %w: the URL does not parse", what, egress.ErrRefused)
	}

	host := strings.ToLower(u.Host)
	if !validHostPort(host) {
		return "", fmt.Errorf("%s: %w: %s", what, ErrInvalid, errHostForm)
	}

	return host, nil
}

// maxPortDigits is the length of the largest port, 65535.
const maxPortDigits = 5

const (
	maxDNSNameLen = 253
	maxLabelLen   = 63
)

// validHostPort reports whether h, in lower case, is an ASCII DNS name (LDH
// labels) or an IP literal, with an optional port of 1 to 5 digits, with no
// leading zero, that is at most 65535. It is an allowlist: it refuses everything it does not name,
// for example ";", sub-delimiters, "%", control and bidi characters, raw
// Unicode, and an empty port.
func validHostPort(h string) bool {
	hp := splitHostPort(h)
	if hp.host == "" || (hp.hasPort && !validPort(hp.port)) {
		return false
	}

	host := hp.host

	if strings.HasPrefix(host, "[") {
		addr, err := netip.ParseAddr(strings.Trim(host, "[]"))

		return err == nil && addr.Is6() && addr.Zone() == "" && strings.HasSuffix(host, "]")
	}

	return validDNSName(host)
}

// hostPort is a host and the port after it. hasPort is true when a colon
// starts a port, also when the port is empty.
type hostPort struct {
	host, port string
	hasPort    bool
}

// splitHostPort splits h at the colon that starts the port. An IPv6 literal
// in brackets keeps its colons. A text after "]" that is not a colon gives an
// empty host.
func splitHostPort(h string) hostPort {
	if !strings.HasPrefix(h, "[") {
		host, port, hasPort := strings.Cut(h, ":")

		return hostPort{host: host, port: port, hasPort: hasPort}
	}

	end := strings.IndexByte(h, ']')
	if end < 0 {
		return hostPort{host: "", port: "", hasPort: false}
	}

	rest := h[end+1:]

	switch {
	case rest == "":
		return hostPort{host: h, port: "", hasPort: false}
	case rest[0] != ':':
		return hostPort{host: "", port: "", hasPort: false}
	default:
		return hostPort{host: h[:end+1], port: rest[1:], hasPort: true}
	}
}

// validPort reports whether p is 1 to 5 digits, with no leading zero, in the
// range 1 to 65535.
func validPort(p string) bool {
	if p == "" || len(p) > maxPortDigits || p[0] == '0' || strings.ContainsAny(p, "+-") {
		return false
	}

	n, err := strconv.ParseUint(p, 10, 16)

	return err == nil && n >= 1
}

// validDNSName reports whether name is made of 1 to 63 byte labels of
// letters, digits and hyphens, none of which starts or ends with a hyphen,
// in at most 253 bytes. A dotted IPv4 address passes as a name.
func validDNSName(name string) bool {
	if name == "" || len(name) > maxDNSNameLen {
		return false
	}

	for label := range strings.SplitSeq(name, ".") {
		if !validLabel(label) {
			return false
		}
	}

	return true
}

func validLabel(label string) bool {
	if label == "" || len(label) > maxLabelLen || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}

	for i := range len(label) {
		c := label[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}

	return true
}

// validAddress returns ErrInvalid for a target of an email sink that is
// not one bare address, or for an email sink with a secret.
func validAddress(target string, secrets int) error {
	a, err := mail.ParseAddress(target)
	if err != nil || a.Name != "" || a.Address != target || len(target) > MaxAddressLen {
		return fmt.Errorf("%w: an email sink needs one address of at most %d bytes", ErrInvalid, MaxAddressLen)
	}

	if secrets != 0 {
		return fmt.Errorf("%w: an email sink has no secret", ErrInvalid)
	}

	return nil
}

// SubscriptionState is the state of a subscription.
type SubscriptionState string

// States of a subscription.
const (
	// SubscriptionStateActive delivers the notifications that match.
	SubscriptionStateActive SubscriptionState = "active"
	// SubscriptionStateSuspended delivers nothing. The dispatcher
	// suspends a subscription when its sink failed for SuspendAfter, or
	// when its creator lost the action to manage notifications or to read
	// the scope. A person resumes it.
	SubscriptionStateSuspended SubscriptionState = "suspended"
)

// ReasonSinkChanged is the reason of a subscription that the store
// suspended because its sink now sends to another place: see
// Sink.SendsElsewhere. The creator approved the old destination, not the new one,
// so the subscription delivers nothing until a person resumes it.
const ReasonSinkChanged = "the destination of the sink changed"

// SinkChangedNotice returns the notification subscription.suspended for
// the subscription sub, which a change of its sink suspends; e is the
// audit entry of the change. sub is the subscription before the suspend,
// and version is the version of the sink that the change stores. The notice goes to the administrators of the scope and
// to sub.CreatedBy, the person who approved the old destination. Its
// object is NotificationsObject of the scope, so only a principal that can
// manage the notifications of the scope reads it, and a subscription
// sends it only for such a creator. Its ID is new and random. Its dedupe
// key is "<sub.ID>/sink-changed/<version>", so each suspend has its own
// notice, and a store that repeats the append adds none. The store of
// Subscriptions.PutSink appends it in the transaction of the change.
func SinkChangedNotice(sub Subscription, version int64, e audit.Entry) Notification {
	return Notification{
		ID:       ident.NewID(IDPrefix),
		Type:     SubscriptionSuspended,
		Scope:    sub.Scope,
		Object:   NotificationsObject(sub.Scope),
		ObjectID: sub.ID,
		Subject:  e.Subject,
		Agent:    "",
		Severity: SeverityWarning,
		Summary: fmt.Sprintf("Subscription %s is suspended: the destination of sink %s changed. "+
			"Resume it to send to the new destination.", sub.ID, sub.Sink),
		Links:      nil,
		Attributes: subscriptionNoticeAttributes(sub, "sink-changed"),
		Recipients: []Recipient{
			{Principal: "", Group: "", Admins: true},
			{Principal: sub.CreatedBy, Group: "", Admins: false},
		},
		DedupeKey: sub.ID + "/sink-changed/" + strconv.FormatInt(version, 10),
		At:        e.At,
		Sequence:  0,
	}.Fit()
}

// NotificationsObject returns the object reference of the notification
// settings of scope, its sinks and subscriptions, for example
// "notifications:shop". A notification of this object tells about the
// sinks and the subscriptions of the scope. Only a principal that holds
// the action to manage the notifications of the scope reads it (see
// ScopeActions).
func NotificationsObject(scope Scope) string {
	return "notifications:" + scope.String()
}

// Subscription sends the notifications of its scope that match Filter to
// Sink. A subscription of the server scope receives the notifications of
// the server scope only. CreatedBy is the stable ID of the principal whose
// actions the dispatcher checks before each delivery, and the Principal of
// each of its deliveries. A subject is a label for people and is never
// stored here. The service sets it to the principal of the last create or
// change.
type Subscription struct {
	ID        string
	Scope     Scope
	Sink      string
	Filter    Filter
	State     SubscriptionState
	Reason    string
	CreatedBy string
	Version   int64
}

// Validate returns ErrInvalid for a subscription with no ID of the prefix
// SubscriptionIDPrefix, no scope, no sink, a creator that is not the stable
// ID of a principal, an unknown state, or a filter that fails Filter.Validate.
func (s Subscription) Validate() error {
	switch {
	case !strings.HasPrefix(s.ID, SubscriptionIDPrefix):
		return fmt.Errorf("%w: a subscription ID starts with %q", ErrInvalid, SubscriptionIDPrefix)
	case s.Scope.Validate() != nil || s.Sink == "":
		return fmt.Errorf("%w: a subscription needs a scope and a sink", ErrInvalid)
	case !validPrincipalID(s.CreatedBy):
		return fmt.Errorf("%w: the creator of a subscription is the stable ID of a principal", ErrInvalid)
	case s.State != SubscriptionStateActive && s.State != SubscriptionStateSuspended:
		return fmt.Errorf("%w: unknown subscription state %q", ErrInvalid, s.State)
	default:
		return s.Filter.Validate()
	}
}

// Actions that decide who reads a notification.
const (
	// ActionRead is the read action on a namespace.
	ActionRead = "namespace:read"
	// ActionReadCost is the action to read the costs and budgets of a
	// namespace.
	ActionReadCost = "namespace:read-cost"
	// ActionReadUnit is the read action on a unit.
	ActionReadUnit = "unit:read"
	// ActionReadJob is the action to read the jobs of a unit.
	ActionReadJob = "job:read"
	// ActionManagePrincipalTokens is the action to list the access tokens of
	// the service principals of a namespace.
	ActionManagePrincipalTokens = "namespace:manage-principal-tokens"
	// ActionObserve is the read action on the server scope.
	ActionObserve = "server:observe"
	// ActionManage is the action to manage the notifications of a
	// namespace.
	ActionManage = "namespace:manage-notifications"
	// ActionManageServer is the action to manage the notifications of the
	// server scope.
	ActionManageServer = "server:manage-notifications"
)

// ScopeActions returns the actions on the scope of n that a principal
// needs to read n, in addition to the read action of its object: the read
// action of the scope; for a cost or budget notification also
// ActionReadCost; for a warning about a token of a service principal also
// ActionManagePrincipalTokens, the action that lists these tokens; and for a
// notification of NotificationsObject of the scope also the action to manage
// the notifications of the scope. So a cost estimate or a budget threshold
// reaches no list, subscription or notice of a principal that cannot read
// costs, and a notice about the sinks and subscriptions of a scope reaches
// only a principal that can manage them.
func ScopeActions(n Notification) []string {
	settings := n.Object == NotificationsObject(n.Scope)

	switch {
	case n.Scope.IsServer() && settings:
		return []string{ActionObserve, ActionManageServer}
	case n.Scope.IsServer():
		return []string{ActionObserve}
	case settings:
		return []string{ActionRead, ActionManage}
	case n.Type == CostEstimated || n.Type == BudgetThreshold:
		return []string{ActionRead, ActionReadCost}
	case n.Type == ServiceTokenExpiryWarning:
		return []string{ActionRead, ActionManagePrincipalTokens}
	default:
		return []string{ActionRead}
	}
}

// UnitActions returns the actions on the unit of n that a principal needs to
// read n: the read action of the unit, and for the notification of a job also
// ActionReadJob. So a job reaches no list, subscription or notice of a principal
// that cannot read the jobs of the unit.
func UnitActions(n Notification) []string {
	if n.AboutJob() {
		return []string{ActionReadUnit, ActionReadJob}
	}

	return []string{ActionReadUnit}
}

// AboutJob reports whether n is a notification of a job. It decides by the
// prefix of the type, so a new type of a job needs the same access.
func (n Notification) AboutJob() bool {
	return strings.HasPrefix(string(n.Type), "job.")
}

// Reader decides whether a principal can read a notification. The
// identity package implements it.
type Reader interface {
	// CanRead reports whether the principal id can read n: the principal
	// holds each action of ScopeActions(n) on the scope of n, and, for a
	// unit, each action of UnitActions(n), through the grants on the unit
	// and on its collections. For a notification about a collection, the
	// principal also holds the read action of that collection. It returns
	// false and no error for the notification of a job that names no unit,
	// for a unit or a collection with no stable ID, and for an unknown or
	// disabled principal. It returns an error only when it
	// cannot decide. The notification list of the API, Route, Readers and
	// BeforeAttempt all call it.
	CanRead(ctx context.Context, id string, n Notification) (bool, error)
	// ScopeRefusal returns why the principal id cannot manage the
	// subscriptions of scope: ReasonCreatorAddress when an IP allowlist
	// refuses, and ReasonCreatorAccess for each other refusal, for example a
	// missing action of ScopeActions for NotificationsObject(scope), or an
	// unknown or disabled principal. It returns the empty string when the
	// principal can. It returns an error only when it cannot decide.
	ScopeRefusal(ctx context.Context, id string, scope Scope) (string, error)
}

// Access is the Reader and the Contacts that BeforeAttempt checks. The
// identity package implements both.
type Access interface {
	Reader
	Contacts
}

// Route returns the active subscriptions of subs that receive n: those of
// the scope of n whose filter matches, and whose creator can read the
// object of n. A subscription whose creator cannot read the object skips
// n: a grant on a unit or a collection that hides a unit also hides its
// notifications. The dispatcher calls Route when it routes n, and calls
// Reader again before each attempt of a delivery. ports decides who can read
// n, and reads the unit of n once, when a filter of an active subscription
// has a tool, a unit entry or a collection entry (Filter.NeedsUnit). A nil
// ports is ErrInvalid: a route that cannot check the reader or read the unit
// never guesses. deny writes the denial entry of each active, matching
// subscription of another scope ID. A nil deny makes such a subscription
// ErrInvalid. A token expiry warning goes to no subscription and needs no
// subscription access check.
func Route(
	ctx context.Context,
	n Notification,
	subs []Subscription,
	ports interface {
		Reader
		FilterObjects
	},
	deny DenialWriter,
) ([]Subscription, error) {
	// Subscription creators must never receive personal token metadata,
	// even when a restored warning has lost its recipient list.
	if n.Type == TokenExpiryWarning {
		return nil, nil
	}

	if ports == nil {
		return nil, fmt.Errorf("%w: route %s with no reader", ErrInvalid, n.ID)
	}

	var out []Subscription

	unit := routeUnit{objects: ports, n: n, read: false, unit: noUnit()}

	for i := range subs {
		ok, err := routeOne(ctx, &unit, ports, deny, subs[i])
		if err != nil {
			return nil, fmt.Errorf("route %s to %s: %w", n.ID, subs[i].ID, err)
		}

		if ok {
			out = append(out, subs[i])
		}
	}

	return out, nil
}

// routeOne reports whether the subscription s receives the notification of
// unit.
func routeOne(ctx context.Context, unit *routeUnit, r Reader, deny DenialWriter, s Subscription) (bool, error) {
	if s.State != SubscriptionStateActive {
		return false, nil
	}

	u, err := unit.get(ctx, s.Filter)
	if err != nil {
		return false, err
	}

	if !s.Filter.Match(unit.n, u) {
		return false, nil
	}

	// Defense in depth: the store keys each row by the scope ID and the
	// service resolves the namespace before it writes. This check stays so
	// that a subscription of another ID never receives the notification,
	// also when a caller builds the subscription itself.
	if !s.Scope.SameID(unit.n.Scope) {
		return false, denyRoute(ctx, deny, unit.n, s)
	}

	return r.CanRead(ctx, s.CreatedBy, unit.n)
}

// noUnit returns the zero FilterUnit: the notification is not about a live
// unit of its scope.
func noUnit() FilterUnit {
	return FilterUnit{ID: "", Tool: "", Reference: "", CollectionID: ""}
}

// routeUnit reads the unit of one notification at most once for a route.
type routeUnit struct {
	objects FilterObjects
	n       Notification
	read    bool
	unit    FilterUnit
}

// get returns the unit of the notification for a match of f: the zero
// FilterUnit when f does not need it, when the notification is of the server
// scope, or when its object ID is not the ID of a live unit of its scope.
func (u *routeUnit) get(ctx context.Context, f Filter) (FilterUnit, error) {
	if !f.NeedsUnit() || u.n.Scope.IsServer() || !ValidUnitID(u.n.ObjectID) {
		return noUnit(), nil
	}

	if u.read {
		return u.unit, nil
	}

	if u.objects == nil {
		return noUnit(), fmt.Errorf("%w: no reader of the units that a filter names", ErrInvalid)
	}

	got, err := u.objects.FilterUnit(ctx, u.n.Scope, u.n.ObjectID)

	switch {
	case errors.Is(err, ErrNotFound):
		got = noUnit()
	case err != nil:
		return noUnit(), fmt.Errorf("read unit %s: %w", u.n.ObjectID, err)
	case got.ID != u.n.ObjectID:
		// Defense in depth: the store reads the unit by this ID, and
		// Filter.Match compares the ID again. This check stays so that an
		// adapter that answers another unit matches nothing, also when a new
		// caller of the unit skips Match.
		got = noUnit()
	default:
		// The unit of the notification.
	}

	u.read, u.unit = true, got

	return got, nil
}

// ReasonScopeMismatch is the reason of a route refusal: the subscription is
// in another scope than the notification.
const ReasonScopeMismatch = "the subscription is in another scope"

// denyRoute writes the denial entry of the refusal with write. The actor is
// the creator of the subscription, whose access the refusal concerns. A nil
// writer, or a writer that cannot record the entry, stops the route: a
// refusal without its record is not allowed.
func denyRoute(ctx context.Context, write DenialWriter, n Notification, s Subscription) error {
	if write == nil {
		return fmt.Errorf("%w: no denial writer to record the refusal", ErrInvalid)
	}

	object := n.Object
	if object == "" {
		object = NotificationsObject(n.Scope)
	}

	entry := Denial{
		At:       time.Now().UTC(),
		Scope:    n.Scope,
		Actor:    s.CreatedBy,
		Action:   ActionRead,
		Object:   object,
		ObjectID: n.ID,
		Reason:   ReasonScopeMismatch,
	}.Entry()

	if err := write(ctx, entry); err != nil {
		return fmt.Errorf("write denial entry: %w", err)
	}

	return nil
}

// BeforeAttempt runs before each attempt of the delivery d of n. sub is
// the stored subscription of d, or the zero Subscription for a delivery
// with no subscription or a subscription that is gone. It returns
// ErrNoAccess:
//   - for a delivery of a subscription when sub is not that subscription,
//     is not active, sends to another sink than d, or has another
//     CreatedBy than the principal of d, for example after a change of
//     the sink, an edit of another person, or a suspend,
//   - when the principal of d can no longer read n, for example after the
//     principal lost a grant or was disabled,
//   - when d goes to a contact that is no longer a contact of the
//     principal, for example after the principal removed the address.
//
// The dispatcher then records d as DeliverySkipped and does not send it.
// It returns the error of a port that cannot decide; the dispatcher then
// tries d again later, as for ErrTemporary.
func BeforeAttempt(ctx context.Context, d Delivery, sub Subscription, n Notification, a Access) error {
	// Defense in depth: a restored delivery can bypass Route. No sender
	// can deliver personal token warnings until verified contacts exist.
	if n.Type == TokenExpiryWarning {
		return ErrNoAccess
	}

	if d.Subscription != "" && !SendsFor(sub, d) {
		return fmt.Errorf("before attempt of %s: the subscription changed: %w", d.ID, ErrNoAccess)
	}

	ok, err := a.CanRead(ctx, d.Principal, n)
	if err != nil {
		return fmt.Errorf("before attempt of %s: %w", d.ID, err)
	}

	if !ok {
		return fmt.Errorf("before attempt of %s: %w", d.ID, ErrNoAccess)
	}

	if d.Contact == "" {
		return nil
	}

	contacts, err := a.ContactsOf(ctx, d.Principal)
	if err != nil {
		return fmt.Errorf("before attempt of %s: %w", d.ID, err)
	}

	if !slices.ContainsFunc(contacts, func(k Contact) bool { return k.Address == d.Contact }) {
		return fmt.Errorf("before attempt of %s: the contact is gone: %w", d.ID, ErrNoAccess)
	}

	return nil
}

// SendsFor reports whether the subscription sub still sends the delivery
// d: sub is the subscription of d, is active, sends to the sink of d, and
// has the principal of d as its CreatedBy. BeforeAttempt,
// Deliveries.ReadClaim and Deliveries.Redeliver apply it.
func SendsFor(sub Subscription, d Delivery) bool {
	// Defense in depth: the store keys each delivery by the scope ID and
	// checks this before each attempt. This check stays so that a delivery of
	// another ID never goes to the sink of the subscription, also when a
	// caller builds the delivery itself.
	return sub.ID != "" && sub.ID == d.Subscription && sub.Scope.SameID(d.Scope) &&
		sub.State == SubscriptionStateActive && sub.Sink == d.Sink && sub.CreatedBy == d.Principal
}

// Readers returns the principals of ids that can read the object of n, in
// the order of ids. A notice goes only to them.
func Readers(ctx context.Context, n Notification, ids []string, r Reader) ([]string, error) {
	var out []string

	for _, id := range ids {
		ok, err := r.CanRead(ctx, id, n)
		if err != nil {
			return nil, fmt.Errorf("notice %s for %s: %w", n.ID, id, err)
		}

		if ok {
			out = append(out, id)
		}
	}

	return out, nil
}

// Retry policy of a delivery.
const (
	// FirstRetry is the wait before the second attempt.
	FirstRetry = 30 * time.Second
	// MaxRetryWait caps the wait between two attempts that the server
	// chooses.
	MaxRetryWait = time.Hour
	// MaxAttempts caps the attempts of a delivery. After the last one,
	// the delivery is abandoned, and a person can deliver it again.
	MaxAttempts = 15
	// SuspendAfter is how long the deliveries of a subscription can fail
	// with no success before the dispatcher suspends it. It also caps the
	// wait that a receiver asks for.
	SuspendAfter = 24 * time.Hour
)

// RetryWait returns the wait before the attempt after attempt n: FirstRetry
// doubled for each attempt after the first, at most MaxRetryWait.
func RetryWait(n int) time.Duration {
	wait := FirstRetry
	for i := 1; i < n && wait < MaxRetryWait; i++ {
		wait *= 2
	}

	return min(wait, MaxRetryWait)
}

// RedeliverableAt returns the time from which a person can send the stopped
// delivery d again: the time it stopped plus the wait after its next manual
// redelivery. It returns false, and the zero time, for a delivery with no
// DeliveredAt: a time that starts at year 1 would let a person send the
// delivery again at once, so the caller refuses the delivery.
func RedeliverableAt(d Delivery) (time.Time, bool) {
	if d.DeliveredAt.IsZero() {
		return time.Time{}, false
	}

	return d.DeliveredAt.Add(RetryWait(d.Redeliveries + 1)), true
}

// RedeliveriesRemaining returns the number of manual redeliveries that the
// delivery d has left.
func RedeliveriesRemaining(d Delivery) int {
	return max(0, MaxAttempts-d.Redeliveries)
}

// TooSoonError is an ErrTooSoon with the wait until a stopped delivery can
// be sent again. Deliveries.Redeliver returns it.
type TooSoonError struct {
	Wait time.Duration
}

// Error returns the text of the error.
func (e *TooSoonError) Error() string {
	return fmt.Sprintf("%s: wait %s", ErrTooSoon, e.Wait)
}

// Unwrap returns ErrTooSoon.
func (e *TooSoonError) Unwrap() error { return ErrTooSoon }

// RetryAfterError is an ErrTemporary with the wait that the receiver asked
// for, for example in a Retry-After header. A Sender returns it, and
// RetryAt honors it.
type RetryAfterError struct {
	Wait time.Duration
}

// Error returns the text of the error.
func (e *RetryAfterError) Error() string {
	return fmt.Sprintf("%s: the receiver asks to wait %s", ErrTemporary, e.Wait)
}

// Unwrap returns ErrTemporary.
func (e *RetryAfterError) Unwrap() error { return ErrTemporary }

// ParseRetryAfter returns the wait that the Retry-After header value h
// asks for at now: a count of seconds, or an HTTP date. It caps the wait
// at SuspendAfter, and returns 0 for a date in the past. It returns false
// for a value that does not parse and for a negative count, so the
// dispatcher uses its own wait.
func ParseRetryAfter(h string, now time.Time) (time.Duration, bool) {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0, false
	}

	if h[0] >= '0' && h[0] <= '9' || h[0] == '-' || h[0] == '+' {
		return retrySeconds(h)
	}

	// The preferred layout of an HTTP date, and the two obsolete ones that
	// a receiver must accept.
	for _, layout := range []string{"Mon, 02 Jan 2006 15:04:05 GMT", time.RFC850, time.ANSIC} {
		if at, err := time.Parse(layout, h); err == nil {
			return min(max(at.Sub(now), 0), SuspendAfter), true
		}
	}

	return 0, false
}

// retrySeconds returns the wait of a Retry-After count of seconds h, up to
// SuspendAfter, and false for a sign or a value that does not parse.
func retrySeconds(h string) (time.Duration, bool) {
	if h[0] == '-' || h[0] == '+' {
		return 0, false
	}

	n, err := strconv.ParseUint(h, 10, 63)
	if errors.Is(err, strconv.ErrRange) {
		return SuspendAfter, true
	}

	if err != nil {
		return 0, false
	}

	if n > uint64(SuspendAfter/time.Second) {
		return SuspendAfter, true
	}

	return time.Duration(n) * time.Second, true
}

// RetryAt returns the time of the attempt after attempt n, which ended
// at the time at with the error err, and false when no attempt remains: after
// MaxAttempts, or after an error that is not ErrTemporary. The wait
// doubles from FirstRetry up to MaxRetryWait. When err is a
// RetryAfterError, the wait is at least the wait it asks for, up to
// SuspendAfter.
func RetryAt(n int, at time.Time, err error) (time.Time, bool) {
	if n >= MaxAttempts || !errors.Is(err, ErrTemporary) {
		return time.Time{}, false
	}

	wait := RetryWait(n)

	if ra, ok := errors.AsType[*RetryAfterError](err); ok {
		wait = max(wait, min(ra.Wait, SuspendAfter))
	}

	return at.Add(wait), true
}

// Classes of the error of an attempt, as a delivery stores it.
const (
	ClassRefused   = "refused"
	ClassPermanent = "permanent"
	ClassTemporary = "temporary"
)

// Class returns the class of the error of an attempt, the only error text
// that a delivery stores: ClassRefused for egress.ErrRefused, ClassPermanent
// for ErrPermanent, and ClassTemporary for every other error. The class
// never holds an address, the body of an answer or a secret.
func Class(err error) string {
	switch {
	case errors.Is(err, egress.ErrRefused):
		return ClassRefused
	case errors.Is(err, ErrPermanent):
		return ClassPermanent
	default:
		return ClassTemporary
	}
}

// Quiet returns the time to send a personal notice of severity s: now for
// a critical notice, and otherwise the next business moment of the
// calendar of the person. next is the NextBusinessMoment method of that
// calendar.
func Quiet(s Severity, now time.Time, next func(time.Time) (time.Time, error)) (time.Time, error) {
	if s >= SeverityCritical {
		return now, nil
	}

	at, err := next(now)
	if err != nil {
		return time.Time{}, fmt.Errorf("quiet hours: %w", err)
	}

	return at, nil
}

// SinkTestNotification returns the fixed notification of the test of the sink
// s: id is its ID and at its time. It says that it is a test, names the sink by
// its ID and holds no URL, secret or name. A person reads it in the chat or
// the receiver of the sink.
func SinkTestNotification(s Sink, id string, at time.Time) Notification {
	return Notification{
		ID:         id,
		Type:       SinkTest,
		Scope:      s.Scope,
		Object:     NotificationsObject(s.Scope),
		ObjectID:   s.ID,
		Subject:    "",
		Agent:      "",
		Severity:   SeverityInfo,
		Summary:    "This is a test message. No event happened. It checks the notification sink " + s.ID + ".",
		Links:      nil,
		Attributes: map[string]string{sinkAttribute: s.ID, "test": "true"},
		Recipients: nil,
		DedupeKey:  id,
		At:         at,
		Sequence:   0,
	}.Fit()
}

// validPrincipalID reports whether id has the shape of the stable ID of a
// principal: the prefix of ident.PrincipalPrefix and at least one more byte. The
// Reader looks a principal up by this ID, so a subject never matches it.
func validPrincipalID(id string) bool {
	return len(id) > len(ident.PrincipalPrefix) && strings.HasPrefix(id, ident.PrincipalPrefix)
}
