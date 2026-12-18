package main

import (
	"errors"
	"fmt"
	"github.com/seha-framework/seha-core-go/i18n"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/seha-framework/seha-core-go/cut"
)

const cutUsage = `usage:
  lode cut route <id> --method M --path /v1/... --access public|session|scope
                [--scopes a:b,c:d] [--reason "..."] [--unit name] [--rate 10/min/ip] [--status 201]
  lode cut page <id> --path /... --access public|session|scope [--reason "..."] [--scopes a:b]
                [--method GET|POST] [--view name] [--redirect /...]
  lode cut gallery <model>
  lode cut handler <id>
  lode cut model <name> --field name:type[:option...] [--field ...]
  lode cut model <name> --sync
  lode cut account --field name:type[:option...] [--field ...]
  lode cut controller <resource> [--model m] [--page] [--path /...] [--access public|session|scope]
                [--reason "..."] [--write-reason "..."] [--actions index,show,create,update,delete]`

func cmdCut(root string, args []string, out, errw io.Writer) int {
	if len(args) < 2 {
		fmt.Fprintln(errw, i18n.T(cutUsage))
		return 2
	}
	var files []string
	var err error
	switch args[0] {
	case "model":
		return cutModel(root, args[1], args[2:], out, errw)
	case "account":
		return cutModel(root, "account", args[1:], out, errw)
	case "controller":
		return cutController(root, args[1], args[2:], out, errw)
	case "gallery":
		if len(args) != 2 {
			fmt.Fprintln(errw, i18n.T(cutUsage))
			return 2
		}
		files, err = cut.Gallery(root, args[1])
	case "handler":
		if len(args) != 2 {
			fmt.Fprintln(errw, i18n.T(cutUsage))
			return 2
		}
		files, err = cut.Handler(root, args[1])
	case "route", "page":
		s := cut.Spec{ID: args[1]}
		rest := args[2:]
		for i := 0; i < len(rest); i++ {
			if i+1 >= len(rest) {
				fmt.Fprintln(errw, i18n.T(cutUsage))
				return 2
			}
			v := rest[i+1]
			switch rest[i] {
			case "--method":
				s.Method = v
			case "--path":
				s.Path = v
			case "--access":
				s.Access = v
			case "--scopes":
				s.Scopes = strings.Split(v, ",")
			case "--reason":
				s.Reason = v
			case "--unit":
				s.Unit = v
			case "--rate":
				s.Rate = v
			case "--view":
				s.View = v
			case "--redirect":
				s.Redirect = v
			case "--status":
				n, convErr := strconv.Atoi(v)
				if convErr != nil {
					fmt.Fprintln(errw, i18n.T(cutUsage))
					return 2
				}
				s.Status = n
			default:
				fmt.Fprintln(errw, i18n.T(cutUsage))
				return 2
			}
			i++
		}
		if args[0] == "page" && s.Method == "" {
			s.Method = "GET"
		}
		if s.Method == "" || s.Path == "" || s.Access == "" || (args[0] == "route" && (s.View != "" || s.Redirect != "")) {
			fmt.Fprintln(errw, i18n.T(cutUsage))
			return 2
		}
		if args[0] == "page" {
			files, err = cut.Page(root, s)
		} else {
			files, err = cut.Route(root, s)
		}
	default:
		fmt.Fprintln(errw, i18n.T(cutUsage))
		return 2
	}
	if err != nil {
		i18n.Fprintf(errw, "lode cut: nothing was changed\n%s\n", indent(err))
		return 1
	}
	for _, f := range files {
		fmt.Fprintln(out, "  "+f)
	}
	fmt.Fprintln(out, i18n.T("Complete the schemas, then: ./lode contract:emit"))
	return 0
}

// cmdSift empties var/cache, and var/tmp with --all. Links are removed, never followed.
func cmdSift(root string, args []string, out, errw io.Writer) int {
	dirs := []string{"cache"}
	switch {
	case len(args) == 1 && args[0] == "--all":
		dirs = append(dirs, "tmp")
	case len(args) != 0:
		fmt.Fprintln(errw, i18n.T("usage: lode sift [--all]"))
		return 2
	}
	for _, d := range dirs {
		p := filepath.Join(root, "var", d)
		fi, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !fi.IsDir() {
			i18n.Fprintf(errw, "lode sift: var/%s is not a folder\n", d)
			return 1
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			i18n.Fprintf(errw, "lode sift: %v\n", err)
			return 1
		}
		for _, e := range entries {
			if err := os.RemoveAll(filepath.Join(p, e.Name())); err != nil {
				i18n.Fprintf(errw, "lode sift: %v\n", err)
				return 1
			}
		}
		i18n.Fprintf(out, "var/%-6s emptied (%d entries)\n", d, len(entries))
	}
	return 0
}

func cutModel(root, name string, args []string, out, errw io.Writer) int {
	if len(args) == 1 && args[0] == "--sync" {
		f, err := cut.SyncModel(root, name)
		if err != nil {
			i18n.Fprintf(errw, "lode cut: %v\n", err)
			return 1
		}
		fmt.Fprintln(out, "  "+f)
		return 0
	}
	var fields []string
	for i := 0; i < len(args); i += 2 {
		if args[i] != "--field" || i+1 >= len(args) {
			fmt.Fprintln(errw, i18n.T(cutUsage))
			return 2
		}
		fields = append(fields, args[i+1])
	}
	if len(fields) == 0 {
		fmt.Fprintln(errw, i18n.T(cutUsage))
		return 2
	}
	cutFn := func() ([]string, error) { return cut.Model(root, name, fields, time.Now()) }
	if name == "account" {
		cutFn = func() ([]string, error) { return cut.Account(root, fields, time.Now()) }
	}
	files, err := cutFn()
	if err != nil {
		i18n.Fprintf(errw, "lode cut: nothing was changed\n%s\n", indent(err))
		return 1
	}
	for _, f := range files {
		fmt.Fprintln(out, "  "+f)
	}
	fmt.Fprintln(out, i18n.T("Then: ./lode strata:lay"))
	return 0
}

func cutController(root, name string, args []string, out, errw io.Writer) int {
	s := cut.ControllerSpec{Name: name}
	for i := 0; i < len(args); i++ {
		if args[i] == "--page" {
			s.Page = true
			continue
		}
		if i+1 >= len(args) {
			fmt.Fprintln(errw, i18n.T(cutUsage))
			return 2
		}
		v := args[i+1]
		switch args[i] {
		case "--model":
			s.Model = v
		case "--path":
			s.Path = v
		case "--access":
			s.Access = v
		case "--reason":
			s.Reason = v
		case "--write-reason":
			s.WriteReason = v
		case "--actions":
			s.Actions = strings.Split(v, ",")
		default:
			fmt.Fprintln(errw, i18n.T(cutUsage))
			return 2
		}
		i++
	}
	files, err := cut.Controller(root, s)
	if err != nil {
		i18n.Fprintf(errw, "lode cut: nothing was changed\n%s\n", indent(err))
		return 1
	}
	for _, f := range files {
		fmt.Fprintln(out, "  "+f)
	}
	if main, err := os.ReadFile(filepath.Join(root, "app", "main.go")); err == nil && !strings.Contains(string(main), "mvc.Mount") {
		fmt.Fprintln(out, i18n.T("app/main.go does not mount the controllers yet: call mvc.Mount(k, mvc.Options{DB: db, CursorKey: sessions.CursorKey()}, controllers.All()) after sessions.Register(k)"))
	}
	return 0
}
