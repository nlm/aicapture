package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestCaptureRejectsUnknownProfile(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run([]string{"capture", "--profile", "bogus", "--config", writeEmptyConfig(t)}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "unknown profile") {
		t.Fatalf("exit=%d stderr=%q", code, stderr.String())
	}
}

func TestCaptureCommaSeparatedProfiles(t *testing.T) {
	var profilesFlag multiFlag
	if err := profilesFlag.Set("crush, claude,, codex "); err != nil {
		t.Fatal(err)
	}
	if got := profilesFlag.String(); got != "crush,claude,codex" {
		t.Fatalf("multiFlag = %q", got)
	}
}
