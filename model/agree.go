package model

import (
	"errors"
	"sort"

	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/strata"
)

// Disagreement is one difference between a model and the table the strata
// build. Kind is sql (table changed by SQL strata), no_table, missing (column
// of the model absent from the strata), differs, or extra (column of the
// strata absent from the model).
type Disagreement struct {
	Model  string `json:"model"`
	Column string `json:"column,omitempty"`
	Kind   string `json:"kind"`
	Table  string `json:"-"`
}

// Disagreements replays the declarative operations of the strata and
// compares each resulting table with its model, models in name order.
func (s Set) Disagreements(all []*strata.Stratum) []Disagreement {
	tables := map[string]map[string]data.Column{}
	bySQL := map[string]bool{}
	sqlOnly := false
	for _, st := range all {
		if st.HasOverride() && len(st.Ops) == 0 {
			sqlOnly = true
		}
		for _, op := range st.Ops {
			switch {
			case op.CreateTable != "":
				t := map[string]data.Column{}
				for _, c := range op.Columns {
					t[c.Name] = c
				}
				tables[op.CreateTable] = t
				bySQL[op.CreateTable] = bySQL[op.CreateTable] || st.HasOverride()
			case op.DropTable != "":
				delete(tables, op.DropTable)
			case op.AddColumn != "" && op.Column != nil:
				if t := tables[op.AddColumn]; t != nil {
					t[op.Column.Name] = *op.Column
				}
				bySQL[op.AddColumn] = bySQL[op.AddColumn] || st.HasOverride()
			case op.DropColumn != "" && op.Column != nil:
				delete(tables[op.DropColumn], op.Column.Name)
				bySQL[op.DropColumn] = bySQL[op.DropColumn] || st.HasOverride()
			}
		}
	}
	var out []Disagreement
	for _, name := range s.names() {
		m := s[name]
		if m.VerifiedBy == "sql" {
			continue
		}
		if sqlOnly || bySQL[m.Table] {
			out = append(out, Disagreement{Model: name, Kind: "sql", Table: m.Table})
			continue
		}
		t := tables[m.Table]
		if t == nil {
			out = append(out, Disagreement{Model: name, Kind: "no_table", Table: m.Table})
			continue
		}
		seen := map[string]bool{}
		for _, want := range s.Columns(name) {
			seen[want.Name] = true
			got, ok := t[want.Name]
			if !ok {
				out = append(out, Disagreement{Model: name, Column: want.Name, Kind: "missing"})
				continue
			}
			ref := ""
			if want.Ref != "" {
				ref = want.Ref + ".id"
			}
			od := func(v string) string {
				if v == "" {
					return "restrict"
				}
				return v
			}
			if got.Type != want.Type || got.Length != want.Length || got.Primary != want.Primary ||
				got.Unique != want.Unique || (got.Nullable && !got.Primary) != want.Nullable ||
				got.References != ref || (ref != "" && od(got.OnDelete) != od(want.OnDelete)) {
				out = append(out, Disagreement{Model: name, Column: want.Name, Kind: "differs"})
			}
		}
		var extra []string
		for c := range t {
			if !seen[c] {
				extra = append(extra, c)
			}
		}
		sort.Strings(extra)
		for _, c := range extra {
			out = append(out, Disagreement{Model: name, Column: c, Kind: "extra"})
		}
	}
	return out
}

// CheckStrata fails when a model and the table its strata build disagree.
func (s Set) CheckStrata(all []*strata.Stratum) error {
	var errs []error
	for _, d := range s.Disagreements(all) {
		errs = append(errs, d.Err())
	}
	return errors.Join(errs...)
}

// Err is the disagreement as a message for the person who runs the check.
func (d Disagreement) Err() error {
	switch d.Kind {
	case "sql":
		return i18n.Errorf("model %s: table %s is changed by SQL strata; declare verified_by = \"sql\" to skip the check", d.Model, d.Table)
	case "no_table":
		return i18n.Errorf("model %s: no stratum creates table %s", d.Model, d.Table)
	case "missing":
		return i18n.Errorf("model %s: column %s is missing from the strata", d.Model, d.Column)
	case "differs":
		return i18n.Errorf("model %s: column %s differs from the strata", d.Model, d.Column)
	}
	return i18n.Errorf("model %s: column %s of the strata is not in the model", d.Model, d.Column)
}
