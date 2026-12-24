package cli

import (
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/nlm/aicapture/internal/config"
	"github.com/nlm/aicapture/internal/privdrop"
)

const keepRootUsage = "stay root instead of continuing as nobody with only the needed capabilities"

// dropRoot is replaced by tests.
var dropRoot = privdrop.Drop

// giveUpRoot starts the command again without root's privileges. It only
// returns if there is nothing to give up or it isn't possible, with a warning
// in that case.
func giveUpRoot(cfg config.Config, command, mode, configPath string, args []string, stderr io.Writer) (warning string) {
	if cfg.KeepRoot {
		return ""
	}
	// Which settings are read by default depends on the user.
	paths := config.ResolvePaths(configPath, os.Getenv, true)
	if err := dropRoot(slices.Concat([]string{os.Args[0], command, "--config", paths.Config}, args), mode != captureModeTraffic); err != nil {
		warning = "still running as root: " + err.Error()
		fmt.Fprintf(stderr, "aicapture %s: %s\n", command, warning)
	}
	return warning
}
