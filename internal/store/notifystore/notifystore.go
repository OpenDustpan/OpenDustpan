// Package notifystore holds the rules of the notification tables that the
// SQLite and PostgreSQL adapters share: the text form of the lists of a
// notification and of a filter, and the check of a stored row. A row is
// untrusted when it is read, because a backup, a restore or another version of
// the server can have written it.
package notifystore

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/notify"
)

// ErrCorrupt reports a stored row that does not pass the checks of its model.
// The adapters do not serve such a row.
var ErrCorrupt = errors.New("stored notification data is not valid")

// link is the stored form of a notify.Link.
type link struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	Kind  string `json:"kind"`
}

// recipient is the stored form of a notify.Recipient.
type recipient struct {
	Principal string `json:"principal,omitempty"`
	Group     string `json:"group,omitempty"`
	Admins    bool   `json:"admins,omitempty"`
}

// NotificationRow is a notification as the database holds it. Links,
// Attributes and Recipients are JSON text.
type NotificationRow struct {
	Scope      string
	ScopeName  string
	Sequence   int64
	ID         string
	Type       string
	Object     string
	ObjectID   string
	Subject    string
	Agent      string
	Severity   int64
	Summary    string
	Links      string
	Attributes string
	Recipients string
	DedupeKey  string
	AtMs       int64
}

// EncodeNotification returns the row of n for the sequence seq.
func EncodeNotification(n notify.Notification, seq int64) (NotificationRow, error) {
	links := make([]link, 0, len(n.Links))
	for _, l := range n.Links {
		links = append(links, link{Title: l.Title, URL: l.URL, Kind: string(l.Kind)})
	}

	recipients := make([]recipient, 0, len(n.Recipients))
	for _, r := range n.Recipients {
		recipients = append(recipients, recipient{Principal: r.Principal, Group: r.Group, Admins: r.Admins})
	}

	attrs := n.Attributes
	if attrs == nil {
		attrs = map[string]string{}
	}

	l, err := json.Marshal(links)
	if err != nil {
		return NotificationRow{}, fmt.Errorf("encode links: %w", err)
	}

	a, err := json.Marshal(attrs)
	if err != nil {
		return NotificationRow{}, fmt.Errorf("encode attributes: %w", err)
	}

	r, err := json.Marshal(recipients)
	if err != nil {
		return NotificationRow{}, fmt.Errorf("encode recipients: %w", err)
	}

	return NotificationRow{
		Scope: n.Scope.ID().String(), ScopeName: n.Scope.Name().String(),
		Sequence: seq, ID: n.ID, Type: string(n.Type), Object: n.Object,
		ObjectID: n.ObjectID, Subject: n.Subject, Agent: n.Agent, Severity: int64(n.Severity), Summary: n.Summary,
		Links: string(l), Attributes: string(a), Recipients: string(r), DedupeKey: n.DedupeKey,
		AtMs: n.At.UnixMilli(),
	}, nil
}

// Notification builds the notification of a stored row and checks it again
// with notify.Notification.Validate. It returns ErrCorrupt for a row that
// fails.
func Notification(r NotificationRow) (notify.Notification, error) {
	var (
		links      []link
		attrs      map[string]string
		recipients []recipient
	)

	for _, part := range []struct {
		text string
		into any
	}{{r.Links, &links}, {r.Attributes, &attrs}, {r.Recipients, &recipients}} {
		if err := json.Unmarshal([]byte(part.text), part.into); err != nil {
			return notify.Notification{}, fmt.Errorf("%w: notification %s: a list does not decode", ErrCorrupt, r.ID)
		}
	}

	n := notify.Notification{
		ID: r.ID, Type: notify.Type(r.Type), Scope: notify.StoredScope(r.Scope, r.ScopeName), Object: r.Object,
		ObjectID: r.ObjectID,
		Subject:  r.Subject, Agent: r.Agent, Severity: notify.Severity(r.Severity), Summary: r.Summary,
		Links: nil, Attributes: attrs, Recipients: nil, DedupeKey: r.DedupeKey,
		At: time.UnixMilli(r.AtMs).UTC(), Sequence: r.Sequence,
	}

	for _, l := range links {
		n.Links = append(n.Links, notify.Link{Title: l.Title, URL: l.URL, Kind: notify.LinkKind(l.Kind)})
	}

	for _, x := range recipients {
		n.Recipients = append(n.Recipients, notify.Recipient{Principal: x.Principal, Group: x.Group, Admins: x.Admins})
	}

	if len(attrs) == 0 {
		n.Attributes = nil
	}

	if err := n.Validate(); err != nil {
		return notify.Notification{}, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}

	return n, nil
}

// SubscriptionRow is a subscription as the database holds it. Types and
// Tools are JSON lists of text. Objects is a JSON list of objects with the
// fields kind, id and reference (see EntryRow).
type SubscriptionRow struct {
	ID          string
	Scope       string
	ScopeName   string
	SinkID      string
	Types       string
	Objects     string
	Tools       string
	MinSeverity int64
	State       string
	Reason      string
	CreatedBy   string
	Version     int64
}

// Filter is the text form of the type list, the object list and the tool
// list of a notify.Filter.
type Filter struct {
	Types   string
	Objects string
	Tools   string
}

// EntryRow is one object entry of a filter as the database holds it. ID is
// the stable ID of a unit or a collection. Reference is the label at the save,
// for people only.
type EntryRow struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	Reference string `json:"reference"`
}

// EncodeFilter returns the text form of the type list, the object list and
// the tool list of f. It never stores the missing mark of an entry.
func EncodeFilter(f notify.Filter) (Filter, error) {
	t, err := json.Marshal(nonNil(f.Types))
	if err != nil {
		return Filter{}, fmt.Errorf("encode filter types: %w", err)
	}

	entries := make([]EntryRow, 0, len(f.Objects))
	for _, e := range f.Objects {
		entries = append(entries, EntryRow{Kind: string(e.Kind()), ID: e.ID(), Reference: e.Reference()})
	}

	o, err := json.Marshal(entries)
	if err != nil {
		return Filter{}, fmt.Errorf("encode filter objects: %w", err)
	}

	tools, err := json.Marshal(nonNil(f.Tools))
	if err != nil {
		return Filter{}, fmt.Errorf("encode filter tools: %w", err)
	}

	return Filter{Types: string(t), Objects: string(o), Tools: string(tools)}, nil
}

// decodeEntries returns the object entries of the stored text. It returns
// ErrCorrupt for text that does not decode, and for an entry that
// notify.NewObjectEntry refuses: an entry with no ID, with a name in place of
// an ID, or with an unknown kind. A backup, a restore or another version can
// write the row, so the codec trusts no stored entry.
func decodeEntries(id, text string) ([]notify.ObjectEntry, error) {
	var rows []EntryRow

	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&rows); err != nil {
		return nil, fmt.Errorf("%w: subscription %s: the objects do not decode", ErrCorrupt, id)
	}

	if len(rows) == 0 {
		return nil, nil
	}

	out := make([]notify.ObjectEntry, 0, len(rows))

	for i, r := range rows {
		e, err := notify.NewObjectEntry(notify.EntryKind(r.Kind), r.ID)
		if err != nil {
			return nil, fmt.Errorf("%w: subscription %s: object entry %d: %w", ErrCorrupt, id, i, err)
		}

		if e, err = e.WithReference(r.Reference); err != nil {
			return nil, fmt.Errorf("%w: subscription %s: object entry %d: %w", ErrCorrupt, id, i, err)
		}

		out = append(out, e)
	}

	return out, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}

	return s
}

// Subscription builds the subscription of a stored row and checks it again
// with notify.Subscription.Validate. It returns ErrCorrupt for a row that
// fails.
func Subscription(r SubscriptionRow) (notify.Subscription, error) {
	var types, tools []string

	if err := json.Unmarshal([]byte(r.Types), &types); err != nil {
		return notify.Subscription{}, fmt.Errorf("%w: subscription %s: the types do not decode", ErrCorrupt, r.ID)
	}

	objects, err := decodeEntries(r.ID, r.Objects)
	if err != nil {
		return notify.Subscription{}, err
	}

	if err = json.Unmarshal([]byte(r.Tools), &tools); err != nil {
		return notify.Subscription{}, fmt.Errorf("%w: subscription %s: the tools do not decode", ErrCorrupt, r.ID)
	}

	if len(types) == 0 {
		types = nil
	}

	if len(tools) == 0 {
		tools = nil
	}

	s := notify.Subscription{
		ID: r.ID, Scope: notify.StoredScope(r.Scope, r.ScopeName), Sink: r.SinkID,
		Filter: notify.Filter{
			Types: types, Objects: objects, Tools: tools, MinSeverity: notify.Severity(r.MinSeverity),
		},
		State: notify.SubscriptionState(r.State), Reason: r.Reason, CreatedBy: r.CreatedBy, Version: r.Version,
	}

	if s.Version < 1 {
		return notify.Subscription{}, fmt.Errorf("%w: subscription %s: version %d", ErrCorrupt, s.ID, s.Version)
	}

	if err = s.Validate(); err != nil {
		return notify.Subscription{}, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}

	return s, nil
}

// DeliveryRow is a delivery as the database holds it. A time of 0 is the zero
// time.
type DeliveryRow struct {
	ID             string
	Scope          string
	ScopeName      string
	NotificationID string
	SubscriptionID string
	SinkID         string
	Contact        string
	Principal      string
	State          string
	Attempts       int64
	CreatedAtMs    int64
	Redeliveries   int64
	NextAtMs       int64
	LastError      string
	DeliveredAtMs  int64
	Owner          string
	LeaseUntilMs   int64
	Version        int64
}

// RedeliveryEntry returns e, the audit entry of a redelivery of d, with the
// change "sink": the stable ID of the sink that d goes to, from the stored
// delivery. It returns notify.ErrInvalid for a result that fails
// audit.Entry.Validate, which refuses a key that is there two times.
//
// Defense in depth: the service sets no change. This check stays, so that no
// caller can write another sink into the audit log.
func RedeliveryEntry(e audit.Entry, d notify.Delivery) (audit.Entry, error) {
	e.Changes = append(slices.Clone(e.Changes), audit.Change{
		Key: "sink", Old: nil, New: d.Sink, Layer: "", TakesEffect: "",
	})

	if err := e.Validate(); err != nil {
		return audit.Entry{}, fmt.Errorf("%w: audit entry of a redelivery: %w", notify.ErrInvalid, err)
	}

	return e, nil
}

// FenceDenial returns the denial entry of a write in scope that the store
// refused because the fence names another ID than the scope of the row. The
// entry names the actor, the action and the object of e, the audit entry of
// the write. A write with no audit entry (e is nil) is a write of the
// server, so the entry names the server as the actor and ActionStoreWrite on
// the notifications of the scope.
func FenceDenial(at time.Time, scope notify.Scope, e *audit.Entry) audit.Entry {
	d := notify.Denial{
		At:       at.UTC(),
		Scope:    scope,
		Actor:    history.ServerSubject,
		Action:   notify.ActionStoreWrite,
		Object:   notify.NotificationsObject(scope),
		ObjectID: "",
		Reason:   notify.ReasonFenceMismatch,
	}

	if e != nil {
		d.Actor, d.Action, d.Object, d.ObjectID = e.Subject, e.Action, e.Object, e.ObjectID
	}

	return d.Entry()
}

// Time returns the time of ms, or the zero time for 0.
func Time(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}

	return time.UnixMilli(ms).UTC()
}

// Millis returns the Unix milliseconds of t, or 0 for the zero time.
func Millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}

	return t.UnixMilli()
}

// Delivery builds the delivery of a stored row and checks it again with
// notify.Delivery.Validate. It returns ErrCorrupt for a row that fails.
func Delivery(r DeliveryRow) (notify.Delivery, error) {
	d := notify.Delivery{
		ID:           r.ID,
		Notification: r.NotificationID,
		Scope:        notify.StoredScope(r.Scope, r.ScopeName),
		Subscription: r.SubscriptionID,
		Sink:         r.SinkID,
		Contact:      r.Contact,
		Principal:    r.Principal,
		State:        notify.DeliveryState(r.State),
		Attempts: int(
			r.Attempts,
		),
		CreatedAt:    Time(r.CreatedAtMs),
		Redeliveries: int(r.Redeliveries),
		NextAt:       Time(r.NextAtMs),
		LastError:    r.LastError,
		DeliveredAt:  Time(r.DeliveredAtMs),
		Owner:        r.Owner,
		LeaseUntil:   Time(r.LeaseUntilMs),
		Version:      r.Version,
	}

	if err := d.Validate(); err != nil {
		return notify.Delivery{}, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}

	return d, nil
}

// StagedRow is a row of a notification table in a staged backup. An adapter
// reads it with Dest and checks it with Check, so the adapters of the two
// dialects share one check for each kind of row.
type StagedRow interface {
	// Dest returns the destinations of the columns of the row, in the order of
	// the staged query.
	Dest() []any
	// Check applies the rules of a stored row. It returns the ID of the row, and
	// ErrCorrupt when the row fails.
	Check() (string, error)
}

var (
	_ StagedRow = (*NotificationRow)(nil)
	_ StagedRow = (*SubscriptionRow)(nil)
	_ StagedRow = (*DeliveryRow)(nil)
)

// Dest implements StagedRow for the columns scope, scope_name, sequence, id,
// type, object, object_id, subject, agent, severity, summary, links,
// attributes, recipients, dedupe_key and at_ms.
func (r *NotificationRow) Dest() []any {
	return []any{
		&r.Scope, &r.ScopeName, &r.Sequence, &r.ID, &r.Type, &r.Object, &r.ObjectID, &r.Subject, &r.Agent,
		&r.Severity, &r.Summary, &r.Links, &r.Attributes, &r.Recipients, &r.DedupeKey, &r.AtMs,
	}
}

// Check implements StagedRow.
func (r *NotificationRow) Check() (string, error) {
	_, err := Notification(*r)

	return r.ID, err
}

// Dest implements StagedRow for the columns id, scope, scope_name, sink_id,
// types, objects, tools, min_severity, state, reason, created_by and version.
func (r *SubscriptionRow) Dest() []any {
	return []any{
		&r.ID, &r.Scope, &r.ScopeName, &r.SinkID, &r.Types, &r.Objects, &r.Tools, &r.MinSeverity, &r.State,
		&r.Reason, &r.CreatedBy, &r.Version,
	}
}

// Check implements StagedRow.
func (r *SubscriptionRow) Check() (string, error) {
	_, err := Subscription(*r)

	return r.ID, err
}

// Dest implements StagedRow for the columns id, scope, scope_name,
// notification_id, subscription_id, sink_id, contact, principal, state,
// attempts, created_at_ms, redeliveries, next_at_ms, last_error,
// delivered_at_ms, owner, lease_until_ms and version.
func (r *DeliveryRow) Dest() []any {
	return []any{
		&r.ID, &r.Scope, &r.ScopeName, &r.NotificationID, &r.SubscriptionID, &r.SinkID, &r.Contact, &r.Principal,
		&r.State, &r.Attempts, &r.CreatedAtMs, &r.Redeliveries, &r.NextAtMs, &r.LastError, &r.DeliveredAtMs,
		&r.Owner, &r.LeaseUntilMs, &r.Version,
	}
}

// Check implements StagedRow.
func (r *DeliveryRow) Check() (string, error) {
	_, err := Delivery(*r)

	return r.ID, err
}

// FilterUnitRow is what a store reads of a unit for a notification filter.
type FilterUnitRow struct {
	Namespace    string
	Tool         string
	Name         string
	UnitID       string
	CollectionID string
}

// FilterUnit builds the unit of a stored row that the store read for the ID
// id. It returns ErrCorrupt for a row of another ID, of a tool that a filter
// cannot select, or with a collection ID that is not one.
//
// Defense in depth: the query reads the row by this ID and by the namespace
// ID of the scope. These checks stay so that a row that another version or a
// restore wrote never decides a match.
func FilterUnit(id string, r FilterUnitRow) (notify.FilterUnit, error) {
	switch {
	case r.UnitID != id || !notify.ValidUnitID(r.UnitID):
		return notify.FilterUnit{}, fmt.Errorf("%w: the unit row of %s has another ID", ErrCorrupt, id)
	case !slices.Contains(notify.FilterTools(), r.Tool):
		return notify.FilterUnit{}, fmt.Errorf("%w: the unit %s has an unknown tool", ErrCorrupt, id)
	case r.CollectionID != "" && !notify.ValidCollectionID(r.CollectionID):
		return notify.FilterUnit{}, fmt.Errorf("%w: the collection of the unit %s has no valid ID", ErrCorrupt, id)
	}

	return notify.FilterUnit{
		ID: r.UnitID, Tool: r.Tool, Reference: r.Tool + ":" + r.Namespace + "/" + r.Name,
		CollectionID: r.CollectionID,
	}, nil
}

// FilterLookup returns ErrInvalid for the server scope, and ErrNotFound for an
// ID that check refuses, before a store reads a row: a unit or a collection
// of a filter is always in a namespace, and an ID of another grammar names
// none.
//
// Defense in depth: the service and the router check the grammar of the ID
// too. This check stays so that a new caller cannot send a name to the query.
func FilterLookup(scope notify.Scope, id string, check func(string) bool) error {
	if scope.IsServer() {
		return fmt.Errorf("%w: the server scope has no units or collections", notify.ErrInvalid)
	}

	if !check(id) {
		return fmt.Errorf("filter object %s: %w", ident.Echo(id), notify.ErrNotFound)
	}

	return nil
}
