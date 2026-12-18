// Package repotest lets tests that read the shared cases or the other cores
// skip when this core is checked out on its own.
package repotest

import (
	"os"
	"path/filepath"
	"testing"
)

// Root returns the root of the SEHA repository (the folder holding spec/
// and cores/), or skips the test when there is none above the working
// directory.
func Root(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Skip("no working directory:", err)
	}
	for {
		if isDir(filepath.Join(dir, "spec", "conformance")) && isDir(filepath.Join(dir, "cores", "go")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Skip("needs the SEHA repository (spec/ and cores/): this core is checked out alone")
		}
		dir = parent
	}
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
