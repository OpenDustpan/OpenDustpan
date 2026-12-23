package execution_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/internal/execution"
	"opendustpan.org/opendustpan/pkg/job"
)

// digest is a digest with the right form.
const digest = "@sha256:abababababababababababababababababababababababababababababababab"

// full is a block with each field, without the key execution.
const full = `image: registry.example:5000/team/tofu:1.9` + digest + `
commands:
  plan:
    - name: init
      role: hook
      phase: plan
      args: [tofu, init, -input=false]
      env: {TF_IN_AUTOMATION: 1}
    - name: plan
      role: tool
      phase: plan
      args: [tofu, plan, -out=plan.bin]
      dir: infra
      timeout: 30m
      allowFailure: true
      outputs: [{kind: plan-apply, path: plan.bin}]
  apply:
    - {name: plan, role: tool, phase: plan, args: [tofu, plan]}
    - {name: apply, role: tool, phase: apply, args: [tofu, apply, plan.bin]}
  refresh:
    - {name: refresh, role: tool, phase: apply, args: [tofu, refresh]}
timeouts: {plan: 1h, apply: 2h30m}
`

// step is a valid command of a plan, with room for one more field.
const step = "commands: {plan: [{name: a, role: tool, phase: plan, args: [tofu]%s}]}"

func withField(field string) string { return strings.Replace(step, "%s", ", "+field, 1) }

// file puts a block under the key execution.
func file(block string) string {
	return "execution:\n  " + strings.ReplaceAll(strings.TrimRight(block, "\n"), "\n", "\n  ") + "\n"
}

// parsers are the two ways to make a block. Each one must refuse a hostile text alone.
func parsers() map[string]func(block string) (execution.Block, error) {
	return map[string]func(string) (execution.Block, error){
		"file": func(b string) (execution.Block, error) { return execution.Parse([]byte(file(b))) },
		"node": parseNode,
	}
}

// parseNode gives the value of the key execution of a larger document to ParseNode. A
// text that the YAML decoder refuses gives ErrInvalid.
func parseNode(block string) (execution.Block, error) {
	var doc struct {
		Execution yaml.Node `yaml:"execution"`
	}

	if err := yaml.Unmarshal([]byte("other: 1\n"+file(block)), &doc); err != nil {
		return execution.Block{}, errors.Join(execution.ErrInvalid, err)
	}

	return execution.ParseNode(&doc.Execution)
}

func TestBlockKeepsEachValue(t *testing.T) {
	t.Parallel()

	want := []job.Step{
		{
			Name: "init", Role: job.RoleHook, Phase: job.PhasePlan, Args: []string{"tofu", "init", "-input=false"},
			Env: map[string]string{"TF_IN_AUTOMATION": "1"},
			Dir: "", Timeout: 0, AllowFailure: false, ChangesResources: false, Outputs: nil,
		},
		{
			Name: "plan", Role: job.RoleTool, Phase: job.PhasePlan, Args: []string{"tofu", "plan", "-out=plan.bin"},
			Env: nil, Dir: "infra", Timeout: 30 * time.Minute, AllowFailure: true, ChangesResources: false,
			Outputs: []job.Output{{Kind: job.OutputPlanApply, Path: "plan.bin"}},
		},
	}

	for name, parse := range parsers() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			b, err := parse(full)
			if err != nil {
				t.Fatal(err)
			}

			if b.Image() != "registry.example:5000/team/tofu:1.9"+digest {
				t.Errorf("image = %q", b.Image())
			}

			if plan, ok := b.Commands(job.OperationPlan); !ok || !reflect.DeepEqual(plan, want) {
				t.Errorf("plan = %+v, %v, want %+v", plan, ok, want)
			}

			if d, ok := b.Timeout(job.PhaseApply); !ok || d != 150*time.Minute {
				t.Errorf("timeout of apply = %v, %v", d, ok)
			}
		})
	}
}

// TestBlockMarksEachChangingStep checks that the server decides which step changes
// resources. The block has no field for it.
func TestBlockMarksEachChangingStep(t *testing.T) {
	t.Parallel()

	b, err := parseNode(full)
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := b.Commands(job.OperationDestroy); ok {
		t.Error("the block has commands for destroy, want the default")
	}

	apply, _ := b.Commands(job.OperationApply)
	if len(apply) != 2 || apply[0].ChangesResources || !apply[1].ChangesResources {
		t.Errorf("apply = %+v, want the step of the apply phase marked", apply)
	}
}

func TestBlockGivesCopies(t *testing.T) {
	t.Parallel()

	b, err := parseNode(full)
	if err != nil {
		t.Fatal(err)
	}

	got, _ := b.Commands(job.OperationPlan)
	got[0].Args[0], got[0].Env["TF_IN_AUTOMATION"], got[1].Outputs[0].Path = "sh", "0", "other"

	again, _ := b.Commands(job.OperationPlan)
	if again[0].Args[0] != "tofu" || again[0].Env["TF_IN_AUTOMATION"] != "1" || again[1].Outputs[0].Path != "plan.bin" {
		t.Errorf("a change of the answer changed the block: %+v", again)
	}
}

func TestEmptyBlockNamesNothing(t *testing.T) {
	t.Parallel()

	b, err := execution.Parse([]byte("execution: {}\n"))
	if err != nil {
		t.Fatal(err)
	}

	_, commands := b.Commands(job.OperationPlan)
	_, timeout := b.Timeout(job.PhasePlan)

	if b.Image() != "" || commands || timeout {
		t.Errorf("block = %+v, want no value", b)
	}
}

// TestBlockFields sends fields that only the administrator of a unit or of a pool sets.
// One such field must refuse the whole block.
func TestBlockFields(t *testing.T) {
	t.Parallel()

	fields := map[string]string{
		"pool":             "pool: big",
		"identity":         "identity: {serviceAccount: admin}",
		"network":          "network: {egress: all}",
		"credentials":      "credentials: [aws]",
		"profile":          "profile: prof-1",
		"changesResources": withField("changesResources: false"),
		"secret":           withField("secret: aws"),
		"step profile":     withField("profile: prof-1"),
		"output field":     withField("outputs: [{kind: plan-apply, path: a, url: x}]"),
		"operation":        "commands: {import: [{name: a, role: tool, phase: apply, args: [tofu]}]}",
		"phase timeout":    "timeouts: {deliver: 1h}",
	}

	for name, field := range fields {
		for way, parse := range parsers() {
			t.Run(name+"/"+way, func(t *testing.T) {
				t.Parallel()

				b, err := parse("image: tofu" + digest + "\n" + field)
				if !errors.Is(err, execution.ErrInvalid) || !strings.Contains(err.Error(), "has no field") {
					t.Fatalf("err = %v, want ErrInvalid that names the field", err)
				}

				if b.Image() != "" {
					t.Error("a refused block gave its image")
				}
			})
		}
	}
}

// TestBlockHostile sends text that is not valid, each one straight to both functions.
func TestBlockHostile(t *testing.T) {
	t.Parallel()

	// Want is a part of the text that only the check of the row gives.
	cases := map[string]struct{ block, want string }{
		"duplicate key":        {"image: a" + digest + "\nimage: b" + digest, "twice"},
		"duplicate operation":  {strings.Replace(step, "%s}]}", "}], plan: []}", 1), "twice"},
		"duplicate variable":   {withField("env: {A: 1, A: 2}"), "twice"},
		"anchor":               {"timeouts: &a {plan: 1h}", "anchors"},
		"alias":                {"timeouts: {plan: &a 1h, apply: *a}", "anchors"},
		"merge key":            {"<<: {image: x}", "merge keys"},
		"binary":               {"image: !!binary YQ==", "must be a text, a number"},
		"other tag":            {"image: !x a", "must be a text, a number"},
		"tag of a map":         {"timeouts: !x {plan: 1h}", "tags"},
		"tag of a list":        {withField("env: {}, outputs: !x []"), "tags"},
		"null":                 {"image:", "leave out a key"},
		"null argument":        {strings.Replace(withField("dir: a"), "[tofu]", "[tofu, ~]", 1), "leave out a key"},
		"expression":           {withField("env: {A: '${secrets.a}'}"), "expressions"},
		"expression in a key":  {withField("env: {'${a}': b}"), "expressions"},
		"key that is a list":   {"[a]: b", "a key must be a text"},
		"block is a list":      {"[]", "must be a map"},
		"image is a map":       {"image: {a: b}", "must be a text"},
		"image with a tag":     {"image: tofu:1.9", "with a digest"},
		"image, short digest":  {"image: tofu@sha256:abcd", "with a digest"},
		"image is an option":   {"image: --privileged" + digest, "with a digest"},
		"image with a space":   {"image: a b" + digest, "with a digest"},
		"image, line after it": {"image: \"tofu" + digest + "\\n\"", "with a digest"},
		"image too long":       {"image: " + strings.Repeat("a", 500) + digest, "with a digest"},
		"commands is a list":   {"commands: []", "must be a map"},
		"operation is a map":   {"commands: {plan: {}}", "must be a list"},
		"no step":              {"commands: {plan: []}", "1 to 64 steps"},
		"command is a text":    {"commands: {plan: [tofu]}", "must be a map"},
		"args is a text": {
			"commands: {plan: [{name: a, role: tool, phase: plan, args: tofu}]}",
			"must be a list",
		},
		"argument is a map": {
			"commands: {plan: [{name: a, role: tool, phase: plan, args: [{a: b}]}]}",
			"must be a text",
		},
		"variable is a map":   {withField("env: {A: {$secret: x}}"), "must be a text"},
		"credential variable": {withField("env: {AWS_SECRET_ACCESS_KEY: x}"), "carries a credential"},
		"directory outside":   {withField("dir: ../x"), "code directory"},
		"outputs is a map":    {withField("outputs: {}"), "must be a list"},
		"flag is a text":      {withField("allowFailure: 'true'"), "true or false"},
		"step timeout zero":   {withField("timeout: 0s"), "a timeout must be from"},
		"step timeout long":   {withField("timeout: 25h"), "a timeout must be from"},
		"timeout, no unit":    {"timeouts: {plan: 60}", "a duration"},
		"phase timeout zero":  {"timeouts: {plan: 0s}", "a timeout must be from"},
		"phase timeout short": {"timeouts: {plan: 59s}", "a timeout must be from"},
		"phase timeout long":  {"timeouts: {plan: 24h1s}", "a timeout must be from"},
		"phase timeout minus": {"timeouts: {plan: -1h}", "a timeout must be from"},
		"apply step in a plan": {
			"commands: {plan: [{name: a, role: tool, phase: apply, args: [tofu]}]}",
			"does not have",
		},
		"plan step in refresh": {
			"commands: {refresh: [{name: a, role: tool, phase: plan, args: [tofu]}]}",
			"does not have",
		},
		"apply with no plan": {
			"commands: {apply: [{name: a, role: tool, phase: apply, args: [tofu]}]}",
			"no step for the phase plan",
		},
		"destroy, plan alone": {
			"commands: {destroy: [{name: a, role: tool, phase: plan, args: [tofu]}]}",
			"no step for the phase apply",
		},
	}

	for name, tc := range cases {
		for way, parse := range parsers() {
			t.Run(name+"/"+way, func(t *testing.T) {
				t.Parallel()

				if _, err := parse(tc.block); !errors.Is(err, execution.ErrInvalid) ||
					!strings.Contains(err.Error(), tc.want) {
					t.Errorf("err = %v, want ErrInvalid with %q", err, tc.want)
				}
			})
		}
	}
}

// TestHostileText sends text that has no block at all, or more than one.
func TestHostileText(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ text, want string }{
		"empty":           {"", "empty"},
		"comment only":    {"# nothing\n", "empty"},
		"not UTF-8":       {"image: \xff", "not valid UTF-8"},
		"UTF-16":          {"\xff\xfe{\x00}\x00", "not valid UTF-8"},
		"not YAML":        {"image: [", "not valid YAML"},
		"second document": {"image: a" + digest + "\n---\nimage: b" + digest, "more than one"},
		"second, broken":  {"image: a" + digest + "\n---\n[", "more than one"},
		"only a text":     {"tofu", "must be a map"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := execution.Parse([]byte(tc.text)); !errors.Is(err, execution.ErrInvalid) ||
				!strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want ErrInvalid with %q", err, tc.want)
			}
		})
	}
}

// TestFileHasOneKey checks the key around the block of a file.
func TestFileHasOneKey(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ text, want string }{
		"no key":      {"{}", "has no key"},
		"other key":   {file("image: a"+digest) + "pool: big\n", "has no field"},
		"profile":     {"schemaVersion: 1\n" + file("{}"), "has no field"},
		"key twice":   {file("{}") + file("{}"), "twice"},
		"block empty": {"execution:\n", "leave out a key"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := execution.Parse([]byte(tc.text)); !errors.Is(err, execution.ErrInvalid) ||
				!strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want ErrInvalid with %q", err, tc.want)
			}
		})
	}
}

// TestLimitCountsTheText puts a file at the limit and one byte above it. The file above
// the limit is not valid YAML, so its error shows that the limit comes first.
func TestLimitCountsTheText(t *testing.T) {
	t.Parallel()

	fill := func(s string, n int) []byte { return []byte(s + "#" + strings.Repeat("x", n-len(s)-1)) }

	if _, err := execution.Parse(fill("execution: {}\n", execution.MaxBytes)); err != nil {
		t.Errorf("a file at the limit: %v", err)
	}

	if _, err := execution.Parse(fill("[\n", execution.MaxBytes+1)); !errors.Is(err, execution.ErrLimit) {
		t.Errorf("a file above the limit: %v, want ErrLimit", err)
	}
}

// TestLimitCountsTheBlockAlone puts a block of a larger document at the limit and one
// byte above it. The other parts of the document do not count.
func TestLimitCountsTheBlockAlone(t *testing.T) {
	t.Parallel()

	size := func(fill int) *yaml.Node {
		block := strings.Replace(step, "%s", ", env: {A: "+strings.Repeat("x", fill)+"}", 1)

		var doc yaml.Node
		text := "other: " + strings.Repeat("y", execution.MaxBytes) + "\n" + file(block)
		if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
			t.Fatal(err)
		}

		return doc.Content[0].Content[3]
	}

	empty, err := yaml.Marshal(size(1))
	if err != nil {
		t.Fatal(err)
	}

	most := execution.MaxBytes - len(empty) + 1

	if _, err := execution.ParseNode(size(most)); err != nil {
		t.Errorf("a block at the limit: %v", err)
	}

	if _, err := execution.ParseNode(size(most + 1)); !errors.Is(err, execution.ErrLimit) {
		t.Errorf("a block above the limit: %v, want ErrLimit", err)
	}
}

// TestLongKeyIsCut checks that the error text does not repeat a long key.
func TestLongKeyIsCut(t *testing.T) {
	t.Parallel()

	_, err := parseNode(strings.Repeat("k", 1000) + ": 1")
	if !errors.Is(err, execution.ErrInvalid) || len(err.Error()) > 200 {
		t.Errorf("err = %v, want a short ErrInvalid", err)
	}
}
