package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/internal/fixture"
)

func TestLoadMergesEnvironment(t *testing.T) {
	dir := fixture.Write(t, nil)
	c, err := config.Load(dir, "local")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Server.Debug || c.Security.HSTS || c.CORS.Origins[0] != "http://localhost:5173" {
		t.Errorf("surcharge locale non appliquée : %+v", c)
	}
	if c.Server.BodyLimit != 1024 || c.Tokens.RefreshTTLSliding.D() != 14*24*time.Hour {
		t.Errorf("unités : %d %v", c.Server.BodyLimit, c.Tokens.RefreshTTLSliding.D())
	}
	if c.Rate.Global.Count != 300 || c.Rate.Global.Period != time.Minute {
		t.Errorf("quota : %+v", c.Rate.Global)
	}
	if _, err := config.Load(dir, "prod"); err != nil {
		t.Fatalf("prod : %v", err)
	}
	if _, err := config.Load(dir, "test"); err != nil {
		t.Fatalf("test (Argon2 allégé admis) : %v", err)
	}
}

func TestFailClosed(t *testing.T) {
	cases := map[string]struct {
		env      string
		override map[string]string
		want     string
	}{
		"SEHA_ENV absent":     {"", nil, "SEHA_ENV"},
		"SEHA_ENV inconnu":    {"staging", nil, "unknown"},
		"clé inconnue":        {"local", map[string]string{"config/env/local.toml": "[server]\ndebg = true\n"}, "unknown keys"},
		"joker CORS":          {"local", map[string]string{"config/env/local.toml": "[cors]\norigins = [\"*\"]\n"}, "wildcard"},
		"origine avec chemin": {"local", map[string]string{"config/env/local.toml": "[cors]\norigins = [\"https://a.fr/app\"]\n"}, "origin expected"},
		"http en prod":        {"prod", map[string]string{"config/env/prod.toml": "[cors]\norigins = [\"http://a.fr\"]\n"}, "http is forbidden"},
		"debug en prod":       {"prod", map[string]string{"config/env/prod.toml": "[server]\ndebug = true\n"}, "debug interdit"},
		"HSTS coupé en prod":  {"prod", map[string]string{"config/env/prod.toml": "[security]\nhsts = false\n"}, "hsts"},
		"Argon2 faible":       {"local", map[string]string{"config/env/local.toml": "[password]\nmemory_kib = 1024\n"}, "Argon2id"},
		"jeton HS256":         {"local", map[string]string{"config/env/local.toml": "[tokens]\nformat = \"jwt.hs256\"\n"}, "tokens.format"},
		"URL BDD en prod":     {"prod", map[string]string{"config/env/prod.toml": "[database]\nurl = \"postgres://u:p@h/db\"\n"}, "url_env"},
		"proxy invalide":      {"local", map[string]string{"config/env/local.toml": "[security]\ntrusted_proxies = [\"10.0.0.1/99\"]\n"}, "CIDR"},
	}
	for name, c := range cases {
		dir := fixture.Write(t, c.override)
		_, err := config.Load(dir, c.env)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s : attendu %q, obtenu %v", name, c.want, err)
		}
	}
}

func TestParseRate(t *testing.T) {
	for _, bad := range []string{"", "10", "0/min/ip", "10/week/ip", "10/min/planet", "x/min/ip"} {
		if _, err := config.ParseRate(bad); err == nil {
			t.Errorf("%q accepté", bad)
		}
	}
}

func TestSizeOverflow(t *testing.T) {
	var s config.Size
	for _, v := range []string{"9223372036854775807MiB", "65MiB", "0B", "-1KiB", "1GiB"} {
		if err := s.UnmarshalText([]byte(v)); err == nil {
			t.Errorf("%q accepté (%d)", v, s)
		}
	}
	if err := s.UnmarshalText([]byte("64MiB")); err != nil || s != 64<<20 {
		t.Errorf("64MiB : %v %d", err, s)
	}
}
