// Package config loads config/base.toml, then config/env/<SEHA_ENV>.toml.
//
// Fails closed: a missing SEHA_ENV, an unknown key, an invalid value or a
// setting unsafe for the environment is an error and the server does not start.
package config

import (
	"bytes"
	"errors"
	"github.com/seha-framework/seha-core-go/i18n"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Environnements admis.
const (
	EnvLocal = "local"
	EnvTest  = "test"
	EnvProd  = "prod"
)

// Minimums Argon2id hors environnement de test.
const (
	MinArgonMemoryKiB  = 65536
	MinArgonIterations = 3
)

type Server struct {
	Host         string   `toml:"host"`
	Port         int      `toml:"port"`
	BodyLimit    Size     `toml:"body_limit"`
	JSONMaxDepth int      `toml:"json_max_depth"`
	ReadTimeout  Duration `toml:"read_timeout"`
	WriteTimeout Duration `toml:"write_timeout"`
	Debug        bool     `toml:"debug"`
}

type CORS struct {
	Origins []string `toml:"origins"`
}

type Security struct {
	TrustedProxies []string       `toml:"trusted_proxies"`
	HSTS           bool           `toml:"hsts"`
	HSTSPreload    bool           `toml:"hsts_preload"`
	Proxies        []netip.Prefix `toml:"-"`
}

type Tokens struct {
	Format             string   `toml:"format"`
	Issuer             string   `toml:"issuer"`
	Audience           string   `toml:"audience"`
	KeyDir             string   `toml:"key_dir"`
	AccessTTL          Duration `toml:"access_ttl"`
	RefreshTTLSliding  Duration `toml:"refresh_ttl_sliding"`
	RefreshTTLAbsolute Duration `toml:"refresh_ttl_absolute"`
	ClockSkew          Duration `toml:"clock_skew"`
}

type Password struct {
	Algorithm   string `toml:"algorithm"`
	MemoryKiB   uint32 `toml:"memory_kib"`
	Iterations  uint32 `toml:"iterations"`
	Parallelism uint8  `toml:"parallelism"`
	MinLength   int    `toml:"min_length"`
	MaxLength   int    `toml:"max_length"`
}

type Rates struct {
	Global        Rate `toml:"global"`
	Auth          Rate `toml:"auth"`
	AuthAccount   Rate `toml:"auth_account"`
	Authenticated Rate `toml:"authenticated"`
}

type Database struct {
	Driver           string   `toml:"driver"`
	URL              string   `toml:"url"`
	URLEnv           string   `toml:"url_env"`
	ReadURLsEnv      string   `toml:"read_urls_env"` // read replicas, comma-separated
	StatementTimeout Duration `toml:"statement_timeout"`
	PoolMin          int      `toml:"pool_min"`
	PoolMax          int      `toml:"pool_max"`
	PoolIdle         Duration `toml:"pool_idle"`
	PoolLifetime     Duration `toml:"pool_lifetime"`
}

type Log struct {
	Format string `toml:"format"`
	Level  string `toml:"level"`
}

// Config is the resolved and validated configuration.
type Config struct {
	Env      string   `toml:"-"`
	Server   Server   `toml:"server"`
	CORS     CORS     `toml:"cors"`
	Security Security `toml:"security"`
	Tokens   Tokens   `toml:"tokens"`
	Password Password `toml:"password"`
	Rate     Rates    `toml:"rate"`
	Database Database `toml:"database"`
	Log      Log      `toml:"log"`
}

// Load reads the configuration of the project in root for environment env.
func Load(root, env string) (*Config, error) {
	switch env {
	case EnvLocal, EnvTest, EnvProd:
	case "":
		return nil, i18n.New("SEHA_ENV is not set (local, test or prod): start refused")
	default:
		return nil, i18n.Errorf("unknown SEHA_ENV=%q (local, test or prod)", env)
	}

	base, err := readTOML(filepath.Join(root, "config", "base.toml"), true)
	if err != nil {
		return nil, err
	}
	over, err := readTOML(filepath.Join(root, "config", "env", env+".toml"), false)
	if err != nil {
		return nil, err
	}
	merge(base, over)

	// Re-encode, then decode strictly: any unknown key is an error.
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(base); err != nil {
		return nil, err
	}
	cfg := &Config{Env: env}
	md, err := toml.Decode(buf.String(), cfg)
	if err != nil {
		return nil, i18n.Errorf("configuration: %w", err)
	}
	if und := md.Undecoded(); len(und) > 0 {
		keys := make([]string, len(und))
		for i, k := range und {
			keys[i] = k.String()
		}
		sort.Strings(keys)
		return nil, i18n.Errorf("configuration: unknown keys: %s", strings.Join(keys, ", "))
	}
	if err := cfg.validate(); err != nil {
		return nil, i18n.Errorf("configuration (%s): %w", env, err)
	}
	return cfg, nil
}

func readTOML(path string, required bool) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && !required {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]any{}
	if _, err := toml.Decode(string(raw), &m); err != nil {
		return nil, i18n.Errorf("%s: %w", path, err)
	}
	return m, nil
}

// merge copies src into dst; tables are merged, everything else is replaced.
func merge(dst, src map[string]any) {
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				merge(dm, sm)
				continue
			}
		}
		dst[k] = v
	}
}

func (c *Config) validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, i18n.Errorf(format, a...)) }

	if _, err := netip.ParseAddr(c.Server.Host); err != nil {
		add("server.host %q: IP address expected", c.Server.Host)
	}
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		add("server.port %d out of range", c.Server.Port)
	}
	if c.Server.BodyLimit == 0 {
		add("server.body_limit is required")
	}
	if c.Server.JSONMaxDepth < 1 || c.Server.JSONMaxDepth > 64 {
		add("server.json_max_depth: 1 to 64")
	}
	if c.Server.ReadTimeout == 0 || c.Server.WriteTimeout == 0 {
		add("server.read_timeout and server.write_timeout are required")
	}

	for _, o := range c.CORS.Origins {
		if err := checkOrigin(o, c.Env); err != nil {
			add("cors.origins: %v", err)
		}
	}

	for _, p := range c.Security.TrustedProxies {
		pfx, err := netip.ParsePrefix(p)
		if err != nil {
			add("security.trusted_proxies %q: CIDR expected", p)
			continue
		}
		c.Security.Proxies = append(c.Security.Proxies, pfx.Masked())
	}

	if c.Tokens.Format != "paseto.v4.public" {
		add("tokens.format %q non pris en charge (paseto.v4.public)", c.Tokens.Format)
	}
	if c.Tokens.AccessTTL == 0 || c.Tokens.AccessTTL.D() > 3600e9 {
		add("tokens.access_ttl: between 1 s and 1 h")
	}
	if c.Tokens.Issuer == "" || len(c.Tokens.Issuer) > 255 || c.Tokens.Audience == "" || len(c.Tokens.Audience) > 255 {
		add("tokens.issuer and tokens.audience are required (255 characters max)")
	}
	if c.Tokens.KeyDir == "" {
		add("tokens.key_dir is required")
	}
	if c.Tokens.RefreshTTLSliding == 0 || c.Tokens.RefreshTTLAbsolute < c.Tokens.RefreshTTLSliding {
		add("tokens.refresh_ttl_sliding is required and ≤ refresh_ttl_absolute")
	}

	if c.Password.Algorithm != "argon2id" {
		add("password.algorithm: only argon2id is accepted")
	}
	if c.Env != EnvTest && (c.Password.MemoryKiB < MinArgonMemoryKiB || c.Password.Iterations < MinArgonIterations) {
		add("password: Argon2id below the minimum (m ≥ %d KiB, t ≥ %d) outside the test environment",
			MinArgonMemoryKiB, MinArgonIterations)
	}
	if c.Password.Parallelism < 1 {
		add("password.parallelism ≥ 1")
	}
	if c.Password.MinLength < 12 || c.Password.MaxLength > 128 || c.Password.MinLength > c.Password.MaxLength {
		add("password: lengths between 12 and 128")
	}

	if c.Rate.Global.Count == 0 || c.Rate.Auth.Count == 0 {
		add("rate.global and rate.auth are required")
	}

	if c.Database.URL != "" && c.Env == EnvProd {
		add("database.url is forbidden in prod: use database.url_env")
	}

	switch c.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		add("unknown log.level %q", c.Log.Level)
	}

	if c.Env == EnvProd {
		if c.Server.Debug {
			add("server.debug interdit en prod")
		}
		if !c.Security.HSTS {
			add("security.hsts is required in prod")
		}
		if c.Log.Level == "debug" {
			add("log.level=debug interdit en prod")
		}
	}
	return errors.Join(errs...)
}

// checkOrigin requires an exact origin: scheme, host, port, nothing else.
func checkOrigin(o, env string) error {
	if strings.ContainsAny(o, "*?[]") {
		return i18n.Errorf("%q: wildcard forbidden", o)
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return i18n.Errorf("%q: origin expected as scheme://host[:port]", o)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if env == EnvProd {
			return i18n.Errorf("%q: http is forbidden in prod", o)
		}
	default:
		return i18n.Errorf("%q: http or https scheme expected", o)
	}
	if strings.TrimSuffix(o, "/") != u.Scheme+"://"+u.Host {
		return i18n.Errorf("%q: not in canonical form", o)
	}
	return nil
}

// Origin returns the canonical origin (no trailing slash).
func Origin(o string) string { return strings.TrimSuffix(o, "/") }
