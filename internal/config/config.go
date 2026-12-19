package config

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/BurntSushi/toml"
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
	}
}

func Load(path string) (Config, error) {
	cfg := Defaults()
	_, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			cfg.ApplyDefaults()
			return cfg, nil
		}
		return Config{}, fmt.Errorf("load config %s: %w", path, err)
	}
	cfg.ApplyDefaults()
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
}

func (c Config) Validate() error {
	if c.RetentionDays < 0 {
		return fmt.Errorf("retention_days must be >= 0, got %d", c.RetentionDays)
	}
	if strings.TrimSpace(c.EcapBin) == "" {
		return fmt.Errorf("ecapture_bin must not be empty")
	}
	return nil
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
