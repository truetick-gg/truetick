package provision

import (
	"fmt"
	"os"
	"strings"
)

// isJailTempFor reports whether name is a temp file the jail's atomic write made
// for target: target + ".mchost-<random>.tmp". The random middle is the point —
// the pre-jail writers used the PREDICTABLE "<file>.tmp", which a tenant could
// plant as a symlink to steer our root-owned write anywhere (sec-01) — and the
// ".tmp" suffix keeps it recognisable as a temp file.
func isJailTempFor(name, target string) bool {
	return strings.HasPrefix(name, target+".mchost-") && strings.HasSuffix(name, ".tmp")
}

// jailTempLeftover returns an error naming the first "*.tmp" entry left in dir —
// a temp file a write failed to clean up, whichever naming scheme made it — or
// nil when there is none.
func jailTempLeftover(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			return fmt.Errorf("leftover temp file %s in %s", e.Name(), dir)
		}
	}
	return nil
}
