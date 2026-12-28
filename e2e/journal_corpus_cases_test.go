//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"strings"
)

// corpusRun is one CLI command of a corpus case and what it finds.
type corpusRun struct {
	// program is the Pulumi.yaml or the Python program that the command runs.
	// An empty program keeps the program of the command before.
	program string
	// python says that program is a Python program.
	python bool
	// edit changes the export of the stack, and the command imports the result.
	// The command line is then "stack import".
	edit func(deployment map[string]any)
	// args is the command line.
	args []string
	// cloud says what changed outside the program: "a" says that the resource a
	// is gone, and "a=text" says that its value is now text.
	cloud []string
	// fail says that the command ends with an error.
	fail bool
	// kill stops the CLI with SIGKILL while the provider creates a resource,
	// and then cancels the update that stays.
	kill bool
}

// corpusCase is one update that the corpus records.
type corpusCase struct {
	// name is the folder of the case, after the release of the CLI.
	name string
	// since is the oldest CLI release that can run the case. An empty value
	// means each release. The README of the corpus gives the reason.
	since string
	// setup holds the commands that make the start state.
	setup []corpusRun
	// update is the command whose journal the case records.
	update corpusRun
}

// corpusThing returns one resource of a YAML program.
func corpusThing(name, properties string, after ...string) string {
	line := fmt.Sprintf("  %s: {type: \"corpus:index:Thing\", properties: {%s}", name, properties)

	if len(after) > 0 {
		line += ", options: {dependsOn: [\"${" + strings.Join(after, "}\", \"${") + "}\"]}"
	}

	return line + "}\n"
}

// corpusProgram returns a YAML program with resources.
func corpusProgram(resources ...string) string {
	program := "name: corpus\nruntime: yaml\n"
	if len(resources) == 0 {
		return program
	}

	return program + "resources:\n" + strings.Join(resources, "")
}

// corpusUp returns an update to program.
func corpusUp(program string, flags ...string) corpusRun {
	return corpusCommand(program, append([]string{"up", "--yes", "--skip-preview"}, flags...)...)
}

// corpusFailedUp returns an update to program that ends with an error.
func corpusFailedUp(program string) corpusRun {
	run := corpusUp(program)
	run.fail = true

	return run
}

// corpusPython returns an update to a Python program.
func corpusPython(program string) corpusRun {
	run := corpusUp(program)
	run.python = true

	return run
}

// corpusFailedMigration returns an update that migrates the component and fails
// before the program names the child again.
func corpusFailedMigration() corpusRun {
	head, _, _ := strings.Cut(migrationProgramV2, "        self.child = ")
	run := corpusPython(head + `        self.urn.apply(fail)


def fail(_):
    raise Exception("the program asks for a failure")


NewComp("mig")
`)
	run.fail = true

	return run
}

// corpusThingClass lets a Python program make the resource of corpusThing.
const corpusThingClass = `import asyncio


class Thing(pulumi.CustomResource):
    def __init__(self, name, props, opts=None):
        super().__init__("corpus:index:Thing", name, props, opts)


`

// corpusMigrationAfterRefresh returns the case of a migration after a refresh. The
// setup makes a, then b, which depends on a, and the component. The update finds
// that a is gone, fails to create it again, and then migrates the component. It
// never names b, so b still depends on the removed a when the engine checks the
// migrated state. The program waits, so that the refresh of a comes before the
// migration.
func corpusMigrationAfterRefresh() corpusCase {
	program := func(text, class, start string) string {
		text = strings.Replace(text, "class "+class, corpusThingClass+"class "+class, 1)

		return strings.Replace(text, class+"(\"mig\")\n", start, 1)
	}

	update := corpusUp(program(migrationProgramV2, "NewComp", `a = Thing("a", {"value": "one", "fail": True})


async def wait():
    await asyncio.sleep(4)


pulumi.Output.from_input(wait()).apply(lambda _: NewComp("mig"))
`), "--refresh", "--run-program", "--continue-on-error")
	update.python = true
	update.fail = true

	setup := corpusPython(program(migrationProgramV1, "OldComp", `a = Thing("a", {"value": "one"})
b = Thing("b", {"value": "one"}, pulumi.ResourceOptions(depends_on=[a]))
OldComp("mig")
`))

	return corpusCase{
		name: "state-migration-after-refresh", since: corpusMigrationSince, setup: []corpusRun{setup},
		update: corpusAfter(update, "a"),
	}
}

// corpusCommand returns a command that runs program.
func corpusCommand(program string, args ...string) corpusRun {
	return corpusRun{
		program: program, python: false, edit: nil, args: args, cloud: nil, fail: false, kill: false,
	}
}

// corpusSnippet returns a command that works on one resource without a program.
func corpusSnippet(args ...string) corpusRun {
	return corpusCommand("", append([]string{"do", "corpus:index:Thing"}, append(args, "--yes")...)...)
}

// corpusCrash returns an update that a kill of the CLI stops while the provider
// creates the resource slow.
func corpusCrash() corpusRun {
	return corpusKilled(corpusProgram(corpusThing("a", "value: one"), corpusThing("slow", "slow: true", "a")))
}

// corpusKilled returns an update to program that a kill of the CLI stops while
// the provider works on the slow resource.
func corpusKilled(program string) corpusRun {
	run := corpusUp(program)
	run.kill = true

	return run
}

// corpusAfter returns run after the changes of cloud outside the program.
func corpusAfter(run corpusRun, cloud ...string) corpusRun {
	run.cloud = cloud

	return run
}

// corpusEdit returns an import of the export of the stack after edit.
func corpusEdit(edit func(map[string]any)) corpusRun {
	run := corpusCommand("", "stack", "import")
	run.edit = edit

	return run
}

// corpusResources returns the resources of a deployment.
func corpusResources(deployment map[string]any) []map[string]any {
	list, ok := deployment["resources"].([]any)
	if !ok {
		return nil
	}

	out := make([]map[string]any, 0, len(list))

	for _, v := range list {
		if res, ok := v.(map[string]any); ok {
			out = append(out, res)
		}
	}

	return out
}

// dropCorpusProviders gives deployment the shape of an old state, whose
// resources name no provider.
func dropCorpusProviders(deployment map[string]any) {
	var kept []any

	for _, res := range corpusResources(deployment) {
		if kind, ok := res["type"].(string); ok && strings.HasPrefix(kind, "pulumi:providers:") {
			continue
		}

		delete(res, "provider")
		kept = append(kept, res)
	}

	deployment["resources"] = kept
}

// taintCorpusResource marks the resource a, as pulumi state taint does.
func taintCorpusResource(deployment map[string]any) {
	for _, res := range corpusResources(deployment) {
		if urn, ok := res["urn"].(string); ok && strings.HasSuffix(urn, "::a") {
			res["taint"] = true
		}
	}
}

// failLastSave gives deployment the mark that the CLI writes when the integrity
// check of a save fails.
func failLastSave(deployment map[string]any) {
	deployment["metadata"] = map[string]any{
		"integrity_error": map[string]any{
			"version": "v3.0.0", "command": "pulumi up", "error": "a made-up integrity error",
		},
	}
}

// corpusCases returns each update that the corpus records. The extension
// program comes from a file, because it is long.
func corpusCases(extension string) []corpusCase {
	one := corpusProgram(corpusThing("a", "value: one"), corpusThing("b", "value: one", "a"))
	two := corpusProgram(corpusThing("a", "value: two"), corpusThing("b", "value: one", "a"))
	linked := corpusProgram(corpusThing("a", "value: one"), corpusThing("b", "value: \"${a.value}\"", "a"))
	single := corpusProgram(corpusThing("a", "value: one"))
	replaced := corpusProgram(corpusThing("a", "key: new"), corpusThing("b", "value: one", "a"))
	stuck := corpusProgram(corpusThing("a", "failDelete: true"), corpusThing("b", "value: one", "a"))
	firstGone := corpusProgram(corpusThing("a", "key: new, deleteFirst: true, fail: true"))
	links := corpusProgram(
		corpusThing("a", "value: one"),
		"  c: {type: \"corpus:index:Thing\", options: {parent: \"${a}\"}}\n",
		"  d: {type: \"corpus:index:Thing\", options: {deletedWith: \"${a}\"}}\n",
		"  e: {type: \"corpus:index:Thing\", options: {replaceWith: [\"${a}\"]}}\n",
	)
	refresh := corpusCommand("", "refresh", "--yes", "--skip-preview")
	setup := func(runs ...corpusRun) []corpusRun { return runs }

	return []corpusCase{
		{name: "create", since: "", setup: nil, update: corpusUp(one + "outputs: {v: \"${a.value}\"}\n")},
		{name: "same", since: "", setup: setup(corpusUp(one)), update: corpusUp(one)},
		{name: "update", since: "", setup: setup(corpusUp(one)), update: corpusUp(two)},
		{
			name: "change-outputs", since: "", setup: setup(corpusUp(single)),
			update: corpusUp(single + "outputs: {v: \"${a.value}\"}\n"),
		},
		{
			name: "replace", since: "", setup: setup(corpusUp(one)),
			update: corpusUp(replaced),
		},
		{name: "failed-replace", since: "", setup: setup(corpusUp(stuck)), update: corpusFailedUp(replaced)},
		{
			name: "after-failed-replace", since: "", setup: setup(corpusUp(stuck), corpusFailedUp(replaced)),
			update: corpusAfter(corpusUp(""), "a"),
		},
		{
			name: "replace-delete-first", since: "", setup: setup(corpusUp(one)),
			update: corpusUp(corpusProgram(
				corpusThing("a", "key: new, deleteFirst: true"), corpusThing("b", "value: one", "a"),
			)),
		},
		{
			name: "failed-replace-delete-first", since: "", setup: setup(corpusUp(single)),
			update: corpusFailedUp(firstGone),
		},
		{
			name: "after-failed-replace-delete-first", since: "",
			setup:  setup(corpusUp(single), corpusFailedUp(firstGone)),
			update: corpusUp(corpusProgram(corpusThing("a", "key: new, deleteFirst: true"))),
		},
		{name: "delete", since: "", setup: setup(corpusUp(one)), update: corpusUp(single)},
		{
			name: "destroy", since: "", setup: setup(corpusUp(one)),
			update: corpusCommand("", "destroy", "--yes", "--skip-preview"),
		},
		{
			name: "refresh", since: "", setup: setup(corpusUp(linked)),
			update: corpusAfter(refresh, "a"),
		},
		{
			name: "refresh-change", since: "", setup: setup(corpusUp(one)),
			update: corpusAfter(refresh, "a=changed"),
		},
		{name: "refresh-links", since: "", setup: setup(corpusUp(links)), update: corpusAfter(refresh, "a")},
		{
			name: "refresh-pending", since: "", setup: setup(corpusUp(single), corpusCrash()),
			update: corpusAfter(refresh, "a=changed"),
		},
		{
			name: "up-refresh", since: "", setup: setup(corpusUp(linked)),
			update: corpusAfter(corpusUp("", "--refresh"), "a"),
		},
		{
			name: "read", since: "", setup: setup(corpusUp(single)),
			update: corpusUp(single + "  r: {type: \"corpus:index:Thing\", get: {id: \"r-0\"}}\n"),
		},
		{
			name: "import", since: "", setup: setup(corpusUp(single)),
			update: corpusCommand("", "import", "corpus:index:Thing", "i", "i-0", "--yes", "--skip-preview",
				"--generate-code=false", "--protect=false"),
		},
		{
			name: "failed-create", since: "", setup: setup(corpusUp(one)),
			update: corpusFailedUp(corpusProgram(
				corpusThing("a", "value: two"),
				corpusThing("b", "value: one", "a"),
				corpusThing("f", "fail: true", "a"),
			)),
		},
		{
			name: "failed-update", since: "", setup: setup(corpusUp(single)),
			update: corpusFailedUp(corpusProgram(corpusThing("a", "fail: true"))),
		},
		{
			name: "failed-start", since: "", setup: setup(corpusUp(single)),
			update: corpusFailedUp(corpusProgram(corpusThing("a", "value: one"), corpusThing("f", "partial: true"))),
		},
		{
			name:  "failed-delete",
			since: "",
			setup: setup(
				corpusUp(corpusProgram(corpusThing("a", "value: one"), corpusThing("f", "failDelete: true"))),
			),
			update: corpusFailedUp(single),
		},
		{name: "crash", since: "", setup: setup(corpusUp(single)), update: corpusCrash()},
		{
			name: "after-crash", since: "", setup: setup(corpusUp(single), corpusCrash()),
			update: corpusUp(corpusProgram(corpusThing("a", "value: two"))),
		},
		{
			name: "crash-update", since: "", setup: setup(corpusUp(one)),
			update: corpusKilled(corpusProgram(corpusThing("a", "slow: true"), corpusThing("b", "value: one", "a"))),
		},
		{
			name: "after-crash-update", since: "",
			setup: setup(corpusUp(one), corpusKilled(
				corpusProgram(corpusThing("a", "slow: true"), corpusThing("b", "value: one", "a")),
			)),
			update: corpusUp(two),
		},
		{
			name: "clear-pending", since: "", setup: setup(corpusUp(single), corpusCrash()),
			update: corpusCommand("", "refresh", "--yes", "--skip-preview", "--clear-pending-creates"),
		},
		{
			name: "old-state", since: "", setup: setup(corpusUp(single), corpusEdit(dropCorpusProviders)),
			update: corpusUp(corpusProgram(corpusThing("a", "value: two"))),
		},
		{
			name: "old-state-failed", since: "", setup: setup(corpusUp(single), corpusEdit(dropCorpusProviders)),
			update: corpusFailedUp(corpusProgram(corpusThing("f", "fail: true"), corpusThing("a", "value: two", "f"))),
		},
		{
			name: "after-integrity-error", since: "", setup: setup(corpusUp(single), corpusEdit(failLastSave)),
			update: corpusUp(corpusProgram(corpusThing("a", "value: two"))),
		},
		{
			name: "taint", since: "", setup: setup(corpusUp(one), corpusEdit(taintCorpusResource)),
			update: corpusUp(one),
		},
		{
			name: "target-other-than-taint", since: "", setup: setup(corpusUp(one), corpusEdit(taintCorpusResource)),
			update: corpusUp(corpusProgram(corpusThing("a", "value: one"), corpusThing("b", "value: two")),
				"--target", "urn:pulumi:dev::corpus::corpus:index:Thing::b"),
		},
		{
			name: "refresh-before-update", since: "",
			setup:  setup(corpusUp(corpusProgram(corpusThing("a", "early: true")))),
			update: corpusUp(corpusProgram(corpusThing("a", "early: true, value: two"))),
		},
		{
			name: "bytes", since: corpusBytesSince, setup: setup(corpusUp(single)),
			update: corpusUp(corpusProgram(corpusThing("a", "raw: true"))),
		},
		{
			name: "after-bytes", since: corpusBytesSince,
			setup: setup(corpusUp(corpusProgram(corpusThing("a", "raw: true"), corpusThing("b", "value: one")))),
			update: corpusUp(corpusProgram(
				corpusThing("a", "raw: true"), corpusThing("b", "value: two"),
			)),
		},
		{
			name: "snippet-create", since: corpusSnippetSince, setup: setup(corpusUp(single)),
			update: corpusSnippet("upsert", "s", "--value", "one"),
		},
		{
			name: "snippet-update", since: corpusSnippetSince,
			setup:  setup(corpusUp(single), corpusSnippet("upsert", "s", "--value", "one")),
			update: corpusSnippet("upsert", "s", "--value", "two"),
		},
		{
			name: "snippet-delete", since: corpusSnippetSince,
			setup:  setup(corpusUp(single), corpusSnippet("upsert", "s", "--value", "one")),
			update: corpusSnippet("delete", "s"),
		},
		{
			name: "after-snippet", since: corpusSnippetSince,
			setup:  setup(corpusUp(single), corpusSnippet("upsert", "s", "--value", "one")),
			update: corpusUp(corpusProgram(corpusThing("a", "value: two"))),
		},
		{
			name: "refresh-snippet", since: corpusSnippetSince,
			setup:  setup(corpusUp(single), corpusSnippet("upsert", "s", "--value", "one")),
			update: corpusAfter(refresh, "a=changed"),
		},
		{name: "extension", since: corpusExtensionSince, setup: nil, update: corpusPython(extension)},
		{
			name: "after-extension", since: corpusExtensionSince, setup: setup(corpusPython(extension)),
			update: corpusPython(strings.Replace(extension, `"value": "one"`, `"value": "two"`, 1)),
		},
		{
			name: "refresh-extension", since: corpusExtensionSince, setup: setup(corpusPython(extension)),
			update: refresh,
		},
		{
			name: "state-migration", since: corpusMigrationSince, setup: setup(corpusPython(migrationProgramV1)),
			update: corpusPython(migrationProgramV2),
		},
		{
			name: "state-migration-failed", since: corpusMigrationSince, setup: setup(corpusPython(migrationProgramV1)),
			update: corpusFailedMigration(),
		},
		corpusMigrationAfterRefresh(),
	}
}

// The oldest releases that can run a case.
const (
	corpusBytesSince     = "3.254.0"
	corpusSnippetSince   = "3.262.0"
	corpusExtensionSince = "3.250.0"
	corpusMigrationSince = "3.264.0"
)

// editedCorpusExport returns export after edit changed its deployment.
func editedCorpusExport(export string, edit func(map[string]any)) (string, error) {
	var doc map[string]any
	if err := json.Unmarshal([]byte(export), &doc); err != nil {
		return "", fmt.Errorf("decode the export: %w", err)
	}

	deployment, ok := doc["deployment"].(map[string]any)
	if !ok {
		return "", fmt.Errorf("%w: the export holds no deployment", errUnexpected)
	}

	edit(deployment)

	out, err := json.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("encode the export: %w", err)
	}

	return string(out), nil
}
