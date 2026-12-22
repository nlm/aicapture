package destinations

import "testing"

func TestLabel(t *testing.T) {
	l := New(map[string]string{"git.corp.example": "code_hosting", "api.github.com": "github_api", "Metrics.Corp.Example.": "telemetry"})
	for host, want := range map[string]string{
		"github.com":                CodeHosting,
		"codeload.github.com":       CodeHosting,
		"api.github.com":            "github_api", // the user's label, and the more specific one
		"uploads.api.github.com":    "github_api",
		"notgithub.com":             Other,
		"registry.npmjs.org":        Packages,
		"o1.ingest.us.sentry.io":    Telemetry,
		"GIT.corp.example.":         CodeHosting,
		"metrics.corp.example:8443": Telemetry,
		"statsig.anthropic.com":     Telemetry,
		"":                          Other,
		"com":                       Other,
	} {
		if got := l.Label(host); got != want {
			t.Errorf("%q = %s, want %s", host, got, want)
		}
	}
}
