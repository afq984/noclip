package coordcheck_test

import (
	"debug/elf"
	"os"
	"path/filepath"
	"testing"
)

func TestStaticCoordinators(t *testing.T) {
	for name, machine := range map[string]elf.Machine{"AMD64": elf.EM_X86_64, "ARM64": elf.EM_AARCH64} {
		t.Run(name, func(t *testing.T) {
			path := os.Getenv("NOCLIP_COORD_" + name)
			if path == "" {
				t.Skip("Bazel supplies the cross-compiled artifacts")
			}
			if !filepath.IsAbs(path) {
				path = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), path)
			}
			f, err := elf.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if f.Machine != machine || f.Class != elf.ELFCLASS64 || f.Type != elf.ET_EXEC {
				t.Fatalf("unexpected ELF header: %+v", f.FileHeader)
			}
			for _, p := range f.Progs {
				if p.Type == elf.PT_INTERP || p.Type == elf.PT_DYNAMIC {
					t.Fatalf("coordinator needs a dynamic loader: %v", p.Type)
				}
			}
		})
	}
}
