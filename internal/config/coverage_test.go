package config

import (
	"strings"
	"testing"
)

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
