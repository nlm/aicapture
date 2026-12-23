package config

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

const (
	SinkJSON     = "json"
	SinkLangfuse = "langfuse"
)

type Config struct {
	Interface          string             `toml:"interface"`
	Filter             string             `toml:"filter"`
	Probes             Probes             `toml:"probes"`
	Providers          map[string]string  `toml:"providers"`
	EndpointPatterns   []string           `toml:"endpoint_patterns"`
	DetectAnyModelJSON bool               `toml:"detect_any_model_json"`
	Profiles           map[string]Profile `toml:"profiles"`
	EcapBin            string             `toml:"ecapture_bin"`
	Verbose            bool               `toml:"verbose"`
	ResetConnections   bool               `toml:"reset_connections"`
	CapturePayloads    bool               `toml:"capture_payloads"`
	// KeepRoot turns off that a capture gives up root when it starts.
	KeepRoot bool `toml:"keep_root"`
	// MaxRequestBody is how much is read and kept of each request body.
	MaxRequestBody Size     `toml:"max_request_body"`
	Sink           string   `toml:"sink"`
	Langfuse       Langfuse `toml:"langfuse"`
	// Destinations labels hosts, each with everything below it.
	Destinations map[string]string `toml:"destinations"`
}

type Langfuse struct {
	Host string `toml:"host"`
}

type LangfuseSettings struct {
	Host      string
	PublicKey string
	SecretKey string
}

type Probes struct {
	TLS    bool `toml:"tls"`
	GnuTLS bool `toml:"gnutls"`
	// Bundled reads agents that carry their own TLS library.
	Bundled bool `toml:"bundled"`
}

type Profile struct {
	Enabled     *bool             `toml:"enabled"`
	Executables []string          `toml:"executables"`
	GoTLS       []string          `toml:"gotls"`
	Cgroup      string            `toml:"cgroup"`
	Endpoints   []string          `toml:"endpoints"`
	Providers   map[string]string `toml:"providers"`
}

func (p Profile) IsEnabled() bool {
	return p.Enabled == nil || *p.Enabled
}

type Paths struct {
	Config string
}

var defaultEndpointPatterns = []string{
	"/v1/chat/completions",
	"/v1/completions",
	"/v1/responses",
	"/backend-api/codex/responses", // Codex with a ChatGPT login
	"/v1/messages",
	"/v1/messages/threads/*/messages", // Claude Code
	"/models/*:generateContent",
	"/models/*:streamGenerateContent",
	"/v1internal:generateContent",
	"/v1internal:streamGenerateContent",
}

func defaultProfiles() map[string]Profile {
	return map[string]Profile{
		"crush":    {Executables: []string{"crush"}, GoTLS: []string{"crush"}},
		"claude":   {Executables: []string{"claude"}},
		"opencode": {Executables: []string{"opencode"}},
		"codex":    {Executables: []string{"codex"}},
		"aider":    {Executables: []string{"aider"}},
		"gemini":   {Executables: []string{"gemini"}},
	}
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	return append([]string(nil), in...)
}

func cloneProfile(p Profile) Profile {
	out := p
	if p.Enabled != nil {
		enabled := *p.Enabled
		out.Enabled = &enabled
	}
	out.Executables = cloneStrings(p.Executables)
	out.GoTLS = cloneStrings(p.GoTLS)
	out.Endpoints = cloneStrings(p.Endpoints)
	if len(p.Providers) > 0 {
		out.Providers = make(map[string]string, len(p.Providers))
		for k, v := range p.Providers {
			out.Providers[k] = v
		}
	}
	return out
}

func mergeProfile(builtin, user Profile) Profile {
	out := cloneProfile(user)
	if out.Enabled == nil {
		out.Enabled = builtin.Enabled
	}
	if len(out.Executables) == 0 {
		out.Executables = cloneStrings(builtin.Executables)
	}
	if len(out.GoTLS) == 0 {
		out.GoTLS = cloneStrings(builtin.GoTLS)
	}
	if out.Cgroup == "" {
		out.Cgroup = builtin.Cgroup
	}
	if len(out.Endpoints) == 0 {
		out.Endpoints = cloneStrings(builtin.Endpoints)
	}
	if len(out.Providers) == 0 && len(builtin.Providers) > 0 {
		out.Providers = make(map[string]string, len(builtin.Providers))
		for k, v := range builtin.Providers {
			out.Providers[k] = v
		}
	}
	return out
}

func mergeBuiltinProfiles(profiles map[string]Profile) map[string]Profile {
	builtins := defaultProfiles()
	merged := make(map[string]Profile, len(builtins)+len(profiles))
	for name, p := range profiles {
		merged[name] = cloneProfile(p)
	}
	for name, builtin := range builtins {
		if user, ok := merged[name]; ok {
			merged[name] = mergeProfile(builtin, user)
		} else {
			merged[name] = builtin
		}
	}
	return merged
}

func Defaults() Config {
	return Config{
		Filter:           "tcp port 443",
		Probes:           Probes{TLS: true, Bundled: true},
		EndpointPatterns: append([]string(nil), defaultEndpointPatterns...),
		Profiles:         defaultProfiles(),
		EcapBin:          "ecapture",
		MaxRequestBody:   defaultMaxRequestBody,
		Sink:             SinkJSON,
	}
}

// Load reads and validates a config file, including the sink setting.
func Load(path string) (Config, error) {
	cfg, err := LoadCore(path)
	if err != nil {
		return Config{}, err
	}
	if err := cfg.ValidateSink(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// LoadCore reads a config file and validates core fields and profiles, but
// leaves sink validation to callers so commands can handle sink overrides or
// ignore the sink entirely.
func LoadCore(path string) (Config, error) {
	cfg := Defaults()
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			cfg.ApplyDefaults()
			return cfg, nil
		}
		return Config{}, fmt.Errorf("load config %s: %w", path, err)
	}
	cfg.ApplyDefaults()
	if err := cfg.ValidateCore(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c *Config) ApplyDefaults() {
	if c.EcapBin == "" {
		c.EcapBin = "ecapture"
	}
	if len(c.EndpointPatterns) == 0 {
		c.EndpointPatterns = append([]string(nil), defaultEndpointPatterns...)
	}
	if strings.TrimSpace(c.Sink) == "" {
		c.Sink = SinkJSON
	}
	c.Profiles = mergeBuiltinProfiles(c.Profiles)
}

func (c Config) Validate() error {
	if err := c.ValidateCore(); err != nil {
		return err
	}
	return c.ValidateSink()
}

func (c Config) ValidateCore() error {
	if strings.TrimSpace(c.EcapBin) == "" {
		return fmt.Errorf("ecapture_bin must not be empty")
	}
	for host, label := range c.Destinations {
		if strings.TrimSpace(host) == "" || strings.TrimSpace(label) == "" {
			return fmt.Errorf("destinations entry %q = %q must have a host and a label", host, label)
		}
	}
	names := make([]string, 0, len(c.Profiles))
	for name := range c.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := c.Profiles[name]
		if len(p.Executables) == 0 && p.Cgroup == "" {
			return fmt.Errorf("profile %q must define executables or cgroup", name)
		}
	}
	return nil
}

func (c Config) ValidateSink() error {
	if c.Sink != SinkJSON && c.Sink != SinkLangfuse {
		return fmt.Errorf("invalid sink %q: must be json or langfuse", c.Sink)
	}
	return nil
}

func ResolveLangfuse(flagHost string, cfg Config, getenv func(string) string) (LangfuseSettings, error) {
	host := strings.TrimSpace(flagHost)
	if host == "" {
		host = strings.TrimSpace(getenv("LANGFUSE_HOST"))
	}
	if host == "" {
		host = strings.TrimSpace(cfg.Langfuse.Host)
	}
	host = strings.TrimRight(host, "/")
	if host == "" {
		return LangfuseSettings{}, fmt.Errorf("langfuse host is required (set --langfuse-host, LANGFUSE_HOST, or [langfuse].host)")
	}
	u, err := url.Parse(host)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return LangfuseSettings{}, fmt.Errorf("invalid langfuse host %q: must be an http(s) URL", host)
	}
	publicKey := strings.TrimSpace(getenv("LANGFUSE_PUBLIC_KEY"))
	if publicKey == "" {
		return LangfuseSettings{}, fmt.Errorf("LANGFUSE_PUBLIC_KEY is required for the langfuse sink")
	}
	secretKey := strings.TrimSpace(getenv("LANGFUSE_SECRET_KEY"))
	if secretKey == "" {
		return LangfuseSettings{}, fmt.Errorf("LANGFUSE_SECRET_KEY is required for the langfuse sink")
	}
	return LangfuseSettings{Host: host, PublicKey: publicKey, SecretKey: secretKey}, nil
}

func ResolvePaths(flagConfig string, getenv func(string) string, isRoot bool) Paths {
	configPath := flagConfig
	if configPath == "" {
		configPath = getenv("AICAPTURE_CONFIG")
	}
	if isRoot {
		if configPath == "" {
			configPath = "/etc/aicapture/config.toml"
		}
		return Paths{Config: configPath}
	}
	if configPath == "" {
		if dir := getenv("CONFIGURATION_DIRECTORY"); dir != "" {
			configPath = strings.TrimSuffix(dir, "/") + "/config.toml"
		}
	}
	if configPath == "" {
		cfgBase := getenv("XDG_CONFIG_HOME")
		if cfgBase == "" {
			cfgBase = strings.TrimSuffix(getenv("HOME"), "/") + "/.config"
		}
		configPath = strings.TrimSuffix(cfgBase, "/") + "/aicapture/config.toml"
	}
	return Paths{Config: configPath}
}
