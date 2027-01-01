package execution_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/internal/execution"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/job"
)

// digest is a digest with the right form.
const digest = "@sha256:abababababababababababababababababababababababababababababababab"

// image is a valid image reference.
const image = "r.example/tofu" + digest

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
		"block": func(b string) (execution.Block, error) {
			// The key gives the place of an error, and ParseBlock has none.
			return execution.ParseBlock([]byte(b))
		},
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
			Outputs: []job.Output{job.FileOutput(job.OutputPlanApply, "plan.bin")},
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

	plan := func() [2]job.Step {
		t.Helper()

		steps, ok := b.Commands(job.OperationPlan)
		if !ok || len(steps) != 2 || len(steps[0].Args) == 0 || steps[0].Env == nil || len(steps[1].Outputs) == 0 {
			t.Fatalf("incomplete plan commands: %+v", steps)
		}

		return [2]job.Step(steps)
	}

	got := plan()
	got[0].Args[0], got[0].Env["TF_IN_AUTOMATION"], got[1].Outputs[0] = "sh", "0", job.FileOutput(
		job.OutputPlanApply,
		"other",
	)

	again := plan()
	if again[0].Args[0] != "tofu" || again[0].Env["TF_IN_AUTOMATION"] != "1" ||
		again[1].Outputs[0].Path() != "plan.bin" {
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

				b, err := parse("image: " + image + "\n" + field)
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
		"duplicate key":       {"image: " + image + "\nimage: " + image, "twice"},
		"duplicate operation": {strings.Replace(step, "%s}]}", "}], plan: []}", 1), "twice"},
		"duplicate variable":  {withField("env: {A: 1, A: 2}"), "twice"},
		"anchor":              {"timeouts: &a {plan: 1h}", "anchors"},
		"alias":               {"timeouts: {plan: &a 1h, apply: *a}", "anchors"},
		"merge key":           {"<<: {image: x}", "merge keys"},
		"binary":              {"image: !!binary YQ==", "tags"},
		"other tag":           {"image: !x a", "tags"},
		"core tag":            {withField("env: {A: !!int hello}"), "tags"},
		"tag of a map":        {"timeouts: !x {plan: 1h}", "tags"},
		"tag of a list":       {withField("env: {}, outputs: !x []"), "tags"},
		"null":                {"image:", "leave out a key"},
		"null argument":       {strings.Replace(withField("dir: a"), "[tofu]", "[tofu, ~]", 1), "leave out a key"},
		"expression":          {withField("env: {A: '${secrets.a}'}"), "expressions"},
		"expression in a key": {withField("env: {'${a}': b}"), "expressions"},
		"key that is a list":  {"[a]: b", "a key must be a text"},
		"block is a list":     {"[]", "must be a map"},
		"image is a map":      {"image: {a: b}", "must be a text"},
		"commands is a list":  {"commands: []", "must be a map"},
		"operation is a map":  {"commands: {plan: {}}", "must be a list"},
		"no step":             {"commands: {plan: []}", "1 to 64 steps"},
		"command is a text":   {"commands: {plan: [tofu]}", "must be a map"},
		"args is a text": {
			"commands: {plan: [{name: a, role: tool, phase: plan, args: tofu}]}",
			"must be a list",
		},
		"argument is a map": {
			"commands: {plan: [{name: a, role: tool, phase: plan, args: [{a: b}]}]}",
			"must be a text",
		},
		"variable is a map":     {withField("env: {A: {$secret: x}}"), "must be a text"},
		"credential variable":   {withField("env: {AWS_SECRET_ACCESS_KEY: x}"), "carries a credential"},
		"directory outside":     {withField("dir: ../x"), "code directory"},
		"outputs is a map":      {withField("outputs: {}"), "must be a list"},
		"flag is a text":        {withField("allowFailure: 'true'"), "true or false"},
		"unknown output, map":   {withField("outputs: [{url: {a: b}}]"), "has no field"},
		"hidden character":      {withField("env: {A: \"\u202Ex\"}"), "hidden characters"},
		"escape character":      {withField("env: {A: \"\\e[2K\"}"), "hidden characters"},
		"hidden in a key":       {"\"a\\u200Bb\": 1", "hidden characters"},
		"step timeout small":    {withField("timeout: 999us"), "a timeout must be from 1s"},
		"step timeout, 1 below": {withField("timeout: 999ms"), "a timeout must be from 1s"},
		"step timeout zero":     {withField("timeout: 0s"), "a timeout must be from"},
		"step timeout long":     {withField("timeout: 25h"), "a timeout must be from"},
		"timeout, no unit":      {"timeouts: {plan: 60}", "a duration"},
		"phase timeout zero":    {"timeouts: {plan: 0s}", "a timeout must be from"},
		"phase timeout short":   {"timeouts: {plan: 59s}", "a timeout must be from"},
		"phase timeout long":    {"timeouts: {plan: 24h1s}", "a timeout must be from"},
		"phase timeout minus":   {"timeouts: {plan: -1h}", "a timeout must be from"},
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
		"second document": {"image: " + image + "\n---\nimage: " + image, "more than one"},
		"second, broken":  {"image: " + image + "\n---\n[", "more than one"},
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
		"other key":   {file("image: "+image) + "pool: big\n", "has no field"},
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

	empty, err := execution.Encode(size(1))
	if err != nil {
		t.Fatal(err)
	}

	most := execution.MaxBytes - len(empty) + 1

	if _, err = execution.ParseNode(size(most)); err != nil {
		t.Errorf("a block at the limit: %v", err)
	}

	// The text of a block that ParseNode accepts is what the start of a job reads.
	text, err := execution.Encode(size(most))
	if err != nil {
		t.Fatal(err)
	}

	if _, err = execution.ParseBlock(text); err != nil {
		t.Errorf("the text of a block at the limit: %v", err)
	}

	if _, err = execution.ParseBlock(append(text, '\n')); !errors.Is(err, execution.ErrLimit) {
		t.Errorf("a text above the limit: %v, want ErrLimit", err)
	}

	if _, err = execution.ParseNode(size(most + 1)); !errors.Is(err, execution.ErrLimit) {
		t.Errorf("a block above the limit: %v, want ErrLimit", err)
	}
}

// TestImage sends image references to the block. The registry must be in the text.
func TestImage(t *testing.T) {
	t.Parallel()

	long := "r.example/" + strings.Repeat("a", 255-len("r.example/"))

	for ref, valid := range map[string]bool{
		"r.example/tofu":              true,
		"r.example:5000/a/b_c/d-e":    true,
		"r-1.example/a__b/c--d:1.9-x": true,
		"localhost/tofu":              true,
		"registry:5000/tofu":          true,
		"r.example:65535/tofu":        true,
		long:                          true,
		long + "a":                    false,
		"tofu":                        false,
		"team/tofu":                   false,
		"r.example:5000":              false,
		"r.example:65536/tofu":        false,
		"r.example/tofu:1.9-Alpine":   false,
		"R.example/tofu":              false,
		"r.example/a..b":              false,
		"r.example/a___b":             false,
		"r.example-/x":                false,
		"r..example/x":                false,
		"r.example/../x":              false,
		"r.example//x":                false,
		"r.example/x/":                false,
		"--privileged":                false,
		"r.example/a b":               false,
		"https://r.example/x":         false,
		"r.example/x@sha256:abcd":     false,
		"user:secret@r.example/x":     false,
		"r.example/x:" + strings.Repeat("a", 129): false,
	} {
		b, err := parseNode("image: " + ref + digest)
		if (err == nil) != valid || valid && b.Image() != ref+digest {
			t.Errorf("%s: err = %v, want valid %v", ref, err, valid)
		}
	}

	for _, ref := range []string{"r.example/tofu", "r.example/tofu:1.9", "r.example/tofu@sha256:abcd", image + "0"} {
		if _, err := parseNode("image: " + ref); !errors.Is(err, execution.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", ref, err)
		}
	}

	if _, err := parseNode("image: \"" + image + "\\n\""); !errors.Is(err, execution.ErrInvalid) {
		t.Errorf("a line break after the digest: err = %v, want ErrInvalid", err)
	}
}

// TestScriptKeepsItsLines checks that a script argument can hold lines and tabs.
func TestScriptKeepsItsLines(t *testing.T) {
	t.Parallel()

	b, err := parseNode("commands: {plan: [{name: a, role: tool, phase: plan, args: [sh, -c, \"a\\n\\tb\"]}]}")
	if err != nil {
		t.Fatal(err)
	}

	steps, ok := b.Commands(job.OperationPlan)
	if !ok || len(steps) != 1 || len(steps[0].Args) != 3 || steps[0].Args[2] != "a\n\tb" {
		t.Errorf("plan = %+v, want the script with its line break and tab", steps)
	}
}

// TestParseNodeRefusesOtherNodes gives ParseNode nodes that no text of a file gives.
func TestParseNodeRefusesOtherNodes(t *testing.T) {
	t.Parallel()

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("a: &x {}\nexecution: *x"), &doc); err != nil {
		t.Fatal(err)
	}

	for name, n := range map[string]*yaml.Node{
		"nil": nil, "zero": new(yaml.Node), "alias": doc.Content[0].Content[3],
	} {
		_, err := execution.ParseNode(n)
		if !errors.Is(err, execution.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}

		if name == "alias" && !strings.Contains(err.Error(), "aliases are not allowed") {
			t.Errorf("alias: err = %v, want the refusal of an alias", err)
		}
	}
}

// TestErrorTextIsSafe checks each error text that can repeat hostile text: it is short,
// it has one line and it is an error of this package only.
func TestErrorTextIsSafe(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("Z", 5000)

	for name, text := range map[string]string{
		"key":            "\"x\\nlevel=ERROR\": 1",
		"key of output":  withField(`outputs: [{"x\nlevel=ERROR msg=forged": []}]`),
		"long key":       long + ": 1",
		"unknown anchor": "image: *" + long,
		"key twice":      `{"x\nlevel=ERROR": 1, "x\nlevel=ERROR": 2}`,
		"key of env":     withField(`env: {"x\nlevel=ERROR": 1, "x\nlevel=ERROR": 2}`),
		"directory":      withField("dir: ../" + long),
		"directory line": withField(`dir: "../x\nlevel=ERROR"`),
		"role":           strings.Replace(withField("dir: a"), "role: tool", "role: "+long, 1),
		"program":        strings.Replace(withField("dir: a"), "[tofu]", "[a/"+long+"]", 1),
		"variable":       withField("env: {" + long + "-: a}"),
	} {
		_, err := execution.Parse([]byte(file(text)))
		if !errors.Is(err, execution.ErrInvalid) || errors.Is(err, job.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid of this package only", name, err)

			continue
		}

		if msg := err.Error(); len(msg) > 500 || strings.ContainsFunc(msg, ident.IsHiddenRune) {
			t.Errorf("%s: the text has %d bytes: %q", name, len(msg), msg)
		}
	}
}

// TestTextThatTheEncoderChanges sends a folded text that the YAML encoder writes as another
// text. A start reads the block through the encoder, so the job would run another command. The
// same text in quotes is valid.
func TestTextThatTheEncoderChanges(t *testing.T) {
	t.Parallel()

	const block = "commands:\n  plan:\n  - name: a\n    role: tool\n    phase: plan\n    args:\n    - sh\n    - "

	_, err := parseNode(block + ">\n      a\n      b\n        c\n      d\n")
	if !errors.Is(err, execution.ErrInvalid) || !strings.Contains(err.Error(), "line 10") ||
		!strings.Contains(err.Error(), "in quotes") {
		t.Errorf("folded text: err = %v, want ErrInvalid that names the line and quotes", err)
	}

	for _, text := range []string{
		`"a b\n  c\nd\n"`, "|\n      a b\n        c\n      d\n", "|\n\n      a\n      b\n", "|2\n          a\n        b\n",
	} {
		if _, err := parseNode(block + text); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
}

// TestLimitIsPinned fails for a change of the limit, which the reference names.
func TestLimitIsPinned(t *testing.T) {
	t.Parallel()

	if execution.MaxBytes != 65536 {
		t.Errorf("MaxBytes = %d, want 65536", execution.MaxBytes)
	}
}
