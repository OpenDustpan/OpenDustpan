package profiletest_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

const (
	attachAction = identity.ActionProfileAttach
	manageUnit   = identity.ActionUnitManage
)

// jobWorld is a unit with attachments, and the principals of the authorities.
type jobWorld struct {
	profile.Attachments

	covers []profile.Attachment
	// gone holds each stable ID with no live principal.
	gone map[string]bool
	fail error
}

func (w *jobWorld) AttachmentsFor(context.Context, identity.Object) ([]profile.Attachment, error) {
	return w.covers, w.fail
}

func (w *jobWorld) LivePrincipal(_ context.Context, _ namespace.Name, id string) (identity.Principal, error) {
	if w.gone[id] {
		return identity.Principal{}, fmt.Errorf("%w: %s", profile.ErrAttachmentAuthority, id)
	}

	return actor(strings.TrimPrefix(id, "prn-")).Principal, nil
}

type jobFixture struct {
	openFixture

	world *jobWorld
	unit  identity.Object
}

func newJobFixture(t *testing.T) jobFixture {
	t.Helper()

	w := &jobWorld{Attachments: nil, covers: nil, gone: map[string]bool{}, fail: nil}
	fx := newOpenFixture(t, profile.WithJobs(w, w.LivePrincipal))
	fx.grants["boss"] = []identity.Action{attachAction, open, manageUnit}

	return jobFixture{openFixture: fx, world: w, unit: jobUnit(t)}
}

func jobUnit(t *testing.T) identity.Object {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	return unit.WithUnitID("ws-1")
}

// attach attaches the profile name with tag as the next, narrower attachment.
func (fx jobFixture) attach(t *testing.T, name, tag string) profile.Attachment {
	t.Helper()

	n := len(fx.world.covers) + 1

	a, err := profile.NewAttachment(profile.AttachmentParams{
		ID:      profile.AttachmentID(fmt.Sprintf("pat-%d", n)),
		Profile: mustID(t, fx.openFixture, name),
		Object:  fx.unit,
		Tag: profile.TagName(
			tag,
		),
		Position:  n,
		Authority: "prn-boss",
		CreatedBy: "boss",
		CreatedAt: openNow(),
		Version:   1,
	})
	if err != nil {
		t.Fatal(err)
	}

	fx.world.covers = append(fx.world.covers, a)

	return a
}

// save creates the profile name and attaches it with the tag latest.
func (fx jobFixture) save(t *testing.T, name, body string) {
	t.Helper()

	createOpenProfile(t, fx.openFixture, name, "schemaVersion: 1\n"+body)
	fx.attach(t, name, "latest")
}

func TestFixForUnitWithNoAttachment(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)

	if got, err := fx.svc.FixForUnit(t.Context(), fx.unit); err != nil || len(got) != 0 {
		t.Errorf("unit with no attachment = %v, %v, want nothing", got, err)
	}
}

func TestFixForUnitPins(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	base := createOpenProfile(t, fx.openFixture, "base", "schemaVersion: 1\nvalues: {a: 1}\n")
	target := profile.Target{Namespace: fx.ns, Ref: profile.RefByID(base.ID)}

	if _, _, err := fx.svc.SetTag(t.Context(), openActor("admin"), target, "stable", 1); err != nil {
		t.Fatal(err)
	}

	app := createOpenProfile(t, fx.openFixture, "app", "schemaVersion: 1\nimports: [{profile: base, at: stable}]\n")
	fx.attach(t, "app", "latest")
	fx.attach(t, "base", "latest")

	storeOpenRevision(t, fx.openFixture, "base", "schemaVersion: 1\nvalues: {a: 2}\n")

	got, err := fx.svc.FixForUnit(t.Context(), fx.unit)
	if err != nil {
		t.Fatal(err)
	}

	want := []job.ProfilePinParams{
		{
			Attachment: "pat-1", Object: fx.unit, Authority: "prn-boss",
			Root: job.ProfileRevision{ID: string(app.ID), Name: "app", Revision: 1},
			Reads: []job.ProfilePinRead{{
				By: string(app.ID), Reference: "base@stable",
				Target: job.ProfileRevision{ID: string(base.ID), Name: "base", Revision: 1},
			}},
		},
		{
			Attachment: "pat-2", Object: fx.unit, Authority: "prn-boss",
			Root: job.ProfileRevision{ID: string(base.ID), Name: "base", Revision: 2}, Reads: nil,
		},
	}
	if got == nil || len(got) != len(want) {
		t.Fatalf("FixForUnit = %+v, want %+v", got, want)
	}

	if !reflect.DeepEqual([]job.ProfilePinParams{got[0].Params(), got[1].Params()}, want) {
		t.Errorf("FixForUnit = %+v, want %+v", got, want)
	}

	if _, _, err = fx.svc.SetTag(t.Context(), openActor("admin"), target, "stable", 2); err != nil {
		t.Fatal(err)
	}

	got, err = fx.svc.FixForUnit(t.Context(), fx.unit)
	if err != nil {
		t.Fatal(err)
	}

	if got == nil {
		t.Fatal("FixForUnit gave no pins after the tag moved")
	}

	if len(got) == 0 || got[0].Revisions()[1].Revision != 2 {
		t.Errorf("after the tag moved = %+v, %v, want base at revision 2", got, err)
	}
}

const secretDB = "  db: {password: {$secret: s3cret-value}, host: h}\n"

// TestFixForUnitRefuses holds one row for each cause that stops a start. Each
// element of docs is one attachment, from the widest to the narrowest.
func TestFixForUnitRefuses(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name string
		docs []string
		want error
		text string
	}{
		{
			"secret variable",
			[]string{"values:\n" + secretDB + "exports: {variables: {PW: '${ values.db.password }'}}\n"},
			profile.ErrSecretVariable, "exports.variables.PW",
		},
		{"secret in longer text", []string{
			"values:\n" + secretDB + "exports: {variables: {PW: 'x-${ upper(values.db.password) }'}}\n",
		}, profile.ErrSecretVariable, "exports.variables.PW"},
		{"secret below a computed map", []string{
			"values:\n" + secretDB + "  copy: ${ values.db }\nexports: {variables: {PW: '${ values.copy.password }'}}\n",
		}, profile.ErrSecretVariable, "exports.variables.PW"},
		{"secret through a dynamic key", []string{
			"values:\n" + secretDB + "  k: password\nexports: {variables: {PW: '${ values.db[values.k] }'}}\n",
		}, profile.ErrSecretVariable, "exports.variables.PW"},
		{"secret in a list", []string{
			"values:\n" + secretDB + "  l: ['${ values.db.password }']\nexports: {variables: {PW: '${ values.l[0] }'}}\n",
		}, profile.ErrSecretVariable, "exports.variables.PW"},
		{"never-store value", []string{
			"values: {k: {$secret: s3cret-value, $neverStore: true}}\nexports: {opentofu: {k: '${ values.k }'}}\n",
		}, profile.ErrNeverStore, "exports.opentofu.k"},
		{"loader variable", []string{"exports: {variables: {LD_PRELOAD: x}}\n"}, profile.ErrInvalid, "LD_PRELOAD"},
		{"variable name", []string{"exports: {variables: {'A=B': x}}\n"}, profile.ErrInvalid, "A=B"},
		{"variable that is a list", []string{"exports: {variables: {A: [x]}}\n"}, profile.ErrInvalid, "variables.A"},
		{"variable that is a map", []string{"exports: {variables: {A: {b: c}}}\n"}, profile.ErrInvalid, "variables.A"},
		{"variables that are text", []string{"exports: {variables: x}\n"}, profile.ErrInvalid, "exports.variables"},
		{
			"long variable",
			[]string{"exports: {variables: {A: " + strings.Repeat("x", 32<<10+1) + "}}\n"},
			profile.ErrLimit, "variables.A",
		},
		{"NUL in a variable", []string{"exports: {variables: {A: \"a\\0b\"}}\n"}, profile.ErrInvalid, "variables.A"},
		{"OpenTofu name", []string{"exports: {opentofu: {'a b': x}}\n"}, profile.ErrInvalid, "opentofu.a b"},
		{"one variable from two files", []string{
			"values: {k: {$secret: s3cret-value}}\nexports: {files: {a: {variable: KUBECONFIG, content: '${ values.k }'}}}\n",
			"values: {k: {$secret: s3cret-value}}\nexports: {files: {b: {variable: KUBECONFIG, content: '${ values.k }'}}}\n",
		}, profile.ErrInvalid, "exports.files.a and exports.files.b both set the variable KUBECONFIG"},
		{
			"final value",
			[]string{"values: {a: {$value: 1, $final: true}}\n", "values: {a: 2}\n"},
			profile.ErrFinal,
			`path "a" is final in profile "p0" and profile "p1" replaces it`,
		},
		{
			"final value removed",
			[]string{"values: {a: {b: {$value: 1, $final: true}}}\n", "values: {a: null}\n"},
			profile.ErrFinal, `"a.b"`,
		},
		{
			"final value under a map",
			[]string{"values: {a: {$value: 1, $final: true}}\n", "values: {a: {b: 2}}\n"},
			profile.ErrFinal, `"a"`,
		},
		{
			"final null",
			[]string{"values: {a: {$value: null, $final: true}}\n", "values: {a: 2}\n"},
			profile.ErrFinal, `"a"`,
		},
		{"unknown path", []string{"values: {a: '${ values.b }'}\n"}, profile.ErrReference, "values.b"},
		{"path that a null removed", []string{"values: {a: null, b: '${ values.a }'}\n"}, profile.ErrReference, "values.a"},
		{
			"value that reads itself",
			[]string{"values: {a: '${ values.b }', b: '${ values.a }'}\n"},
			profile.ErrReference, "reads itself",
		},
		{"context", []string{"values: {a: '${ context.access }'}\n"}, profile.ErrReference, "does not compute"},
		{"context next to a secret", []string{
			"values:\n" + secretDB + "  a: '${ values.db.password + context.access }'\n",
		}, profile.ErrReference, "does not compute"},
		{"secret behind a comment", []string{
			"values:\n" + secretDB + "exports: {variables: {PW: '${ values/* x */.db.password }'}}\n",
		}, profile.ErrSecretVariable, "exports.variables.PW"},
		{"secret behind a comment with a quote", []string{
			"values:\n" + secretDB + "exports: {variables: {PW: '${/* \" */ values.db.password /* \" */}'}}\n",
		}, profile.ErrSecretVariable, "exports.variables.PW"},
		{"value that grows with each step", []string{growingValues()}, profile.ErrLimit, "at most"},
		{"provider block", []string{"providers: {x: {use: login/aws}}\n"}, profile.ErrProvider, `"x"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			fx := newJobFixture(t)
			for i, doc := range row.docs {
				fx.save(t, fmt.Sprintf("p%d", i), doc)
			}

			got, err := fx.svc.FixForUnit(t.Context(), fx.unit)
			if !errors.Is(err, row.want) || got != nil {
				t.Fatalf("FixForUnit = %+v, %v, want %v", got, err, row.want)
			}

			if !strings.Contains(err.Error(), row.text) || strings.Contains(err.Error(), "s3cret") {
				t.Errorf("error = %q, want one with %q and no value", err, row.text)
			}
		})
	}
}

// growingValues returns values where each one holds the one before it two times,
// so the last one has 2^40 parts.
func growingValues() string {
	var sb strings.Builder

	sb.WriteString("values:\n  v0: x\n")

	for i := range 40 {
		fmt.Fprintf(&sb, "  v%d: '${ [values.v%d, values.v%d] }'\n", i+1, i, i)
	}

	return sb.String()
}

// TestFixForUnitPasses holds what looks like a refused row and must start.
func TestFixForUnitPasses(t *testing.T) {
	t.Parallel()

	for name, docs := range map[string][]string{
		"narrower variable wins": {"exports: {variables: {A: 1}}\n", "exports: {variables: {A: 2}}\n"},
		"removed export": {
			"values:\n" + secretDB + "exports: {variables: {PW: '${ values.db.password }'}}\n",
			"exports: {variables: {PW: null}}\n",
		},
		"later key first":         {"values: {a: '${ values.b }', b: '${ values.c }', c: 1}\nexports: {variables: {A: '${ values.a }'}}\n"},
		"secret for OpenTofu":     {"values:\n" + secretDB + "exports: {opentofu: {db: '${ values.db }'}}\n"},
		"name in quotes":          {"values: {a: '${ \"context\" }'}\n"},
		"final that nobody moves": {"values: {a: {$value: 1, $final: true}}\n", "values: {b: 2}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newJobFixture(t)
			for i, doc := range docs {
				fx.save(t, fmt.Sprintf("p%d", i), doc)
			}

			if got, err := fx.svc.FixForUnit(t.Context(), fx.unit); err != nil || len(got) != len(docs) {
				t.Errorf("FixForUnit = %+v, %v, want %d attachments", got, err, len(docs))
			}
		})
	}
}

// TestFixForUnitOfAnotherTool proves that exports.opentofu says nothing about a
// unit of another tool.
func TestFixForUnitOfAnotherTool(t *testing.T) {
	t.Parallel()

	stack, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatal(err)
	}

	fx := newJobFixture(t)
	fx.unit = stack.WithUnitID("st-1")
	fx.save(
		t,
		"app",
		"values: {k: {$secret: s3cret-value, $neverStore: true}}\nexports: {opentofu: {k: '${ values.k }'}}\n",
	)

	if _, err = fx.svc.FixForUnit(t.Context(), fx.unit); err != nil {
		t.Errorf("FixForUnit of a stack = %v, want nil", err)
	}
}

// TestFixForUnitFinalOnTwoPaths proves that the same revision of one profile
// on two paths is not a replace, and that another revision is one.
func TestFixForUnitFinalOnTwoPaths(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.save(t, "base", "values: {a: {$value: 1, $final: true}}\n")
	fx.save(t, "left", "imports: [base]\n")
	fx.save(t, "both", "imports: [base, left]\n")

	if _, err := fx.svc.FixForUnit(t.Context(), fx.unit); err != nil {
		t.Fatalf("same revision on three paths: %v", err)
	}

	storeOpenRevision(t, fx.openFixture, "base", "schemaVersion: 1\nvalues: {a: {$value: 2, $final: true}}\n")
	fx.save(t, "pinned", "imports: [base@1]\n")

	if _, err := fx.svc.FixForUnit(t.Context(), fx.unit); !errors.Is(err, profile.ErrFinal) {
		t.Errorf("another revision = %v, want ErrFinal", err)
	}
}

// TestFixForUnitFinalBelowClearedMap covers a map that replaced a scalar.
// Clearing the map again may keep the same final leaf, but cannot drop a
// different final leaf that a sibling import supplied.
func TestFixForUnitFinalBelowClearedMap(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	createOpenProfile(t, fx.openFixture, "scalar", "schemaVersion: 1\nvalues: {a: 1}\n")
	createOpenProfile(t, fx.openFixture, "base",
		"schemaVersion: 1\nimports: [scalar]\nvalues: {a: {b: {$value: 1, $final: true}}}\n")
	createOpenProfile(t, fx.openFixture, "left", "schemaVersion: 1\nimports: [base]\n")
	fx.save(t, "app", "imports: [base, left]\nexports: {opentofu: {result: '${ values.a.b }'}}\n")

	got, err := fx.svc.OpenForJob(t.Context(), openActor("runner"), fx.start(t))
	if err != nil || string(got.Values) != `{"result":1}` {
		t.Fatalf("same final leaf on two paths: got %s, %v", got.Values, err)
	}

	fx.save(t, "sibling", "values: {a: {c: {$value: 2, $final: true}}}\n")
	fx.attach(t, "base", "latest")
	if _, err := fx.svc.FixForUnit(t.Context(), fx.unit); !errors.Is(err, profile.ErrFinal) {
		t.Fatalf("clear a sibling final leaf = %v, want ErrFinal", err)
	}
}

// TestFixForUnitStored sends revisions that a save refuses today.
func TestFixForUnitStored(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name  string
		setup func(t *testing.T, fx jobFixture)
		want  error
	}{
		{"cycle", func(t *testing.T, fx jobFixture) {
			t.Helper()
			fx.save(t, "a", "")
			fx.save(t, "b", "imports: [a]\n")
			storeOpenRevision(t, fx.openFixture, "a", "schemaVersion: 1\nimports: [b]\n", "b")
		}, profile.ErrImportCycle},
		{"name of another profile", func(t *testing.T, fx jobFixture) {
			t.Helper()
			fx.save(t, "a", "")
			fx.save(t, "b", "")
			storeOpenRevision(t, fx.openFixture, "b", "schemaVersion: 1\nimports: [a]\n")
		}, profile.ErrReference},
		{"merge: false", func(t *testing.T, fx jobFixture) {
			t.Helper()
			fx.save(t, "a", "")
			fx.save(t, "b", "")
			storeOpenRevision(t, fx.openFixture, "b", "schemaVersion: 1\nimports: [{profile: a, merge: false}]\n", "a")
		}, profile.ErrReference},
		{"profiles read", func(t *testing.T, fx jobFixture) {
			t.Helper()
			fx.save(t, "a", "")
			fx.save(t, "b", "")
			storeOpenRevision(t, fx.openFixture, "b",
				"schemaVersion: 1\nvalues: {x: '${ profiles[\"a\"].values.y }'}\n", "a")
		}, profile.ErrReference},
		{"checks", func(t *testing.T, fx jobFixture) {
			t.Helper()
			fx.save(t, "a", "")
			storeOpenRevision(t, fx.openFixture, "a", "schemaVersion: 1\nchecks: [{name: c, rule: 'true', message: m}]\n")
		}, profile.ErrInvalid},
		{"tag that does not exist", func(t *testing.T, fx jobFixture) {
			t.Helper()
			createOpenProfile(t, fx.openFixture, "a", "schemaVersion: 1\n")
			fx.attach(t, "a", "stable")
		}, profile.ErrNotFound},
		{"17 levels", func(t *testing.T, fx jobFixture) {
			t.Helper()
			fx.save(t, "p0", "")

			for i := range profile.MaxOpenDepth + 1 {
				name := fmt.Sprintf("p%d", i+1)
				createOpenProfile(t, fx.openFixture, name, "schemaVersion: 1\n")
				storeOpenRevision(t, fx.openFixture, name,
					fmt.Sprintf("schemaVersion: 1\nimports: [p%d]\n", i), fmt.Sprintf("p%d", i))
			}

			fx.world.covers = nil
			fx.attach(t, fmt.Sprintf("p%d", profile.MaxOpenDepth+1), "latest")
		}, profile.ErrLimit},
		{"17 levels below a revision that another attachment read", func(t *testing.T, fx jobFixture) {
			t.Helper()
			fx.save(t, "p0", "")

			for i := range profile.MaxOpenDepth + 1 {
				fx.save(t, fmt.Sprintf("p%d", i+1), "")
				storeOpenRevision(t, fx.openFixture, fmt.Sprintf("p%d", i+1),
					fmt.Sprintf("schemaVersion: 1\nimports: [p%d]\n", i), fmt.Sprintf("p%d", i))
			}
		}, profile.ErrLimit},
		{"65 revisions", func(t *testing.T, fx jobFixture) {
			t.Helper()

			for i := range profile.MaxOpenRevisions + 1 {
				fx.save(t, fmt.Sprintf("p%d", i), "")
			}
		}, profile.ErrLimit},
		{"store of the attachments fails", func(t *testing.T, fx jobFixture) {
			t.Helper()
			fx.world.fail = errStoreDown
		}, errStoreDown},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			fx := newJobFixture(t)
			row.setup(t, fx)

			if got, err := fx.svc.FixForUnit(t.Context(), fx.unit); !errors.Is(err, row.want) || got != nil {
				t.Errorf("FixForUnit = %+v, %v, want %v", got, err, row.want)
			}
		})
	}
}

var errStoreDown = errors.New("the store is down")

// TestFixForUnitRetracted retracts an import that a tag names.
func TestFixForUnitRetracted(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.save(t, "base", "")
	fx.save(t, "app", "imports: [base@1]\n")
	storeOpenRevision(t, fx.openFixture, "base", "schemaVersion: 1\n")

	target := profile.Target{Namespace: fx.ns, Ref: profile.RefByName("base")}
	admin := openActor("admin")
	admin.By.Reason = "leaked"

	if _, _, err := fx.svc.Retract(t.Context(), admin, target, 1, 2); err != nil {
		t.Fatal(err)
	}

	_, err := fx.svc.FixForUnit(t.Context(), fx.unit)
	if !errors.Is(err, profile.ErrRetracted) || !strings.Contains(err.Error(), "revision 1 of profile base") {
		t.Errorf("FixForUnit = %v, want ErrRetracted for revision 1 of base", err)
	}
}

// TestFixForUnitAuthority removes one action, or the principal, at a time.
func TestFixForUnitAuthority(t *testing.T) {
	t.Parallel()

	fx := newJobFixture(t)
	fx.save(t, "deep", "")
	fx.save(t, "direct", "imports: [deep]\n")
	fx.world.covers = nil
	fx.save(t, "app", "imports: [direct]\n")

	keys := map[string]identity.Action{"boss " + fx.unit.String(): manageUnit}

	for _, name := range []string{"app", "direct", "deep"} {
		obj, err := profile.ObjectOf(fx.ns, mustID(t, fx.openFixture, name))
		if err != nil {
			t.Fatal(err)
		}

		keys["boss "+obj.String()] = open
	}

	app, err := profile.ObjectOf(fx.ns, mustID(t, fx.openFixture, "app"))
	if err != nil {
		t.Fatal(err)
	}

	reset := func() {
		fx.grants["boss"] = nil

		for key, action := range keys {
			fx.grants[key] = []identity.Action{action}
		}

		fx.grants["boss "+app.String()] = []identity.Action{open, attachAction}
	}

	reset()

	if _, err = fx.svc.FixForUnit(t.Context(), fx.unit); err != nil {
		t.Fatalf("with each action: %v", err)
	}

	refused := func(what string) {
		if got, fixErr := fx.svc.FixForUnit(t.Context(), fx.unit); !errors.Is(fixErr, profile.ErrAttachmentAuthority) ||
			got != nil || !strings.Contains(fixErr.Error(), "pat-1") {
			t.Errorf("without %s = %+v, %v, want ErrAttachmentAuthority that names pat-1", what, got, fixErr)
		}
	}

	for key := range keys {
		reset()
		delete(fx.grants, key)

		if key == "boss "+app.String() {
			fx.grants[key] = []identity.Action{attachAction}
		}

		refused("an action on " + key)
	}

	reset()

	fx.grants["boss "+app.String()] = []identity.Action{open}
	refused("profile:attach")

	reset()

	fx.world.gone["prn-boss"] = true
	refused("a live principal")
}

func TestFixForUnitNeedsPorts(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)

	if _, err := fx.svc.FixForUnit(t.Context(), jobUnit(t)); !errors.Is(err, profile.ErrMissingDependency) {
		t.Errorf("FixForUnit with no ports = %v, want ErrMissingDependency", err)
	}
}
