package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolvePathsPrecedence(t *testing.T) {
	empty := func(string) string { return "" }
	if p := ResolvePaths("", empty, true); p.Config != "/etc/aicapture/config.toml" {
		t.Fatalf("root defaults: %+v", p)
	}
	env := func(k string) string {
		return map[string]string{"AICAPTURE_CONFIG": "/env/c.toml",
			"XDG_CONFIG_HOME": "/xdg/cfg", "HOME": "/home/u"}[k]
	}
	if p := ResolvePaths("", env, true); p.Config != "/env/c.toml" {
		t.Fatalf("env overrides root: %+v", p)
	}
	if p := ResolvePaths("/flag/c.toml", env, true); p.Config != "/flag/c.toml" {
		t.Fatalf("flags override env: %+v", p)
	}
	xdgEnv := func(k string) string {
		return map[string]string{"XDG_CONFIG_HOME": "/xdg/cfg", "HOME": "/home/u"}[k]
	}
	if p := ResolvePaths("", xdgEnv, false); p.Config != "/xdg/cfg/aicapture/config.toml" {
		t.Fatalf("xdg defaults: %+v", p)
	}
	homeOnly := func(k string) string {
		if k == "HOME" {
			return "/home/u"
		}
		return ""
	}
	if p := ResolvePaths("", homeOnly, false); p.Config != "/home/u/.config/aicapture/config.toml" {
		t.Fatalf("home fallback: %+v", p)
	}
}

func TestProfileMergeAndSinks(t *testing.T) {
	path := writeTemp(t, "sink = \"\"\n[profiles.crush]\nenabled = false\n[profiles.myagent]\nexecutables = [\"myagent\"]\ngotls = []\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sink != SinkJSON {
		t.Fatalf("default sink = %q, want json", cfg.Sink)
	}
	crush := cfg.Profiles["crush"]
	if crush.IsEnabled() {
		t.Fatal("crush should be disabled by user override")
	}
	if len(crush.Executables) != 1 || crush.Executables[0] != "crush" || len(crush.GoTLS) != 1 {
		t.Fatalf("builtin crush fields lost in merge: %+v", crush)
	}
	if len(cfg.Profiles["myagent"].Executables) != 1 || cfg.Profiles["myagent"].Executables[0] != "myagent" {
		t.Fatalf("custom profile missing: %+v", cfg.Profiles["myagent"])
	}
	if len(cfg.Profiles["claude"].Executables) != 1 || cfg.Profiles["claude"].Executables[0] != "claude" {
		t.Fatalf("builtin claude missing: %+v", cfg.Profiles["claude"])
	}
}

func TestConfigRejectsSQLiteSink(t *testing.T) {
	cfg := Defaults()
	cfg.Sink = "sqlite"
	if err := cfg.Validate(); err == nil {
		t.Fatal("sqlite sink must be rejected")
	}
}

func TestResolvePathsNoStateDir(t *testing.T) {
	env := map[string]string{"HOME": "/home/u", "STATE_DIRECTORY": "/var/lib/aicapture"}
	paths := ResolvePaths("", func(k string) string { return env[k] }, false)
	if paths.Config != "/home/u/.config/aicapture/config.toml" {
		t.Fatalf("config = %q", paths.Config)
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
	if !d.Probes.TLS || d.Filter != "tcp port 443" || d.Sink != SinkJSON || d.EcapBin != "ecapture" || len(d.EndpointPatterns) != 10 {
		t.Fatalf("bad defaults: %+v", d)
	}
	if d.DetectAnyModelJSON {
		t.Fatal("detect_any_model_json must default false")
	}
	path := writeTemp(t, `filter = "tcp port 8443"
[probes]
tls = false
[profiles.crush]
gotls = ["/usr/bin/crush"]
`)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	crush := c.Profiles["crush"]
	if c.Filter != "tcp port 8443" || c.Probes.TLS || len(crush.GoTLS) != 1 || crush.GoTLS[0] != "/usr/bin/crush" {
		t.Fatalf("%+v", c)
	}
	if len(crush.Executables) != 1 || crush.Executables[0] != "crush" {
		t.Fatalf("builtin crush executables lost in merge: %+v", crush)
	}
	if len(c.EndpointPatterns) != 10 {
		t.Fatalf("patterns must survive config omission: %v", c.EndpointPatterns)
	}
	missing, err := Load("/nonexistent/config.toml")
	if err != nil || !missing.Probes.TLS || missing.Sink != SinkJSON {
		t.Fatalf("missing file should yield defaults: %+v %v", missing, err)
	}
}

func TestValidate(t *testing.T) {
	c := Defaults()
	c.Filter = ""
	if err := c.Validate(); err != nil {
		t.Fatal("empty filter allowed (means no pcap filter)")
	}
	c = Defaults()
	c.EcapBin = ""
	if c.Validate() == nil {
		t.Fatal("empty ecapture_bin must fail")
	}
	c = Defaults()
	c.Profiles["empty"] = Profile{}
	if c.Validate() == nil {
		t.Fatal("profile without executables or cgroup must fail")
	}
	c = Defaults()
	c.Profiles["cgrouponly"] = Profile{Cgroup: "/user.slice/agent.scope"}
	if err := c.Validate(); err != nil {
		t.Fatalf("profile with cgroup only should validate: %v", err)
	}
}

func TestApplyDefaultsDirect(t *testing.T) {
	c := Config{}
	c.ApplyDefaults()
	if c.Sink != SinkJSON || c.EcapBin != "ecapture" || len(c.EndpointPatterns) != 10 || len(c.Profiles) != 6 {
		t.Fatalf("zero defaults = %+v", c)
	}
	disabled := false
	c2 := Config{Sink: SinkLangfuse, EcapBin: "custom", EndpointPatterns: []string{"/x"}, Profiles: map[string]Profile{"crush": {Enabled: &disabled}}}
	c2.ApplyDefaults()
	if c2.Sink != SinkLangfuse || c2.EcapBin != "custom" || len(c2.EndpointPatterns) != 1 {
		t.Fatalf("explicit values overwritten: %+v", c2)
	}
	if c2.Profiles["crush"].IsEnabled() || len(c2.Profiles["crush"].Executables) != 1 || len(c2.Profiles["crush"].GoTLS) != 1 {
		t.Fatalf("profile merge lost user or builtin fields: %+v", c2.Profiles["crush"])
	}
}

func TestLoadErrors(t *testing.T) {
	if _, err := Load(writeTemp(t, "[profiles.bad]\nenabled = true\n")); err == nil || !strings.Contains(err.Error(), "profile") {
		t.Fatalf("empty profile Load error = %v", err)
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
	p := ResolvePaths("/flag/config.toml", env, false)
	if p.Config != "/flag/config.toml" {
		t.Fatalf("flags should override systemd dirs: %+v", p)
	}
	p = ResolvePaths("", env, false)
	if p.Config != "/etc/aicapture/config.toml" {
		t.Fatalf("systemd list first entry = %+v", p)
	}
}

func TestSinkConfigAndValidation(t *testing.T) {
	if Defaults().Sink != SinkJSON {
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
	if c.Sink != SinkJSON {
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

func TestLoadCoreDefersSinkValidation(t *testing.T) {
	path := writeTemp(t, "sink = \"sqlite\"\n")
	cfg, err := LoadCore(path)
	if err != nil {
		t.Fatalf("LoadCore rejected invalid sink: %v", err)
	}
	if cfg.Sink != "sqlite" {
		t.Fatalf("sink = %q, want sqlite", cfg.Sink)
	}
	if err := cfg.ValidateCore(); err != nil {
		t.Fatalf("ValidateCore = %v", err)
	}
	if err := cfg.ValidateSink(); err == nil || !strings.Contains(err.Error(), "invalid sink") {
		t.Fatalf("ValidateSink = %v, want invalid sink error", err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "invalid sink") {
		t.Fatalf("Load = %v, want invalid sink error", err)
	}
}

func TestCapturePayloadsConfig(t *testing.T) {
	if Defaults().CapturePayloads {
		t.Fatal("CapturePayloads must default to false")
	}
	path := writeTemp(t, "capture_payloads = true\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.CapturePayloads {
		t.Fatal("capture_payloads = true was not loaded")
	}
	empty := writeTemp(t, "")
	cfg, err = Load(empty)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CapturePayloads {
		t.Fatal("empty config enabled capture payloads")
	}
}

func TestDestinationsNeedHostAndLabel(t *testing.T) {
	for label, ok := range map[string]bool{"code_hosting": true, " ": false} {
		c := Defaults()
		c.Destinations = map[string]string{"git.example.com": label}
		if err := c.Validate(); (err == nil) != ok {
			t.Errorf("%q: %v", label, err)
		}
	}
}
