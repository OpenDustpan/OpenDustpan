// Package outputsharestore holds the part of the SQL adapters of
// outputshare.Store that does not depend on the dialect: the checks before a
// write, the flow of a write over a small transaction port, the conversion of
// a stored row to a rule, and the arguments of the cover query of Find. Each
// dialect keeps its own queries and its own transaction.
package outputsharestore

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// The kinds of object that a rule names, as the table stores them.
const (
	KindUnit       = "unit"
	KindCollection = "collection"
	KindNamespace  = "namespace"
)

// Row is one rule row with the names that the stable IDs of its producer have
// now. The consumer stays an ID. The fields
// and their order are those of the rows that sqlc makes for the queries of
// each dialect, so each adapter converts its row type to Row directly.
// SharesEachPlain is 0 or 1. Outputs holds the outputs that the rule names, as
// storedSelection reads them.
type Row struct {
	ID                     string
	ProducerKind           string
	ProducerID             string
	ConsumerKind           string
	ConsumerNamespace      string
	ConsumerID             string
	CreatedBy              string
	CreatedAtMs            int64
	SharesEachPlain        int64
	Version                int64
	Outputs                string
	ProducerUnitTool       string
	ProducerUnitName       string
	ProducerCollectionName string
}

// Insert is the columns of a new rule row.
type Insert struct {
	Namespace         string
	ID                string
	ProducerKind      string
	ProducerID        string
	ConsumerKind      string
	ConsumerNamespace string
	ConsumerID        string
	CreatedBy         string
	CreatedAtMs       int64
	SharesEachPlain   int64
}

// Output is one output that a rule names.
type Output struct {
	Namespace string
	RuleID    string
	Name      string
	Secret    bool
}

// Key is a producer as the queries take it.
type Key struct {
	Namespace namespace.Name
	Kind      string
	ID        string
}

// ProducerKey checks the producer of a Get, a List or a Delete and returns its
// key. A unit and a collection need their stable ID. Any other object is
// invalid.
func ProducerKey(producer identity.Object) (Key, error) {
	ns := producer.Namespace()

	if _, err := namespace.ParseName(ns.String()); err != nil {
		return Key{}, fmt.Errorf("%w: the namespace of the producer", outputshare.ErrInvalid)
	}

	switch {
	case producer.IsPrincipal() || producer.IsCaller() || producer.IsServer():
		return Key{}, fmt.Errorf("%w: the producer is not a unit, a collection or a namespace", outputshare.ErrInvalid)
	case producer.IsUnit():
		if producer.UnitID() == "" {
			return Key{}, fmt.Errorf("%w: the producer unit has no stable ID", outputshare.ErrInvalid)
		}

		return Key{Namespace: ns, Kind: KindUnit, ID: producer.UnitID()}, nil
	case producer.IsCollection():
		if producer.CollectionID() == "" {
			return Key{}, fmt.Errorf("%w: the producer collection has no stable ID", outputshare.ErrInvalid)
		}

		return Key{Namespace: ns, Kind: KindCollection, ID: producer.CollectionID()}, nil
	case producer.IsNamespace():
		return Key{Namespace: ns, Kind: KindNamespace, ID: ""}, nil
	default:
		return Key{}, fmt.Errorf("%w: the producer is not a unit, a collection or a namespace", outputshare.ErrInvalid)
	}
}

// CheckKeyID returns ErrInvalid when id is not a rule ID.
func CheckKeyID(id outputshare.ID) error {
	return id.Validate()
}

// Lookup resolves the objects of the producer namespace inside the
// transaction of a write.
type Lookup interface {
	// UnitExists reports whether the namespace holds a unit with the stable ID.
	UnitExists(ctx context.Context, ns namespace.Name, id string) (bool, error)
	// CollectionExists reports whether the namespace holds a collection with
	// the stable ID.
	CollectionExists(ctx context.Context, ns namespace.Name, id string) (bool, error)
	// UnitID returns the stable ID of the unit, and false when the namespace
	// holds no such unit.
	UnitID(ctx context.Context, ns namespace.Name, tool, name string) (string, bool, error)
	// CollectionID returns the stable ID of the collection with the key, and
	// false when the namespace holds no such collection.
	CollectionID(ctx context.Context, ns namespace.Name, nameKey string) (string, bool, error)
	// Count returns the number of rules of the producer.
	Count(ctx context.Context, k Key) (int64, error)
	// Insert writes the row and returns the number of rows written.
	Insert(ctx context.Context, row Insert) (int64, error)
	// InsertOutput writes one output that a rule names.
	InsertOutput(ctx context.Context, out Output) error
}

// CheckPut runs the checks of Put that need no transaction: the validity of
// the rule, the fence and the audit entry. It returns the row to write.
func CheckPut(r outputshare.Rule, fence namespace.Fence, e audit.Entry) (Insert, error) {
	// Defense in depth: the service validates the rule too. This check stays
	// so that a new caller of the store cannot write a rule that names a
	// principal, a whole other namespace or an object with no stable ID. It
	// does not rely on the service or on the handler.
	if err := r.Validate(); err != nil {
		return Insert{}, fmt.Errorf("put sharing rule: %w", err)
	}

	// Defense in depth: the fence check of the transaction compares the
	// failover version of the namespace of the fence only. This check stays so
	// that a rule of one namespace cannot be written under the fence of
	// another namespace.
	if fence.Namespace != r.Producer.Namespace() {
		return Insert{}, fmt.Errorf("%w: the rule names %q, the fence names %q",
			namespace.ErrFenced, r.Producer.Namespace(), fence.Namespace)
	}

	if e.At.IsZero() {
		return Insert{}, fmt.Errorf("%w: the audit entry has no time", outputshare.ErrInvalid)
	}

	producer, err := ProducerKey(r.Producer)
	if err != nil {
		return Insert{}, err
	}

	row := Insert{
		Namespace:         producer.Namespace.String(),
		ID:                string(r.ID),
		ProducerKind:      producer.Kind,
		ProducerID:        producer.ID,
		ConsumerKind:      string(r.Consumer.Kind),
		ConsumerNamespace: r.Consumer.Namespace.String(),
		ConsumerID:        r.Consumer.ID,
		CreatedBy:         r.CreatedBy,
		CreatedAtMs:       e.At.UnixMilli(),
		SharesEachPlain:   eachPlain(r.Shares),
	}

	return row, nil
}

// Put runs the part of Put that needs the transaction: it checks that each
// object of the producer namespace that the rule names exists under its
// stable ID, counts the rules of the producer and writes the row.
func Put(ctx context.Context, tx Lookup, r outputshare.Rule, row Insert) error {
	if err := checkObject(ctx, tx, r.Producer); err != nil {
		return err
	}

	// Defense in depth: refuse a foreign ID before looking up any consumer.
	// CheckPut (through Rule.Validate), the rule service, the handler and the
	// SQL CHECK constraint refuse such a rule too; this check stays so that a
	// caller that skips CheckPut cannot make Put look up another namespace.
	if r.CrossNamespace() {
		return fmt.Errorf("%w: consumer outside the producer namespace", outputshare.ErrInvalid)
	}
	if err := checkConsumer(ctx, tx, r.Consumer); err != nil {
		return err
	}

	key := Key{Namespace: namespace.Name(row.Namespace), Kind: row.ProducerKind, ID: row.ProducerID}

	count, err := tx.Count(ctx, key)
	if err != nil {
		return fmt.Errorf("count the sharing rules of the producer: %w", err)
	}

	if count >= outputshare.MaxRulesPerProducer {
		return fmt.Errorf("%w: the producer has %d rules", outputshare.ErrLimit, outputshare.MaxRulesPerProducer)
	}

	n, err := tx.Insert(ctx, row)
	if err != nil {
		return fmt.Errorf("insert sharing rule: %w", err)
	}

	if n == 0 {
		return outputshare.ErrAlreadyExists
	}

	return insertOutputs(ctx, tx, key, r.ID, r.Shares)
}

// eachPlain returns the column value of s.SharesEachPlain.
func eachPlain(s outputshare.Selection) int64 {
	if s.SharesEachPlain() {
		return 1
	}

	return 0
}

// outputWriter writes the outputs that a rule names.
type outputWriter interface {
	InsertOutput(ctx context.Context, out Output) error
}

// insertOutputs writes each output that the rule id of the producer k names.
func insertOutputs(ctx context.Context, tx outputWriter, k Key, id outputshare.ID, s outputshare.Selection) error {
	write := func(names []string, secret bool) error {
		for _, name := range names {
			out := Output{Namespace: k.Namespace.String(), RuleID: string(id), Name: name, Secret: secret}
			if err := tx.InsertOutput(ctx, out); err != nil {
				return fmt.Errorf("insert an output of the sharing rule: %w", err)
			}
		}

		return nil
	}

	if err := write(s.Plain(), false); err != nil {
		return err
	}

	return write(s.Secret(), true)
}

// CheckDelete runs the checks of Delete that need no transaction. It returns the
// key of the producer.
func CheckDelete(r outputshare.Removal, fence namespace.Fence) (Key, error) {
	key, err := ProducerKey(r.Producer)
	if err != nil {
		return Key{}, err
	}

	if idErr := CheckKeyID(r.ID); idErr != nil {
		return Key{}, idErr
	}

	if r.Version < 1 {
		return Key{}, fmt.Errorf("%w: the version is not 1 or more", outputshare.ErrInvalid)
	}

	// Defense in depth: the fence check of the transaction compares the
	// failover version only. This check stays so that a rule of one namespace
	// cannot change under the fence of another namespace.
	if fence.Namespace != key.Namespace {
		return Key{}, fmt.Errorf("%w: the rule names %q, the fence names %q",
			namespace.ErrFenced, key.Namespace, fence.Namespace)
	}

	return key, nil
}

// NotDeleted says why a delete at a version removed no rule: ErrConflict when the
// producer has the rule at another version, and ErrNotFound when it has no such
// rule.
func NotDeleted(ctx context.Context, tx Replacer, key Key, id outputshare.ID) error {
	if _, err := tx.Rule(ctx, key, id); err != nil {
		return err
	}

	return outputshare.ErrConflict
}

// CheckReplace runs the checks of Replace that need no transaction. It returns
// the key of the producer.
func CheckReplace(c outputshare.Change, fence namespace.Fence, e audit.Entry) (Key, error) {
	key, err := CheckDelete(outputshare.Removal{Producer: c.Producer, ID: c.ID, Version: c.Version}, fence)
	if err != nil {
		return Key{}, err
	}

	// Defense in depth: the service checks the selection too. This check stays
	// so that a new caller of the store cannot write a rule that shares nothing.
	if sErr := c.Shares.Validate(); sErr != nil {
		return Key{}, fmt.Errorf("replace sharing rule: %w", sErr)
	}

	if e.At.IsZero() {
		return Key{}, fmt.Errorf("%w: the audit entry has no time", outputshare.ErrInvalid)
	}

	return key, nil
}

// Update is the write of the selection column of one rule.
type Update struct {
	SharesEachPlain int64
	Namespace       string
	ID              string
	ProducerKind    string
	ProducerID      string
	Version         int64
}

// Replacer changes the outputs of a rule inside the transaction of a write.
type Replacer interface {
	outputWriter
	// Rule returns the rule id of the producer. ErrNotFound when the producer
	// has no such rule, and for a row that is not valid.
	Rule(ctx context.Context, k Key, id outputshare.ID) (outputshare.Rule, error)
	// Update writes the selection column and adds 1 to the version of the row
	// at the version of u. It returns the number of rows written.
	Update(ctx context.Context, u Update) (int64, error)
	// DeleteOutputs removes each output that the rule names.
	DeleteOutputs(ctx context.Context, k Key, id outputshare.ID) error
}

// Replace runs the part of Replace that needs the transaction and returns the
// new rule.
func Replace(ctx context.Context, tx Replacer, key Key, c outputshare.Change) (outputshare.Rule, error) {
	if _, err := tx.Rule(ctx, key, c.ID); err != nil {
		return outputshare.Rule{}, err
	}

	// The version is a condition of the write, so of two writers that read the
	// same version only one changes the rule.
	n, err := tx.Update(ctx, Update{
		SharesEachPlain: eachPlain(c.Shares),
		Namespace:       key.Namespace.String(),
		ID:              string(c.ID),
		ProducerKind:    key.Kind,
		ProducerID:      key.ID,
		Version:         c.Version,
	})
	if err != nil {
		return outputshare.Rule{}, fmt.Errorf("update sharing rule: %w", err)
	}

	if n == 0 {
		return outputshare.Rule{}, outputshare.ErrConflict
	}

	if err = tx.DeleteOutputs(ctx, key, c.ID); err != nil {
		return outputshare.Rule{}, fmt.Errorf("delete the outputs of the sharing rule: %w", err)
	}

	if insertErr := insertOutputs(ctx, tx, key, c.ID, c.Shares); insertErr != nil {
		return outputshare.Rule{}, insertErr
	}

	return tx.Rule(ctx, key, c.ID)
}

// checkConsumer returns ErrUnknownObject unless the unit or the collection that
// c names exists in its namespace under that stable ID. A namespace consumer
// needs no check: the fence names it.
func checkConsumer(ctx context.Context, tx Lookup, c outputshare.Consumer) error {
	var (
		found bool
		err   error
	)

	switch c.Kind {
	case outputshare.ConsumerUnit:
		found, err = tx.UnitExists(ctx, c.Namespace, c.ID)
	case outputshare.ConsumerCollection:
		found, err = tx.CollectionExists(ctx, c.Namespace, c.ID)
	case outputshare.ConsumerNamespace:
		// A namespace consumer needs no check.
		return nil
	default:
		// Defense in depth: Rule.Validate refuses any other kind. This branch
		// stays so that a new kind fails closed here too.
		return fmt.Errorf("%w: the consumer kind", outputshare.ErrInvalid)
	}

	if err != nil {
		return fmt.Errorf("look up the consumer of the sharing rule: %w", err)
	}

	if !found {
		return outputshare.ErrUnknownObject
	}

	return nil
}

// checkObject returns ErrUnknownObject unless the unit or the collection o of
// a namespace exists and its name and its stable ID point to the same object.
// A namespace needs no check: the fence names it.
func checkObject(ctx context.Context, tx Lookup, o identity.Object) error {
	switch {
	case o.IsUnit():
		id, found, err := tx.UnitID(ctx, o.Namespace(), o.Tool(), o.UnitName())
		if err != nil {
			return fmt.Errorf("look up the unit of the sharing rule: %w", err)
		}

		if !found || id != o.UnitID() {
			return outputshare.ErrUnknownObject
		}
	case o.IsCollection():
		id, found, err := tx.CollectionID(ctx, o.Namespace(), strings.ToLower(o.CollectionName()))
		if err != nil {
			return fmt.Errorf("look up the collection of the sharing rule: %w", err)
		}

		if !found || id != o.CollectionID() {
			return outputshare.ErrUnknownObject
		}
	default:
		// A namespace needs no check.
	}

	return nil
}

// ErrDangling reports a row whose producer unit or collection has no name
// now. A reader leaves such a row out, so it matches nothing.
var ErrDangling = errors.New("sharing rule names an object that no longer exists")

// Rule converts a stored row of the namespace ns to a rule. The row names its
// producer by the name that its stable ID has now. The consumer is the stable
// ID as stored. It returns an error for a row that fails Validate and for a
// row whose producer no longer exists, so a caller leaves such a row out.
func (row Row) Rule(ns namespace.Name) (outputshare.Rule, error) {
	producer, err := row.producer(ns)
	if err != nil {
		return outputshare.Rule{}, err
	}

	cns, err := namespace.ParseName(row.ConsumerNamespace)
	if err != nil {
		return outputshare.Rule{}, fmt.Errorf("%w: consumer namespace", outputshare.ErrInvalid)
	}

	shares, err := storedSelection(row.SharesEachPlain, row.Outputs)
	if err != nil {
		return outputshare.Rule{}, err
	}

	// Defense in depth: the CHECK of the column refuses such a version too.
	// This check stays so that a restored row never gives a version that no
	// writer can name.
	if row.Version < 1 {
		return outputshare.Rule{}, fmt.Errorf("%w: the stored version", outputshare.ErrInvalid)
	}

	r := outputshare.Rule{
		CreatedAt: time.UnixMilli(row.CreatedAtMs).UTC(),
		ID:        outputshare.ID(row.ID),
		CreatedBy: row.CreatedBy,
		Producer:  producer,
		Consumer: outputshare.Consumer{
			Kind:      outputshare.ConsumerKind(row.ConsumerKind),
			Namespace: cns,
			ID:        row.ConsumerID,
		},
		Shares:  shares,
		Version: row.Version,
	}

	// Defense in depth: the CHECK constraints of the table refuse a row of the
	// wrong shape, and Put validates each rule. This check stays so that a row
	// of another version or a restored backup never reads as a rule.
	if err := r.Validate(); err != nil {
		return outputshare.Rule{}, err
	}

	return r, nil
}

// storedSelection reads the selection of a stored rule. Each output of text is
// "p" for a plain output or "s" for a secret one, and then the bytes of the name
// in hexadecimal. A comma is between two outputs. So a name of a damaged row
// arrives with its own bytes, and the checks of outputshare.Selection refuse it.
func storedSelection(sharesEachPlain int64, text string) (outputshare.Selection, error) {
	var plain, secret []string

	if text != "" {
		for part := range strings.SplitSeq(text, ",") {
			if part == "" {
				return outputshare.Selection{}, fmt.Errorf("%w: a stored output", outputshare.ErrInvalid)
			}

			name, err := hex.DecodeString(part[1:])
			if err != nil {
				return outputshare.Selection{}, fmt.Errorf("%w: a stored output name", outputshare.ErrInvalid)
			}

			switch part[0] {
			case 'p':
				plain = append(plain, string(name))
			case 's':
				secret = append(secret, string(name))
			default:
				return outputshare.Selection{}, fmt.Errorf("%w: a stored output mark", outputshare.ErrInvalid)
			}
		}
	}

	switch {
	case sharesEachPlain == 0:
		return outputshare.OnlyNamed(plain, secret)
	case sharesEachPlain == 1 && len(plain) == 0:
		return outputshare.EachPlain(secret)
	default:
		return outputshare.Selection{}, fmt.Errorf("%w: the stored selection", outputshare.ErrInvalid)
	}
}

func (row Row) producer(ns namespace.Name) (identity.Object, error) {
	switch row.ProducerKind {
	case KindUnit:
		if row.ProducerUnitName == "" {
			return identity.Object{}, ErrDangling
		}

		o, err := identity.UnitObject(row.ProducerUnitTool, ns, row.ProducerUnitName)
		if err != nil {
			return identity.Object{}, fmt.Errorf("%w: producer unit", outputshare.ErrInvalid)
		}

		return o.WithUnitID(row.ProducerID), nil
	case KindCollection:
		if row.ProducerCollectionName == "" {
			return identity.Object{}, ErrDangling
		}

		return identity.CollectionObject(ns, row.ProducerCollectionName).WithCollectionID(row.ProducerID), nil
	case KindNamespace:
		return identity.NamespaceObject(ns), nil
	default:
		return identity.Object{}, fmt.Errorf("%w: producer kind", outputshare.ErrInvalid)
	}
}

// CoverArgs are the arguments of the cover query of Find.
type CoverArgs struct {
	Namespace            string
	ProducerUnitID       string
	ProducerCollectionID string
	ConsumerNamespace    string
	ConsumerUnitID       string
	ConsumerCollectionID string
}

// FindArgs checks the producer and the consumer of Find and returns the
// arguments of the cover query and the namespace of the producer.
//
// A producer unit with no stable ID is one that the adapter could not
// resolve. It gets the same query with an empty namespace, which matches no
// row, so the caller gets ErrNoRule after the same work as for a known unit.
func FindArgs(producer, consumer outputshare.Placement) (CoverArgs, namespace.Name, error) {
	unresolved := producer.Unit.IsUnit() && producer.Unit.UnitID() == ""

	if !unresolved {
		if err := producer.Validate(); err != nil {
			return CoverArgs{}, "", err
		}
	}

	if err := consumer.Validate(); err != nil {
		return CoverArgs{}, "", err
	}

	ns := producer.Unit.Namespace()

	if _, err := namespace.ParseName(ns.String()); err != nil {
		return CoverArgs{}, "", fmt.Errorf("%w: the namespace of the producer", outputshare.ErrInvalid)
	}

	args := CoverArgs{
		Namespace:            ns.String(),
		ProducerUnitID:       producer.Unit.UnitID(),
		ProducerCollectionID: producer.Collection.CollectionID(),
		ConsumerNamespace:    consumer.Unit.Namespace().String(),
		ConsumerUnitID:       consumer.Unit.UnitID(),
		ConsumerCollectionID: consumer.Collection.CollectionID(),
	}

	if unresolved || ns != consumer.Unit.Namespace() {
		args.Namespace = ""
	}

	return args, ns, nil
}

// RemovedKey is the key of the audit change that lists the sharing rules that
// the purge of a unit or the delete of a collection removed.
const RemovedKey = "output-sharing-rules"

// maxListedRemoved bounds the rules that one change lists, so that an entry
// never grows without a bound.
const maxListedRemoved = 1000

// RemovedChange returns the audit change that lists the removed rules, one
// "namespace/ruleID" on each line, and false when the purge removed none. The
// removal is an automatic action: this change is its record, so a rule never
// disappears without a trace. A list longer than the bound ends with the count
// of the rules that it leaves out.
func RemovedChange(removed []string) (audit.Change, bool) {
	if len(removed) == 0 {
		return audit.Change{Key: "", Old: nil, New: "", Layer: "", TakesEffect: ""}, false
	}

	listed := removed
	if len(listed) > maxListedRemoved {
		listed = listed[:maxListedRemoved]
	}

	text := strings.Join(listed, "\n")
	if left := len(removed) - len(listed); left > 0 {
		text += fmt.Sprintf("\n(%d more)", left)
	}

	return audit.Change{Key: RemovedKey, Old: &text, New: "", Layer: "", TakesEffect: ""}, true
}
