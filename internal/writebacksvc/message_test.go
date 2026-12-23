package writebacksvc_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/job"
)

// acting are texts that a Git host acts on, or that can break a line.
func acting() []string {
	return []string{
		"a\nDustpan-Job: job-2",
		"a\rb",
		"a\u2028b",
		"a\u202eb",
		"Ada <x>",
		"closes #12",
		"GH-12",
		"fixes gh-12",
		"@org/team",
		"www.example.com",
		"https://example.com",
		"ada@example.com",
		"[skip ci]",
		"`code`",
		"a\x00b",
		"\xff",
	}
}

func TestMessageName(t *testing.T) {
	t.Parallel()

	const address = "42+ada@users.noreply.github.com"

	for _, name := range append(acting(), "", " ", "42", "...", strings.Repeat("a", 101)) {
		for _, a := range []string{"", address} {
			w := newDelivery(t)
			w.starter = writebacksvc.Starter{Name: name, Address: a}
			w.mustDeliver()

			req := w.commits[jobBranch]
			if req.Author != (forge.Person{Name: "", Email: ""}) || strings.Contains(req.Message, "Started by") ||
				strings.Contains(req.Message, "@") || len(name) > 3 && strings.Contains(req.Message, name) {
				t.Errorf("name %q: author = %+v, message = %q", name, req.Author, req.Message)
			}
		}
	}

	for _, name := range []string{"Ada", "Zoë O'Neil-Smith", "李 小龍", "J. R. (Bob) Lee, Jr."} {
		w := newDelivery(t)
		w.starter = writebacksvc.Starter{Name: name, Address: ""}
		w.mustDeliver()

		if m := w.commits[jobBranch].Message; !strings.Contains(m, "\n\nStarted by "+name+".\n\n") {
			t.Errorf("name %q: message = %q", name, m)
		}
	}
}

func TestMessageAddress(t *testing.T) {
	t.Parallel()

	for _, address := range []string{"ada", "a@example.com\nX: y", "a@b> <c@d", "a b@example.com", "a@b@c", "@b", "a@"} {
		w := newDelivery(t)
		w.starter = writebacksvc.Starter{Name: "Ada", Address: address}
		w.mustDeliver()

		req := w.commits[jobBranch]
		if req.Author != (forge.Person{Name: "", Email: ""}) || !strings.Contains(req.Message, "Started by Ada.") ||
			strings.Contains(req.Message, address+"\n") {
			t.Errorf("address %q: author = %+v, message = %q", address, req.Author, req.Message)
		}
	}
}

// TestMessageCountsTheOtherNames gives keys and a path that a message cannot
// have. The commit has them, and the message only counts them.
func TestMessageCountsTheOtherNames(t *testing.T) {
	t.Parallel()

	w := newDelivery(t)
	w.job.Spec.Edits = []job.FileEdit{
		{Path: "net.auto.tfvars.json", Keys: map[string][]byte{"size": []byte("1"), "gh-12": []byte("1")}},
		{Path: "gh-13.tfvars.json", Keys: map[string][]byte{"other": []byte("1")}},
	}
	w.mustDeliver()

	req := w.commits[jobBranch]
	want := "    \"live/net.auto.tfvars.json\"\n      \"size\"\n      1 other key\n    1 other file\n\nDustpan-Job: job-1"

	if !strings.HasSuffix(req.Message, want) || strings.Contains(req.Message, "gh-1") || len(req.Changes) != 2 {
		t.Errorf("message = %q, want the end %q", req.Message, want)
	}

	if body := w.body; strings.Contains(body, "gh-1") || !strings.Contains(body, "1 other key") {
		t.Errorf("body = %q", body)
	}
}

func TestMessageUnit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ tool, name, file, want string }{
		{"opentofu", "net", "net.auto.tfvars.json", "Change the config of net"},
		{"opentofu", "gh-12", "net.auto.tfvars.json", "Change the config of a workspace"},
		{"pulumi", "shop/dev", "Pulumi.dev.yaml", "Change the config of shop/dev"},
		{"pulumi", "gh-12/dev", "Pulumi.dev.yaml", "Change the config of a stack"},
	} {
		w := newDelivery(t)
		w.job.Spec.Unit = unitOf(t, tc.tool, tc.name)

		key := "size"
		if tc.tool == "pulumi" {
			key = "app:size"
		}

		w.job.Spec.Edits = []job.FileEdit{{Path: tc.file, Keys: map[string][]byte{key: []byte("1")}}}
		w.mustDeliver()

		if title, _, _ := strings.Cut(w.commits[jobBranch].Message, "\n"); title != tc.want || w.title != tc.want {
			t.Errorf("title = %q and %q, want %q", title, w.title, tc.want)
		}
	}
}
