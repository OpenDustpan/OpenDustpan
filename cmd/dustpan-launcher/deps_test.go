package main

import (
	"runtime"
	"slices"
	"strings"
	"testing"
)

// goList returns the packages that pkg links, built with no cgo.
func goList(t *testing.T, arch, pkg string) []string {
	t.Helper()

	cmd := goCommand(t, "list", "-deps", pkg)
	cmd.Env = append(cmd.Env, "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)

	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v", pkg, err)
	}

	return strings.Fields(string(out))
}

// TestLinkedDependencies checks what the launcher binary links: no SQL
// driver, no forge, no cgo, and no internal package that the launcher
// contract does not already link. The launcher is the only code of the
// project in the place of a step, so its dependencies are part of the
// attack surface of each job.
func TestLinkedDependencies(t *testing.T) {
	t.Parallel()

	arches := []string{"amd64", "arm64"}
	if !slices.Contains(arches, runtime.GOARCH) {
		arches = append(arches, runtime.GOARCH)
	}

	for _, arch := range arches {
		t.Run(arch, func(t *testing.T) {
			t.Parallel()

			checkLinkedDependencies(t, arch)
		})
	}
}

func checkLinkedDependencies(t *testing.T, arch string) {
	t.Helper()

	const module = "opendustpan.org/opendustpan/"

	forbidden := []string{
		"database/sql",
		"github.com/jackc/pgx",
		"modernc.org/sqlite",
		"github.com/ncruces/go-sqlite3",
		"github.com/mattn/go-sqlite3",
		"github.com/lib/pq",
		module + "pkg/forge",
		module + "pkg/store",
		module + "internal/store",
		module + "internal/api",
		"runtime/cgo",
		module + "pkg/dustpan",
	}

	contract := goList(t, arch, module+"pkg/launcher")

	// The safe errors of an HTTP call link the standard library and the TLS policy.
	// The redirect of the default logger links only the standard library. The
	// log guard escapes control characters in each log line of the
	// launcher. It links only the standard library and internal/ident,
	// which the contract links already. The probe of the isolation of a
	// proxied claim and the job proxy of a claim are part of the binary by
	// design: mode run runs the probe, and mode proxy runs the job proxy as
	// a user of its own. Each links the standard library and the port
	// packages only. The launcher checks the variables that name credential files with
	// pkg/profile, which reads the execution block of a document with
	// internal/execution. That package links the standard library,
	// internal/ident, pkg/job and the YAML decoder of pkg/profile, and the
	// launcher calls none of its functions.
	// The launcher marks the secrets of a profile in the readable
	// plan before the plan leaves the machine of the step. The reader of the plan
	// is the reader of the server, so that both read a plan in the same way. It
	// decodes JSON, and opens no file and no connection.
	// The reader of a file set checks and unpacks uploaded
	// files. It links the standard library and the JSON writer internal/jcs.
	allowed := []string{
		module + "internal/execution",
		module + "internal/planread",
		module + "internal/plansummary",
		module + "internal/textbody",
		module + "internal/tofuplan",
		module + "internal/callerror",
		module + "internal/defaultlog",
		module + "internal/logguard",
		module + "internal/jcs",
		module + "internal/runnerproxysvc",
		module + "internal/source/fileset",
		module + "internal/source/fileset/launcherfiles",
		module + "pkg/runner/runneronly/sandboxroute",
	}

	for _, dep := range goList(t, arch, module+"cmd/dustpan-launcher") {
		for _, prefix := range forbidden {
			if dep == prefix || strings.HasPrefix(dep, prefix+"/") {
				t.Errorf("the launcher links %q, which it must not link", dep)
			}
		}

		// A package for the runner only is no part of the frozen SDK, so each one needs a
		// line in the list too.
		narrow := strings.HasPrefix(dep, module+"internal/") || strings.HasPrefix(dep, module+"pkg/runner/runneronly/")

		if narrow && !slices.Contains(contract, dep) && !slices.Contains(allowed, dep) {
			t.Errorf("the launcher links %q, a package that the launcher contract does not link", dep)
		}
	}
}
