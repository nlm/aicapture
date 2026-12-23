package config

import "testing"

func TestMaxRequestBody(t *testing.T) {
	if got := Defaults().MaxRequestBody; got != 1<<20 {
		t.Errorf("default = %d", got)
	}
	for text, want := range map[string]Size{
		`"4MiB"`: 4 << 20, `"4 mb"`: 4 << 20, `"4M"`: 4 << 20, `"512KiB"`: 512 << 10, `"100"`: 100, `2048`: 2048, `"64MiB"`: 64 << 20,
		`"0"`: 0, `"-1"`: 0, `"65MiB"`: 0, `"1.5MiB"`: 0, `"MiB"`: 0, `""`: 0, `"9223372036854775807M"`: 0, `"4GiB"`: 0, // not accepted
	} {
		cfg, err := Load(writeTemp(t, "max_request_body = "+text+"\n"))
		if (err != nil) != (want == 0) || cfg.MaxRequestBody != want {
			t.Errorf("%s: got %d, %v", text, cfg.MaxRequestBody, err)
		}
	}
	for size, want := range map[Size]string{1 << 20: "1MiB", 512 << 10: "512KiB", 1000: "1000"} {
		if size.String() != want {
			t.Errorf("%d is written as %s", size, size)
		}
	}
}
