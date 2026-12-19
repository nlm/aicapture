package config

import "testing"

func TestRetentionZeroExplicit(t *testing.T) {
	path := writeTemp(t, "retention_days = 0\n")
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.RetentionDays != 0 {
		t.Fatalf("explicit retention_days=0 was overwritten to %d", c.RetentionDays)
	}
	missing, err := Load("/nonexistent/config.toml")
	if err != nil || missing.RetentionDays != 30 {
		t.Fatalf("missing config should default retention to 30: %+v %v", missing, err)
	}
}

func TestResolvePathsSystemdDirectories(t *testing.T) {
	env := func(k string) string {
		switch k {
		case "STATE_DIRECTORY":
			return "/var/lib/aicapture"
		case "CONFIGURATION_DIRECTORY":
			return "/etc/aicapture"
		}
		return ""
	}
	p := ResolvePaths("", "", env, false)
	if p.Config != "/etc/aicapture/config.toml" || p.DB != "/var/lib/aicapture/aicapture.db" {
		t.Fatalf("systemd dirs not honored: %+v", p)
	}
}
