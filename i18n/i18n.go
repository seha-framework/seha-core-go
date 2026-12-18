// Package i18n translates the messages people read. Messages are written in
// English in the code; fr.json maps each one to its French form. A message
// missing from the catalogue is shown in English.
package i18n

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
)

//go:embed fr.json
var frJSON []byte

// Supported lists the locales with a catalogue, English first.
var Supported = []string{"en", "fr"}

var (
	catalogs = map[string]map[string]string{}
	current  atomic.Value
)

func init() {
	fr := map[string]string{}
	if err := json.Unmarshal(frJSON, &fr); err != nil {
		panic("i18n: fr.json: " + err.Error())
	}
	catalogs["fr"] = fr
	current.Store("en")
}

// Normalize reduces a locale tag such as "fr_FR.UTF-8" or "fr-CA" to a
// supported locale, or "" when it is not supported.
func Normalize(tag string) string {
	tag = strings.ToLower(strings.TrimSpace(tag))
	if i := strings.IndexAny(tag, "_-.@"); i >= 0 {
		tag = tag[:i]
	}
	for _, l := range Supported {
		if tag == l {
			return l
		}
	}
	return ""
}

// SetLocale chooses the language of every later message; an unsupported
// locale means English.
func SetLocale(tag string) {
	l := Normalize(tag)
	if l == "" {
		l = "en"
	}
	current.Store(l)
}

// Locale returns the current locale.
func Locale() string { return current.Load().(string) }

// T returns msg in the current locale.
func T(msg string) string {
	if m, ok := catalogs[Locale()][msg]; ok {
		return m
	}
	return msg
}

// Sprintf formats the translation of format.
func Sprintf(format string, a ...any) string { return fmt.Sprintf(T(format), a...) }

// Errorf returns an error with the translation of format; %w wraps as in fmt.Errorf.
func Errorf(format string, a ...any) error { return fmt.Errorf(T(format), a...) }

// New returns an error whose text is the translation of msg.
func New(msg string) error { return errors.New(T(msg)) }

// Fprintf writes the translation of format to w.
func Fprintf(w io.Writer, format string, a ...any) { fmt.Fprintf(w, T(format), a...) }

// Printf writes the translation of format to standard output.
func Printf(format string, a ...any) { Fprintf(os.Stdout, format, a...) }

var localeLine = regexp.MustCompile(`^\s*locale\s*=\s*"([^"]*)"`)

// Project returns the locale of the project at root: SEHA_LOCALE, then
// `locale` in the [project] table of seha.toml, then English.
func Project(root string) string {
	if l := Normalize(os.Getenv("SEHA_LOCALE")); l != "" {
		return l
	}
	f, err := os.Open(filepath.Join(root, "seha.toml"))
	if err != nil {
		return "en"
	}
	defer f.Close()
	in := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			in = line == "[project]"
			continue
		}
		if m := localeLine.FindStringSubmatch(line); in && m != nil {
			if l := Normalize(m[1]); l != "" {
				return l
			}
		}
	}
	return "en"
}

// System returns the locale of the person at this machine: SEHA_LOCALE,
// LC_ALL, LC_MESSAGES, LANG, then the macOS preference; English otherwise.
func System() string {
	for _, k := range []string{"SEHA_LOCALE", "LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(k); v != "" && v != "C" && v != "POSIX" {
			if l := Normalize(v); l != "" {
				return l
			}
			return "en"
		}
	}
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("defaults", "read", "-g", "AppleLocale").Output(); err == nil {
			if l := Normalize(string(out)); l != "" {
				return l
			}
		}
	}
	return "en"
}

type sentinel struct{ msg string }

func (s *sentinel) Error() string { return T(s.msg) }

// Sentinel returns an error value for errors.Is whose text is translated each
// time it is shown, so that it can be declared at package level.
func Sentinel(msg string) error { return &sentinel{msg} }
