// Package project reads the seha.toml manifest.
package project

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/seha-framework/seha-core-go/i18n"
	"os"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
)

// Unit is one process of a multi-language project.
type Unit struct {
	Name    string `toml:"name"`
	Lang    string `toml:"lang"`
	Gateway bool   `toml:"gateway"`
}

// Manifest is the content of seha.toml.
type Manifest struct {
	Project struct {
		Name    string `toml:"name"`
		Spec    string `toml:"spec"`
		Lang    string `toml:"lang"`
		Version string `toml:"version"`
		Locale  string `toml:"locale"`
	} `toml:"project"`
	UI struct {
		Kind string `toml:"kind"`
	} `toml:"ui"`
	Database struct {
		Driver string `toml:"driver"`
	} `toml:"database"`
	Security struct {
		Profile string `toml:"profile"`
	} `toml:"security"`
	Units []Unit `toml:"unit"`
}

var semver = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

var unitName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

var langs = map[string]bool{"go": true, "php": true, "python": true, "rust": true}

// Load reads and validates root/seha.toml. Without [[unit]], the project is a
// single gateway unit named "app" in the project language.
func Load(root string) (*Manifest, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := r.ReadFile("seha.toml")
	if err != nil {
		return nil, err
	}
	var m Manifest
	md, err := toml.NewDecoder(bytes.NewReader(b)).Decode(&m)
	if err != nil {
		return nil, fmt.Errorf("seha.toml: %w", err)
	}
	if u := md.Undecoded(); len(u) > 0 {
		return nil, fmt.Errorf("seha.toml: unknown key %q", u[0].String())
	}
	if m.Project.Version == "" {
		m.Project.Version = "0.1.0"
	} else if !semver.MatchString(m.Project.Version) {
		return nil, fmt.Errorf("seha.toml: project.version %q is not MAJOR.MINOR.PATCH", m.Project.Version)
	}
	if m.Project.Locale != "" && i18n.Normalize(m.Project.Locale) != m.Project.Locale {
		return nil, fmt.Errorf("seha.toml: project.locale %q: accepted values: %s", m.Project.Locale, strings.Join(i18n.Supported, ", "))
	}
	if len(m.Units) == 0 {
		lang := m.Project.Lang
		if lang == "" {
			lang = "go"
		}
		m.Units = []Unit{{Name: "app", Lang: lang, Gateway: true}}
	}
	seen := map[string]bool{}
	gateways := 0
	for _, u := range m.Units {
		if !unitName.MatchString(u.Name) || seen[u.Name] {
			return nil, fmt.Errorf("seha.toml: invalid or duplicate unit name %q", u.Name)
		}
		if !langs[u.Lang] {
			return nil, fmt.Errorf("seha.toml: unit %s: unknown lang %q", u.Name, u.Lang)
		}
		seen[u.Name] = true
		if u.Gateway {
			gateways++
		}
	}
	if gateways != 1 {
		return nil, errors.New("seha.toml: exactly one unit must have gateway = true")
	}
	return &m, nil
}

// Gateway returns the gateway unit.
func (m *Manifest) Gateway() Unit {
	for _, u := range m.Units {
		if u.Gateway {
			return u
		}
	}
	return Unit{}
}

// Unit returns the named unit.
func (m *Manifest) Unit(name string) (Unit, bool) {
	for _, u := range m.Units {
		if u.Name == name {
			return u, true
		}
	}
	return Unit{}, false
}
