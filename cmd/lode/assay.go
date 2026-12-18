package main

import (
	"fmt"
	"github.com/seha-framework/seha-core-go/i18n"
	"io"
	"strings"

	"github.com/seha-framework/seha-core-go/assay"
)

var controlLabels = map[string]string{
	"routes": "routes", "config": "configuration", "sql": "SQL access",
	"secrets": "secrets", "deps": "dependencies", "crypto": "cryptography",
}

func cmdAssay(root string, args []string, out, errw io.Writer) int {
	o := assay.Options{Vulncheck: true}
	strict := false
	for _, a := range args {
		switch a {
		case "--offline":
			o.Vulncheck = false
		case "--strict":
			strict = true
		default:
			fmt.Fprintln(errw, i18n.T("usage: lode assay [--offline] [--strict]"))
			return 2
		}
	}
	findings := assay.Run(root, o)
	by := map[string][]assay.Finding{}
	for _, f := range findings {
		by[f.Control] = append(by[f.Control], f)
	}
	failed := false
	for _, c := range assay.Controls {
		fs := by[c]
		status := "ok"
		for _, f := range fs {
			if f.Level == assay.Fail || strict {
				status, failed = i18n.T("FAILED"), true
				break
			}
			status = i18n.T("warning")
		}
		fmt.Fprintf(out, "%-15s %s\n", i18n.T(controlLabels[c]), status)
		for _, f := range fs {
			mark := "  ✗ "
			if f.Level == assay.Warn {
				mark = "  ! "
			}
			fmt.Fprintln(out, mark+strings.ReplaceAll(f.String(), "\n", "\n    "))
		}
	}
	if failed {
		return 1
	}
	return 0
}
