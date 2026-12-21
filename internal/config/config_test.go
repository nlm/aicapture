package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolvePathsPrecedence(t *testing.T) {
	empty := func(string) string { return "" }
	if p := ResolvePaths("", "", empty, true); p.Config != "/etc/aicapture/config.toml" || p.DB != "/var/lib/aicapture/aicapture.db" {
		t.Fatalf("root defaults: %+v", p)
	}
	env := func(k string) string {
		return map[string]string{"AICAPTURE_CONFIG": "/env/c.toml", "AICAPTURE_DB": "/env/d.db",
			"XDG_CONFIG_HOME": "/xdg/cfg", "XDG_STATE_HOME": "/xdg/state", "HOME": "/home/u"}[k]
	}
	if p := ResolvePaths("", "", env, true); p.Config != "/env/c.toml" || p.DB != "/env/d.db" {
		t.Fatalf("env overrides root: %+v", p)
	}
	if p := ResolvePaths("/flag/c.toml", "/flag/d.db", env, true); p.Config != "/flag/c.toml" || p.DB != "/flag/d.db" {
		t.Fatalf("flags override env: %+v", p)
	}
	xdgEnv := func(k string) string {
		return map[string]string{"XDG_CONFIG_HOME": "/xdg/cfg", "XDG_STATE_HOME": "/xdg/state", "HOME": "/home/u"}[k]
	}
	if p := ResolvePaths("", "", xdgEnv, false); p.Config != "/xdg/cfg/aicapture/config.toml" || p.DB != "/xdg/state/aicapture/aicapture.db" {
		t.Fatalf("xdg defaults: %+v", p)
	}
	homeOnly := func(k string) string {
		if k == "HOME" {
			return "/home/u"
		}
		return ""
	}
	if p := ResolvePaths("", "", homeOnly, false); p.Config != "/home/u/.config/aicapture/config.toml" || p.DB != "/home/u/.local/state/aicapture/aicapture.db" {
		t.Fatalf("home fallback: %+v", p)
	}
}

func writeTemp(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDefaultsAndLoad(t *testing.T) {
	d := Defaults()
	if !d.Probes.TLS || d.Filter != "tcp port 443" || d.RetentionDays != 30 || d.EcapBin != "ecapture" || len(d.EndpointPatterns) != 4 {
		t.Fatalf("bad defaults: %+v", d)
	}
	if d.DetectAnyModelJSON {
		t.Fatal("detect_any_model_json must default false")
	}
	path := writeTemp(t, `filter = "tcp port 8443"
retention_days = 7
[probes]
gotls = ["/usr/bin/crush"]
tls = false
`)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Filter != "tcp port 8443" || c.Probes.TLS || len(c.Probes.GoTLS) != 1 || c.RetentionDays != 7 {
		t.Fatalf("%+v", c)
	}
	if len(c.EndpointPatterns) != 4 {
		t.Fatalf("patterns must survive config omission: %v", c.EndpointPatterns)
	}
	missing, err := Load("/nonexistent/config.toml")
	if err != nil || !missing.Probes.TLS {
		t.Fatalf("missing file should yield defaults: %+v %v", missing, err)
	}
}

func TestValidate(t *testing.T) {
	c := Defaults()
	c.RetentionDays = -1
	if c.Validate() == nil {
		t.Fatal("negative retention must fail")
	}
	c = Defaults()
	c.Filter = ""
	if err := c.Validate(); err != nil {
		t.Fatal("empty filter allowed (means no pcap filter)")
	}
	c = Defaults()
	c.EcapBin = ""
	if c.Validate() == nil {
		t.Fatal("empty ecapture_bin must fail")
	}
}

func TestApplyDefaultsDirect(t *testing.T) {
	c := Config{}
	c.ApplyDefaults()
	if c.RetentionDays != 30 || c.EcapBin != "ecapture" || len(c.EndpointPatterns) != 4 {
		t.Fatalf("zero defaults = %+v", c)
	}
	c2 := Config{RetentionDays: 5, EcapBin: "custom", EndpointPatterns: []string{"/x"}}
	c2.ApplyDefaults()
	if c2.RetentionDays != 5 || c2.EcapBin != "custom" || len(c2.EndpointPatterns) != 1 {
		t.Fatalf("explicit values overwritten: %+v", c2)
	}
}

func TestLoadErrors(t *testing.T) {
	if _, err := Load(writeTemp(t, "retention_days = -1\n")); err == nil || !strings.Contains(err.Error(), "retention_days") {
		t.Fatalf("negative retention Load error = %v", err)
	}
	if _, err := Load(writeTemp(t, "not = [valid\n")); err == nil || !strings.Contains(err.Error(), "load config") {
		t.Fatalf("malformed TOML Load error = %v", err)
	}
}

func TestResolvePathsSystemdListAndOverrides(t *testing.T) {
	env := func(k string) string {
		switch k {
		case "STATE_DIRECTORY":
			return "/var/lib/aicapture:/run/extra"
		case "CONFIGURATION_DIRECTORY":
			return "/etc/aicapture"
		}
		return ""
	}
	p := ResolvePaths("/flag/config.toml", "/flag/db.db", env, false)
	if p.Config != "/flag/config.toml" || p.DB != "/flag/db.db" {
		t.Fatalf("flags should override systemd dirs: %+v", p)
	}
	p = ResolvePaths("", "", env, false)
	if p.Config != "/etc/aicapture/config.toml" || p.DB != "/var/lib/aicapture/aicapture.db" {
		t.Fatalf("systemd list first entry = %+v", p)
	}
}

func TestSinkConfigAndValidation(t *testing.T) {
	if Defaults().Sink != SinkSQLite {
		t.Fatalf("default sink = %q", Defaults().Sink)
	}
	c, err := Load(writeTemp(t, "sink = \"json\"\n[langfuse]\nhost = \"https://langfuse.example\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Sink != SinkJSON || c.Langfuse.Host != "https://langfuse.example" {
		t.Fatalf("loaded = %+v", c)
	}
	if _, err := Load(writeTemp(t, "sink = \"bogus\"\n")); err == nil || !strings.Contains(err.Error(), "sink") {
		t.Fatalf("unknown sink error = %v", err)
	}
	c = Config{}
	c.ApplyDefaults()
	if c.Sink != SinkSQLite {
		t.Fatalf("ApplyDefaults sink = %q", c.Sink)
	}
}

func TestResolveLangfuse(t *testing.T) {
	cfg := Config{Langfuse: Langfuse{Host: "https://from-config"}}
	env := func(k string) string {
		return map[string]string{
			"LANGFUSE_HOST":       "https://from-env/",
			"LANGFUSE_PUBLIC_KEY": "pk",
			"LANGFUSE_SECRET_KEY": "sk",
		}[k]
	}
	s, err := ResolveLangfuse("https://from-flag", cfg, env)
	if err != nil || s.Host != "https://from-flag" || s.PublicKey != "pk" || s.SecretKey != "sk" {
		t.Fatalf("settings = %+v err=%v", s, err)
	}
	s, err = ResolveLangfuse("", cfg, env)
	if err != nil || s.Host != "https://from-env" {
		t.Fatalf("env precedence = %+v err=%v", s, err)
	}
	noKeys := func(k string) string {
		if k == "LANGFUSE_HOST" {
			return "https://x"
		}
		return ""
	}
	if _, err := ResolveLangfuse("", Config{}, noKeys); err == nil || !strings.Contains(err.Error(), "LANGFUSE_PUBLIC_KEY") {
		t.Fatalf("missing key error = %v", err)
	}
	noSecret := func(k string) string {
		switch k {
		case "LANGFUSE_HOST":
			return "https://x"
		case "LANGFUSE_PUBLIC_KEY":
			return "pk"
		}
		return ""
	}
	if _, err := ResolveLangfuse("", Config{}, noSecret); err == nil || !strings.Contains(err.Error(), "LANGFUSE_SECRET_KEY") {
		t.Fatalf("missing secret error = %v", err)
	}
	if _, err := ResolveLangfuse("ftp://bad", cfg, env); err == nil {
		t.Fatal("non-http host must fail")
	}
	noHost := func(k string) string {
		switch k {
		case "LANGFUSE_PUBLIC_KEY":
			return "pk"
		case "LANGFUSE_SECRET_KEY":
			return "sk"
		}
		return ""
	}
	if _, err := ResolveLangfuse("", Config{}, noHost); err == nil || !strings.Contains(err.Error(), "langfuse host") {
		t.Fatalf("missing host error = %v", err)
	}
}
