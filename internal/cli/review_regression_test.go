package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"aicapture/internal/config"
)

type fakeFileInfo struct {
	name string
	dir  bool
}

func (f fakeFileInfo) Name() string { return f.name }
func (f fakeFileInfo) Size() int64  { return 0 }
func (f fakeFileInfo) Mode() os.FileMode {
	if f.dir {
		return os.ModeDir | 0o750
	}
	return 0o640
}
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.dir }
func (f fakeFileInfo) Sys() any           { return nil }

func TestDoctorDBDirActuallyWritable(t *testing.T) {
	cfg := config.Defaults()
	cfg.DBPath = filepath.Join(t.TempDir(), "missing-dir", "aicapture.db")
	env := DoctorEnv{
		UID:    0,
		CapEff: ^uint64(0),
		Stat: func(string) (os.FileInfo, error) {
			return fakeFileInfo{name: "missing-dir", dir: true}, nil
		},
		CheckEcap: func() CheckResult {
			return CheckResult{Name: "ecapture", OK: true, Required: true}
		},
	}
	results := RunChecks(cfg, env)
	for _, r := range results {
		if r.Name == "db_dir" {
			if r.OK || !r.Required {
				t.Fatalf("non-existent db dir should fail required check: %+v", r)
			}
			return
		}
	}
	t.Fatalf("db_dir check missing: %+v", results)
}
