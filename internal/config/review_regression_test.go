package config

import "testing"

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
	p := ResolvePaths("", env, false)
	if p.Config != "/etc/aicapture/config.toml" {
		t.Fatalf("systemd dirs not honored: %+v", p)
	}
}
