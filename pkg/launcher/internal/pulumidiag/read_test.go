package pulumidiag_test

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/internal/pulumidiag"
)

const start = `{"steps":[],"diagnostics":[`

func TestHostileDiagnostics(t *testing.T) {
	t.Parallel()
	for name, doc := range map[string]string{
		"duplicate":         start + `{"severity":"error","severity":"info","message":"text"}]}`,
		"escaped duplicate": start + `{"severity":"error","sever\u0069ty":"info","message":"text"}]}`,
		"corrupt":           start + `],"maybeCorrupt":true}`,
		"escape":            start + `{"severity":"info","message":"\u001b[0m"}]}`,
		"resource":          start + `{"severity":"info","message":"hi","urn":"bad\rname"}]}`,
		"severity":          start + `{"severity":"other","message":"hi"}]}`,
		"shape":             start + `{"severity":"info","message":42}]}`,
		"tail":              start + `{"severity":"info","message":"hi"}]} {}`,
		"step":              `{"steps":[{"op":"create"}]}`,
		"depth":             start + `],"x":` + strings.Repeat("[", 64) + strings.Repeat("]", 64) + "}",
		"token":             start + `],"x":"` + strings.Repeat("x", 1<<20) + `"}`,
		"invalid UTF-8":     start + `],"x":"` + "\xff" + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if report, ok := pulumidiag.Read(strings.NewReader(doc)); ok || report.Lines != "" {
				t.Fatal("released an invalid document")
			}
		})
	}
}

func TestDiagnosticBounds(t *testing.T) {
	t.Parallel()
	const last = `{"severity":"error","message":"error: last"}]}`
	for _, n := range []int{1, 17} {
		size := 65535
		if n == 1 {
			size++
		}
		message := `{"severity":"info","message":"` + strings.Repeat("a", size) + `"},`
		report, ok := pulumidiag.Read(strings.NewReader(start + strings.Repeat(message, n) + last))
		if !ok || !report.Failed || !strings.Contains(report.Lines, "omitted") || len(report.Lines) > 1<<20 ||
			strings.Count(report.Lines, "a") > 15*65535+10 ||
			n == 1 && strings.Contains(report.Lines, "aaa") {
			t.Fatalf("messages %d, accepted %v, failed %v, log bytes %d", n, ok, report.Failed, len(report.Lines))
		}
	}
}

func TestDiagnosticsOfRealPreviews(t *testing.T) {
	t.Parallel()
	root, err := os.OpenRoot("../../../../internal/pulumiplan/testdata")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	for _, name := range []string{"preview", "quiet", "options", "pending-delete", "replace-steps", "refresh"} {
		data, err := root.ReadFile(name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		report, ok := pulumidiag.Read(strings.NewReader(string(data)))
		if !ok || report.Failed || name == "preview" && !strings.Contains(report.Lines, "default_1_1_0: warning:") {
			t.Fatalf("%s: accepted %v, failed %v", name, ok, report.Failed)
		}
	}
}

func FuzzDiagnostics(f *testing.F) {
	f.Add(start + `{"severity":"error","message":"error: problem"}]}`)
	f.Add(start + `],"steps":[]}`)
	f.Fuzz(func(t *testing.T, doc string) {
		report, ok := pulumidiag.Read(strings.NewReader(doc))
		if !ok && report.Lines != "" || len(report.Lines) > 1<<20 {
			t.Fatal("released invalid or excessive text")
		}
	})
}

func TestDiagnosticObjectLimit(t *testing.T) {
	t.Parallel()
	var doc strings.Builder
	doc.WriteString(start + `],"config":{`)
	for i := range 4096 {
		doc.WriteString(`"` + strconv.Itoa(i) + `":0,`)
	}
	doc.WriteString(`"extra":0}}`)
	if _, ok := pulumidiag.Read(strings.NewReader(doc.String())); ok {
		t.Fatal("accepted 4097 keys")
	}
}
