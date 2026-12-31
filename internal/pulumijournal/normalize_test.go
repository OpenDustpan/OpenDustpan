package pulumijournal_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/pulumijournal"
)

// URNs of the normalization tests. The pulumi:providers module is needed for
// the provider rules, and the old URNs are the ones that an alias names.
const (
	urnOldA       = "urn:pulumi:dev::app::pkg:mod:Old::a"
	urnNewA       = "urn:pulumi:dev::app::pkg:mod:New::a"
	urnOldParent  = "urn:pulumi:dev::app::pkg:mod:OldParent::p"
	urnNewParent  = "urn:pulumi:dev::app::pkg:mod:NewParent::p"
	urnChild      = "urn:pulumi:dev::app::pkg:mod:Child::c"
	urnChildMoved = "urn:pulumi:dev::app::pkg:mod:NewParent$pkg:mod:Child::c"
	urnProvider   = "urn:pulumi:dev::app::pulumi:providers:aws::default"
	urnOldProv    = "urn:pulumi:dev::app::pulumi:providers:aws::old-default"
	providerID    = "7d4f0b8e"
	unknownID     = "04da6b54-80e4-46f7-96ec-b56ff0331ba9"
)

// aliased returns a resource state that declares the aliases.
func aliased(urn string, aliases ...string) string {
	list := make([]string, 0, len(aliases))
	for _, a := range aliases {
		list = append(list, `"`+a+`"`)
	}
	return `{"urn":"` + urn + `","custom":true,"type":"t:mod:T","id":"x","aliases":[` +
		strings.Join(list, ",") + `]}`
}

// TestReplayNormalizesAliasedReferences checks that a reference to an alias becomes
// the URN of the resource that declares it, and that the aliases are removed.
func TestReplayNormalizesAliasedReferences(t *testing.T) {
	t.Parallel()
	dependent := `{"urn":"urn:b","custom":true,"type":"t:mod:T","dependencies":["` + urnOldA + `"]}`
	base := baseJSON(aliased(urnNewA, urnOldA), dependent)
	got, err := replay(base, batch())
	if err != nil {
		t.Fatal(err)
	}
	expectDeployment(t, got,
		`{"urn":"`+urnNewA+`","custom":true,"type":"t:mod:T","id":"x"},`+
			`{"urn":"urn:b","custom":true,"type":"t:mod:T","dependencies":["`+urnNewA+`"]}`)
}

// TestReplayNormalizesAliasedParent checks that a child whose parent is an alias
// gets the parent's type in its URN, and that its parent is the new URN.
func TestReplayNormalizesAliasedParent(t *testing.T) {
	t.Parallel()
	parent := aliased(urnNewParent, urnOldParent)
	child := `{"urn":"` + urnChild + `","custom":true,"type":"t:mod:T","parent":"` + urnOldParent + `"}`
	base := baseJSON(parent, child)
	got, err := replay(base, batch())
	if err != nil {
		t.Fatal(err)
	}
	expectDeployment(t, got,
		`{"urn":"`+urnNewParent+`","custom":true,"type":"t:mod:T","id":"x"},`+
			`{"urn":"`+urnChildMoved+`","custom":true,"type":"t:mod:T","parent":"`+urnNewParent+`"}`)
}

// TestReplayKeepsURNOfChildOfRootStack checks that a parent of the root stack type
// does not change the URN of its child.
func TestReplayKeepsURNOfChildOfRootStack(t *testing.T) {
	t.Parallel()
	const stack = "urn:pulumi:dev::app::pulumi:pulumi:Stack::app"
	const oldStack = "urn:pulumi:dev::app::pulumi:pulumi:Stack::old-app"
	root := aliased(stack, oldStack)
	child := `{"urn":"` + urnChild + `","custom":true,"type":"t:mod:T","parent":"` + oldStack + `"}`
	base := baseJSON(root, child)
	got, err := replay(base, batch())
	if err != nil {
		t.Fatal(err)
	}
	expectDeployment(t, got,
		`{"urn":"`+stack+`","custom":true,"type":"t:mod:T","id":"x"},`+
			`{"urn":"`+urnChild+`","custom":true,"type":"t:mod:T","parent":"`+stack+`"}`)
}

// providerAliased returns a provider state with the ID that the user refers
// to. The provider type registers the reference, so the output passes the
// integrity check.
func providerAliased(urn, id string, aliases ...string) string {
	list := make([]string, 0, len(aliases))
	for _, a := range aliases {
		list = append(list, `"`+a+`"`)
	}
	return `{"urn":"` + urn + `","custom":true,"type":"pulumi:providers:aws","id":"` + id + `","aliases":[` +
		strings.Join(list, ",") + `]}`
}

// TestReplayNormalizesProvider checks that a provider reference keeps its ID and
// gets the URN of the provider that declares the alias.
func TestReplayNormalizesProvider(t *testing.T) {
	t.Parallel()
	provider := providerAliased(urnProvider, providerID, urnOldProv)
	user := `{"urn":"urn:b","custom":true,"type":"t:mod:T","provider":"` + urnOldProv + `::` + providerID + `"}`
	base := baseJSON(provider, user)
	got, err := replay(base, batch())
	if err != nil {
		t.Fatal(err)
	}
	expectDeployment(t, got,
		`{"urn":"`+urnProvider+`","custom":true,"type":"pulumi:providers:aws","id":"`+providerID+`"},`+
			`{"urn":"urn:b","custom":true,"type":"t:mod:T","provider":"`+urnProvider+`::`+providerID+`"}`)
}

// TestReplayGivesProviderEmptyIDTheUnknownID checks that a provider reference with
// no ID gets the unknown ID, as upstream providers.NewReference does. The base
// holds the provider, so the output passes the integrity check.
func TestReplayGivesProviderEmptyIDTheUnknownID(t *testing.T) {
	t.Parallel()
	provider := `{"urn":"` + urnProvider + `","custom":true,"type":"pulumi:providers:aws","id":"` + unknownID + `"}`
	user := `{"urn":"urn:b","custom":true,"type":"t:mod:T","provider":"` + urnProvider + `::"}`
	got, err := replay(baseJSON(provider, user), batch())
	if err != nil {
		t.Fatal(err)
	}
	expectDeployment(t, got,
		provider+`,`+
			`{"urn":"urn:b","custom":true,"type":"t:mod:T","provider":"`+urnProvider+`::`+unknownID+`"}`)
}

// TestReplayNormalizesPropertyDependenciesAndDeletedWith checks the rewrite of the
// property dependencies and deletedWith. replaceWith is not rewritten, because
// upstream DeploymentV3.NormalizeURNReferences has no rule for it.
func TestReplayNormalizesPropertyDependenciesAndDeletedWith(t *testing.T) {
	t.Parallel()
	target := aliased(urnNewA, urnOldA)
	user := `{"urn":"urn:b","custom":true,"type":"t:mod:T",` +
		`"propertyDependencies":{"k":["` + urnOldA + `"]},` +
		`"deletedWith":"` + urnOldA + `","replaceWith":["` + urnOldA + `"]}`
	got, err := replay(baseJSON(target, user), batch())
	if err != nil {
		t.Fatal(err)
	}
	expectReplaceWithDeployment(t, got,
		`{"urn":"`+urnNewA+`","custom":true,"type":"t:mod:T","id":"x"},`+
			`{"urn":"urn:b","custom":true,"type":"t:mod:T",`+
			`"propertyDependencies":{"k":["`+urnNewA+`"]},`+
			`"deletedWith":"`+urnNewA+`","replaceWith":["`+urnOldA+`"]}`)
}

// TestReplayKeepsEmptyLinkEntries checks that the empty entries of the dependencies
// and of the property dependencies stay, and that an empty key stays too. Upstream
// rewrites each entry in place, so an empty URN stays empty unless an alias is "".
func TestReplayKeepsEmptyLinkEntries(t *testing.T) {
	t.Parallel()
	target := aliased(urnNewA, urnOldA)
	user := `{"urn":"urn:b","custom":true,"type":"t:mod:T","dependencies":["",  "` + urnOldA + `"],` +
		`"propertyDependencies":{"empty":[""],"k":["","` + urnOldA + `"]}}`
	got, err := replay(baseJSON(target, user), batch())
	if err != nil {
		t.Fatal(err)
	}
	expectDeployment(t, got,
		`{"urn":"`+urnNewA+`","custom":true,"type":"t:mod:T","id":"x"},`+
			`{"urn":"urn:b","custom":true,"type":"t:mod:T","dependencies":["","`+urnNewA+`"],`+
			`"propertyDependencies":{"empty":[""],"k":["","`+urnNewA+`"]}}`)
}

// TestReplayNormalizesViewOf checks that a view whose owner gets a new URN through an
// alias points at the new URN. The viewOf member sets the views feature.
func TestReplayNormalizesViewOf(t *testing.T) {
	t.Parallel()
	view := `{"urn":"urn:v","custom":true,"type":"t:mod:T","viewOf":"` + urnOldA + `"}`
	got, err := replay(baseJSON(aliased(urnNewA, urnOldA), view), batch())
	if err != nil {
		t.Fatal(err)
	}
	want := `{"version":4,"features":["views"],"deployment":{"manifest":{"time":"` + replayTime +
		`","magic":"` + magic() + `","version":"` + cliVersion + `"},"metadata":{},"resources":[` +
		`{"urn":"` + urnNewA + `","custom":true,"type":"t:mod:T","id":"x"},` +
		`{"urn":"urn:v","custom":true,"type":"t:mod:T","viewOf":"` + urnNewA + `"}]}}`
	if !reflect.DeepEqual(decodeAny(t, got), decodeAny(t, want)) {
		t.Fatalf("output is\n%s\nwant\n%s", got, want)
	}
}

// TestReplayNormalizesNewAndBaseRecords checks that a new resource and a base resource
// both get the same rewrite. The index keeps its own copy of each slice, so the second
// pass sees the rewrite as a change. The alias target is new and comes first, so each
// reference names a resource before it and the output passes the integrity check.
func TestReplayNormalizesNewAndBaseRecords(t *testing.T) {
	t.Parallel()
	base := baseJSON(
		`{"urn":"urn:b","custom":true,"type":"t:mod:T","dependencies":["` + urnOldA + `"]}`,
	)
	target := aliased(urnNewA, urnOldA)
	newState := `{"urn":"urn:c","custom":true,"type":"t:mod:T","id":"x","dependencies":["` + urnOldA + `"]}`
	entries := batch(
		`{"version":1,"kind":0,"sequenceID":1,"operationID":1,"removeOld":null,"removeNew":null}`,
		`{"version":1,"kind":1,"sequenceID":2,"operationID":1,"removeOld":null,"removeNew":null,`+
			`"state":`+target+`}`,
		`{"version":1,"kind":0,"sequenceID":3,"operationID":2,"removeOld":null,"removeNew":null}`,
		`{"version":1,"kind":1,"sequenceID":4,"operationID":2,"removeOld":null,"removeNew":null,`+
			`"state":`+newState+`}`,
	)
	got, err := replay(base, entries)
	if err != nil {
		t.Fatal(err)
	}
	expectDeployment(t, got,
		`{"urn":"`+urnNewA+`","custom":true,"type":"t:mod:T","id":"x"},`+
			`{"urn":"urn:c","custom":true,"type":"t:mod:T","id":"x","dependencies":["`+urnNewA+`"]},`+
			`{"urn":"urn:b","custom":true,"type":"t:mod:T","dependencies":["`+urnNewA+`"]}`)
}

// expectReplaceWithDeployment checks the output of a state with replaceWith, which
// sets the replaceWith feature and the latest schema version.
func expectReplaceWithDeployment(t *testing.T, got, resources string) {
	t.Helper()
	want := `{"version":4,"features":["replaceWith"],"deployment":{"manifest":{"time":"` + replayTime +
		`","magic":"` + magic() + `","version":"` + cliVersion + `"},"metadata":{},"resources":[` + resources + `]}}`
	if !reflect.DeepEqual(decodeAny(t, got), decodeAny(t, want)) {
		t.Fatalf("output is\n%s\nwant\n%s", got, want)
	}
}

// TestReplayNormalizesSnippetReferences checks that a snippet reference to an
// alias is rewritten, and that the other members of the snippet keep their values.
func TestReplayNormalizesSnippetReferences(t *testing.T) {
	t.Parallel()
	target := aliased(urnNewA, urnOldA)
	snippet := `{"uuid":"s1","code":"x","references":{"ref":"` + urnOldA + `","other":"urn:unrelated"}}`
	base := `{"manifest":{"time":"2026-01-01T00:00:00Z","magic":"","version":""},"resources":[` +
		target + `],"snippets":[` + snippet + `]}`
	got, err := replay(base, batch())
	if err != nil {
		t.Fatal(err)
	}
	want := `"references":{"other":"urn:unrelated","ref":"` + urnNewA + `"}`
	if !strings.Contains(got, want) {
		t.Fatalf("output does not hold %s:\n%s", want, got)
	}
	if strings.Contains(got, urnOldA) {
		t.Fatalf("output still holds the alias %s:\n%s", urnOldA, got)
	}
}

// TestReplayRefusesAliasConflict checks that two resources with one alias and
// different URNs are an error, and that nothing is written.
func TestReplayRefusesAliasConflict(t *testing.T) {
	t.Parallel()
	base := baseJSON(aliased(urnNewA, urnOldA), aliased("urn:b", urnOldA))
	got, err := replay(base, batch())
	if !errors.Is(err, pulumijournal.ErrAliasConflict) {
		t.Fatalf("error is %v, want ErrAliasConflict", err)
	}
	if got != "" {
		t.Fatalf("output is not empty on error:\n%s", got)
	}
}

// TestReplayRefusesInvalidURNOfAliasedChild checks that a child whose parent is an
// alias must have a valid URN. Upstream panics on it.
func TestReplayRefusesInvalidURNOfAliasedChild(t *testing.T) {
	t.Parallel()
	parent := aliased(urnNewParent, urnOldParent)
	child := `{"urn":"not-a-urn","custom":true,"type":"t:mod:T","parent":"` + urnOldParent + `"}`
	_, err := replay(baseJSON(parent, child), batch())
	if !errors.Is(err, pulumijournal.ErrInvalidURN) {
		t.Fatalf("error is %v, want ErrInvalidURN", err)
	}
}

// TestReplayRefusesMalformedProvider checks that a provider reference without the
// name delimiter is an error. Upstream asserts on it.
func TestReplayRefusesMalformedProvider(t *testing.T) {
	t.Parallel()
	user := `{"urn":"urn:b","custom":true,"type":"t:mod:T","provider":"no-delimiter"}`
	_, err := replay(baseJSON(user), batch())
	if !errors.Is(err, pulumijournal.ErrInvalidReference) {
		t.Fatalf("error is %v, want ErrInvalidReference", err)
	}
}

// TestReplayChecksMigrationWithAliases checks that the check of a migrated state
// reads the links as the written state holds them. A link to an alias is valid,
// and two resources with one alias are refused at the migration.
func TestReplayChecksMigrationWithAliases(t *testing.T) {
	t.Parallel()
	const inserted = `{"urn":"urn:pulumi:dev::corpus::test:resource::b","custom":true,"type":"test:resource","id":"b"}`
	dependent := `{"urn":"urn:b","custom":true,"type":"t:mod:T","id":"x","dependencies":["` + urnOldA + `"]}`
	entries := batch(migrationEntry(1, `[{"baseIndex":0},{"baseIndex":1},{"stateIndex":0}]`, `[`+inserted+`]`))

	t.Run("a link to an alias", func(t *testing.T) {
		t.Parallel()
		got, err := replay(baseJSON(aliased(urnNewA, urnOldA), dependent), entries)
		if err != nil {
			t.Fatal(err)
		}
		if want := `"dependencies":["` + urnNewA + `"]`; !strings.Contains(got, want) {
			t.Fatalf("output does not hold %s:\n%s", want, got)
		}
	})

	t.Run("two resources with one alias", func(t *testing.T) {
		t.Parallel()
		_, err := replay(baseJSON(aliased(urnNewA, urnOldA), aliased("urn:b", urnOldA)), entries)
		if !errors.Is(err, pulumijournal.ErrAliasConflict) || !strings.Contains(err.Error(), "migrated snapshot") {
			t.Fatalf("error is %v, want ErrAliasConflict from the check of the migrated snapshot", err)
		}
	})
}
