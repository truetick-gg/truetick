package provision

import (
	"errors"
	"os"
	"strings"
)

// ReadLevelName reads the level-name key out of dataDir/server.properties,
// fresh off disk — the file itzg/Paper actually run against, not a
// possibly-stale copy of the desired spec (an agent node is DB-less and
// carries only whatever the control node last pushed it, which can be days
// old — see GetServerBuild's doc comment for the same staleness concern).
//
// Returns ("", nil) — NOT an error — when server.properties does not exist
// on this box, or exists but carries no level-name line. Both are honest
// "unknown," and the caller (diagnose.ContentProbe.Measure) is built to
// refuse outright on an empty levelName rather than fall back to a guessed
// default. NEVER substitute "world" here yourself: that guess is safe for
// ResetWorld's directory delete (a no-op if the guess is wrong) and unsafe
// for an RCON census aimed at a world that may not be the active one — this
// project already lost a customer's live world once to exactly that
// hardcoded guess (world-import-inert-level-name).
func ReadLevelName(dataDir string) (string, error) {
	// Read through the jail (os.OpenRoot): a tenant who symlinks
	// server.properties out of their data dir must not be able to make this
	// read a foreign file's level-name (finding sec-01). A missing data dir or
	// file is an honest "unknown" ("", nil), same as before the jail.
	j, err := openJail(dataDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	defer j.close()
	b, err := j.readFile("server.properties")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	for _, ln := range strings.Split(string(b), "\n") {
		ln = strings.TrimSpace(ln)
		if v, ok := strings.CutPrefix(ln, "level-name="); ok {
			return v, nil
		}
	}
	return "", nil
}
