package config

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"strings"

	"github.com/BurntSushi/toml"
)

const (
	SinkSQLite   = "sqlite"
	SinkLangfuse = "langfuse"
	SinkJSON     = "json"
)

type Config struct {
	Interface          string            `toml:"interface"`
	Filter             string            `toml:"filter"`
	Probes             Probes            `toml:"probes"`
	Providers          map[string]string `toml:"providers"`
	EndpointPatterns   []string          `toml:"endpoint_patterns"`
	DetectAnyModelJSON bool              `toml:"detect_any_model_json"`
	PID                uint32            `toml:"pid"`
	CgroupPath         string            `toml:"cgroup_path"`
	DBPath             string            `toml:"db_path"`
	RetentionDays      int               `toml:"retention_days"`
	EcapBin            string            `toml:"ecapture_bin"`
	Verbose            bool              `toml:"verbose"`
	ResetConnections   bool              `toml:"reset_connections"`
	Sink               string            `toml:"sink"`
	Langfuse           Langfuse          `toml:"langfuse"`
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
	TLS    bool     `toml:"tls"`
	GoTLS  []string `toml:"gotls"`
	GnuTLS bool     `toml:"gnutls"`
}

type Paths struct {
	Config string
	DB     string
}

var defaultEndpointPatterns = []string{
	"/v1/chat/completions",
	"/v1/completions",
	"/v1/responses",
	"/v1/messages",
}

func Defaults() Config {
	return Config{
		Filter:           "tcp port 443",
		Probes:           Probes{TLS: true},
		EndpointPatterns: append([]string(nil), defaultEndpointPatterns...),
		RetentionDays:    30,
		EcapBin:          "ecapture",
		Sink:             SinkSQLite,
	}
}

func Load(path string) (Config, error) {
	cfg := Defaults()
	meta, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			cfg.ApplyDefaults()
			return cfg, nil
		}
		return Config{}, fmt.Errorf("load config %s: %w", path, err)
	}
	explicitRetention := meta.IsDefined("retention_days")
	retention := cfg.RetentionDays
	cfg.ApplyDefaults()
	if explicitRetention {
		cfg.RetentionDays = retention
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c *Config) ApplyDefaults() {
	if c.RetentionDays == 0 {
		c.RetentionDays = 30
	}
	if c.EcapBin == "" {
		c.EcapBin = "ecapture"
	}
	if len(c.EndpointPatterns) == 0 {
		c.EndpointPatterns = append([]string(nil), defaultEndpointPatterns...)
	}
	if strings.TrimSpace(c.Sink) == "" {
		c.Sink = SinkSQLite
	}
}

func (c Config) Validate() error {
	if c.RetentionDays < 0 {
		return fmt.Errorf("retention_days must be >= 0, got %d", c.RetentionDays)
	}
	if strings.TrimSpace(c.EcapBin) == "" {
		return fmt.Errorf("ecapture_bin must not be empty")
	}
	if c.Sink != "" && c.Sink != SinkSQLite && c.Sink != SinkLangfuse && c.Sink != SinkJSON {
		return fmt.Errorf("invalid sink %q: must be sqlite, langfuse, or json", c.Sink)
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

func ResolvePaths(flagConfig, flagDB string, getenv func(string) string, isRoot bool) Paths {
	configPath := flagConfig
	if configPath == "" {
		configPath = getenv("AICAPTURE_CONFIG")
	}
	dbPath := flagDB
	if dbPath == "" {
		dbPath = getenv("AICAPTURE_DB")
	}
	if isRoot {
		if configPath == "" {
			configPath = "/etc/aicapture/config.toml"
		}
		if dbPath == "" {
			dbPath = "/var/lib/aicapture/aicapture.db"
		}
		return Paths{Config: configPath, DB: dbPath}
	}
	if configPath == "" {
		if dir := getenv("CONFIGURATION_DIRECTORY"); dir != "" {
			configPath = strings.TrimSuffix(dir, "/") + "/config.toml"
		}
	}
	if dbPath == "" {
		if dir := getenv("STATE_DIRECTORY"); dir != "" {
			if idx := strings.IndexByte(dir, ':'); idx >= 0 {
				dir = dir[:idx]
			}
			dbPath = strings.TrimSuffix(dir, "/") + "/aicapture.db"
		}
	}
	cfgBase := getenv("XDG_CONFIG_HOME")
	if cfgBase == "" {
		cfgBase = strings.TrimSuffix(getenv("HOME"), "/") + "/.config"
	}
	stateBase := getenv("XDG_STATE_HOME")
	if stateBase == "" {
		stateBase = strings.TrimSuffix(getenv("HOME"), "/") + "/.local/state"
	}
	if configPath == "" {
		configPath = cfgBase + "/aicapture/config.toml"
	}
	if dbPath == "" {
		dbPath = stateBase + "/aicapture/aicapture.db"
	}
	return Paths{Config: configPath, DB: dbPath}
}
