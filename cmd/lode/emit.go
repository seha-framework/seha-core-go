package main

import (
	"bytes"
	"fmt"
	"github.com/seha-framework/seha-core-go/i18n"
	"io"
	"os"
	"path/filepath"

	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/project"
)

// cmdEmit writes contract/emitted/openapi.json and client.d.ts. With --check it
// writes nothing and fails when a file is missing or out of date.
func cmdEmit(root string, args []string, out, errw io.Writer) int {
	openapi, ts, checkOnly := false, false, false
	for _, a := range args {
		switch a {
		case "--openapi":
			openapi = true
		case "--ts":
			ts = true
		case "--check":
			checkOnly = true
		default:
			fmt.Fprintln(errw, i18n.T("usage: lode contract:emit [--openapi] [--ts] [--check]"))
			return 2
		}
	}
	if !openapi && !ts {
		openapi, ts = true, true
	}
	m, err := project.Load(root)
	if err != nil {
		i18n.Fprintf(errw, "lode contract:emit: %v\n", err)
		return 1
	}
	c, err := contract.Load(root)
	if err != nil {
		i18n.Fprintf(errw, "lode contract:emit: invalid contract\n%s\n", indent(err))
		return 1
	}
	type file struct {
		name string
		data func() ([]byte, error)
	}
	var files []file
	if openapi {
		files = append(files, file{"openapi.json", func() ([]byte, error) { return c.OpenAPI(m.Project.Name, m.Project.Version) }})
	}
	if ts {
		files = append(files, file{"client.d.ts", c.TypeScript})
	}
	dir := filepath.Join(root, "contract", "emitted")
	stale := false
	for _, f := range files {
		b, err := f.data()
		if err != nil {
			i18n.Fprintf(errw, "lode contract:emit: %v\n", err)
			return 1
		}
		target := filepath.Join(dir, f.name)
		rel := filepath.ToSlash(filepath.Join("contract", "emitted", f.name))
		if checkOnly {
			cur, err := os.ReadFile(target)
			if err != nil || !bytes.Equal(cur, b) {
				i18n.Fprintf(out, "%-32s out of date\n", rel)
				stale = true
			} else {
				i18n.Fprintf(out, "%-32s up to date\n", rel)
			}
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			i18n.Fprintf(errw, "lode contract:emit: %v\n", err)
			return 1
		}
		if err := writeAtomic(target, b, 0o644); err != nil {
			i18n.Fprintf(errw, "lode contract:emit: %v\n", err)
			return 1
		}
		fmt.Fprintf(out, "%-32s %d routes\n", rel, len(c.Routes))
	}
	if stale {
		fmt.Fprintln(errw, i18n.T("lode contract:emit: run again without --check to regenerate"))
		return 1
	}
	return 0
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".emit-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
