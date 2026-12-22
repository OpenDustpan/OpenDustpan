package main

import (
	"debug/elf"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// TestStaticBinary checks the Linux release builds without running them.
// A step image need not contain a dynamic linker or shared libraries.
func TestStaticBinary(t *testing.T) {
	t.Parallel()

	for arch, machine := range map[string]elf.Machine{
		"amd64": elf.EM_X86_64,
		"arm64": elf.EM_AARCH64,
	} {
		t.Run(arch, func(t *testing.T) {
			t.Parallel()

			bin := filepath.Join(t.TempDir(), launcher.Binary)
			cmd := goCommand(t, "build", "-ldflags", "-X main.version=test", "-o", bin, ".")
			cmd.Env = append(cmd.Env, "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)

			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("build the launcher: %v\n%s", err, out)
			}

			checkStaticLauncher(t, bin, machine)
		})
	}
}

func checkStaticLauncher(t *testing.T, bin string, machine elf.Machine) {
	t.Helper()

	file, err := elf.Open(bin)
	if err != nil {
		t.Fatalf("open the launcher as ELF: %v", err)
	}

	if file.Machine != machine {
		t.Errorf("ELF machine = %v, want %v", file.Machine, machine)
	}

	for _, prog := range file.Progs {
		if prog.Type == elf.PT_INTERP || prog.Type == elf.PT_DYNAMIC {
			t.Errorf("the static launcher has a %v segment", prog.Type)
		}
	}

	if err = file.Close(); err != nil {
		t.Errorf("close the launcher: %v", err)
	}
}
