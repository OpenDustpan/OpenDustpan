package issuercarry

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/internal/store/runnercarry"
	"opendustpan.org/opendustpan/pkg/profile"
)

// The columns that the swap copies. A test of each adapter compares them with
// the schema, because the copy loses a column that they do not name.
const (
	KeyColumns = "namespace_id, id, state, public_key, sealed, created_at_ms, activated_at_ms, retired_at_ms," +
		" deleted_at_ms"
	DataKeyColumns = "namespace, stack_id, wrapper_id, ciphertext, created_at_ms"
)

// keyScope is the scope of the data key that seals the private keys of a
// namespace. It is the scope of the issuer service.
const keyScope = "issuer"

// ErrUnread reports that the server cannot read the keys before the swap: a
// table is missing or its content is damaged. An adapter wraps it only for
// these errors. Every other error, for example a lock or a lost connection,
// must stop the restore, because a new try can read the keys.
var ErrUnread = errors.New("the keys before the restore are not readable")

// Database is the database of the swap transaction.
type Database interface {
	runnercarry.Database
	// Attempt runs fn. When fn fails, it undoes what fn wrote and leaves the
	// transaction usable. It returns the error of fn, and wraps ErrUnread for a
	// missing table or damaged content.
	Attempt(ctx context.Context, fn func() error) error
}

// Apply reads the keys of both sides, decides the changes and writes them into
// s.Restored. It returns the plan, so the adapter can append one audit entry
// for each change. nowMs is the time of the database.
func Apply(ctx context.Context, db Database, s runnercarry.Schemas, nowMs int64) (Plan, error) {
	fresh, err := runnercarry.Fresh(ctx, db, s)
	if err != nil {
		return Plan{}, fmt.Errorf("read the history of the installation: %w", err)
	}

	all, err := namespaces(ctx, db, s)
	if err != nil {
		return Plan{}, err
	}

	err = keysOf(ctx, db, s.Restored, all, func(n *Namespace, k Key) { n.Backup = append(n.Backup, k) })
	if err != nil {
		return Plan{}, err
	}

	if fresh {
		return Decide(Input{Namespaces: all, Fresh: true, Unread: false}), nil
	}

	var plan Plan

	// The copy of the rows can meet damaged content too, so it is part of the
	// attempt.
	err = db.Attempt(ctx, func() error {
		readErr := keysOf(ctx, db, s.Before, all, func(n *Namespace, k Key) { n.Before = append(n.Before, k) })
		if readErr != nil {
			return readErr
		}

		plan = Decide(Input{Namespaces: all, Fresh: false, Unread: false})

		return write(ctx, db, s, plan, nowMs)
	})
	if err == nil {
		return plan, nil
	}

	if !errors.Is(err, ErrUnread) {
		return Plan{}, err
	}

	plan = Decide(Input{Namespaces: all, Fresh: false, Unread: true})

	if err := write(ctx, db, s, plan, nowMs); err != nil {
		return Plan{}, err
	}

	return plan, nil
}

// namespaces returns the namespaces of the restored data. A namespace of the
// data before the swap is the same one only when its ID and its name are the
// same: the name is part of the scope that seals the private keys.
func namespaces(ctx context.Context, db runnercarry.Database, s runnercarry.Schemas) ([]Namespace, error) {
	text := "SELECT r.id, r.name, CASE WHEN b.id IS NULL THEN 0 ELSE 1 END," +
		" CASE WHEN b.primary_installation <> r.primary_installation THEN 1 ELSE 0 END" +
		" FROM " + s.Restored + ".namespaces r LEFT JOIN " + s.Before + ".namespaces b" +
		" ON b.id = r.id AND b.name = r.name ORDER BY r.id"

	var out []Namespace

	err := db.Read(ctx, text, func(scan func(dest ...any) error) error {
		var (
			id, name    string
			held, moved int64
		)

		if err := scan(&id, &name, &held, &moved); err != nil {
			return err
		}

		out = append(out, Namespace{
			ID: id, Name: name, Held: held != 0, Moved: moved != 0, Backup: nil, Before: nil,
		})

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the restored namespaces: %w", err)
	}

	return out, nil
}

// keysOf calls add for each key of schema that belongs to a namespace of all.
func keysOf(
	ctx context.Context, db runnercarry.Database, schema string, all []Namespace, add func(n *Namespace, k Key),
) error {
	index := make(map[string]int, len(all))
	for i := range all {
		index[all[i].ID] = i
	}

	text := "SELECT namespace_id, id, state FROM " + schema + ".issuer_keys ORDER BY namespace_id, id"

	err := db.Read(ctx, text, func(scan func(dest ...any) error) error {
		var ns, id, state string

		if err := scan(&ns, &id, &state); err != nil {
			return err
		}

		if i, ok := index[ns]; ok {
			add(&all[i], Key{ID: id, State: profile.KeyState(state)})
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("read the issuer keys of %s: %w", schema, err)
	}

	return nil
}

// write writes plan into the restored rows. It first ends each key of the
// backup, so a key that the data before the swap does not hold stays as a
// deleted key in the history of the namespace.
func write(ctx context.Context, db runnercarry.Database, s runnercarry.Schemas, plan Plan, nowMs int64) error {
	// SUBSTR with the length 0 is the empty value of the type in both dialects.
	// SQLite gives NULL for it when the value is empty already.
	end := "UPDATE " + s.Restored + ".issuer_keys SET state = 'deleted'," +
		" sealed = CASE WHEN LENGTH(sealed) = 0 THEN sealed ELSE SUBSTR(sealed, 1, 0) END," +
		" deleted_at_ms = ? WHERE namespace_id = ? AND state <> 'deleted'"
	forget := "UPDATE " + s.Restored + ".issuer_settings SET copy_check = '' WHERE namespace_id = ?"

	for _, id := range slices.Concat(plan.End, plan.Keep) {
		if err := db.Run(ctx, end, nowMs, id); err != nil {
			return fmt.Errorf("end the issuer keys of namespace %s: %w", id, err)
		}

		if err := db.Run(ctx, forget, id); err != nil {
			return fmt.Errorf("drop the copy check of namespace %s: %w", id, err)
		}
	}

	steps := keepSteps(s)

	for _, id := range plan.Keep {
		for _, text := range steps {
			if err := db.Run(ctx, text, id); err != nil {
				return fmt.Errorf("keep the issuer keys of namespace %s: %w", id, err)
			}
		}
	}

	return nil
}

// keepSteps returns the statements that put the keys of one namespace from
// before the swap in the place of its restored keys. Each takes the ID of the
// namespace.
func keepSteps(s runnercarry.Schemas) []string {
	const scope = "stack_id = '" + keyScope + "' AND namespace = "

	name := "(SELECT n.name FROM " + s.Restored + ".namespaces n WHERE n.id = ?)"

	return []string{
		"DELETE FROM " + s.Restored + ".issuer_keys WHERE namespace_id = ? AND EXISTS (SELECT 1 FROM " + s.Before +
			".issuer_keys b WHERE b.namespace_id = issuer_keys.namespace_id AND b.id = issuer_keys.id)",
		"INSERT INTO " + s.Restored + ".issuer_keys (" + KeyColumns + ") SELECT " + KeyColumns + " FROM " + s.Before +
			".issuer_keys WHERE namespace_id = ?",
		// The copy check names the keys that a copied key set holds, so it belongs
		// to the keys. It also names its issuer URL, so it does not count for a
		// backup with another issuer URL.
		"UPDATE " + s.Restored + ".issuer_settings SET copy_check = COALESCE((SELECT b.copy_check FROM " + s.Before +
			".issuer_settings b WHERE b.namespace_id = issuer_settings.namespace_id), '') WHERE namespace_id = ?",
		// The data key that seals the private keys goes with them.
		"DELETE FROM " + s.Restored + ".secret_keys WHERE " + scope + name + " AND EXISTS (SELECT 1 FROM " + s.Before +
			".secret_keys b WHERE b.namespace = secret_keys.namespace AND b.stack_id = secret_keys.stack_id)",
		"INSERT INTO " + s.Restored + ".secret_keys (" + DataKeyColumns + ") SELECT " + DataKeyColumns + " FROM " +
			s.Before + ".secret_keys WHERE " + scope + name,
	}
}
