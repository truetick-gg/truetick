package provision

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"mchost/internal/levelnbt"
	"mchost/internal/store"
)

// applyHardcoreFlag brings the world's own hardcore flag in line with the
// owner's server.properties choice.
//
// Minecraft freezes hardcore into level.dat when it GENERATES the world and
// never re-reads server.properties for it afterwards — measured on Paper
// 1.21.11 in both directions, see the design doc. Our pre-bake generates the
// world at server-creation time, so without this the panel's Hardcore toggle
// is a no-op on every server a customer has ever owned (repro: fernsmp,
// 2026-08-15, where the owner set the toggle 20 seconds after creating the
// server and still missed the window).
//
// Runs from EnsureCurrent, i.e. the lifecycle PreStart hook, so the container
// is not running and nobody holds the file. Errors are logged and swallowed:
// a flag we could not flip must not keep a paying customer's server down. The
// panel reads the flag straight out of level.dat (worlds list), so a failed
// patch shows up there as the truth rather than as a silent mismatch.
func applyHardcoreFlag(srv store.Server, dataDir string) {
	want, ok := srv.Properties["hardcore"]
	if !ok || want == "" {
		return // владелец не выбирал — не трогаем его мир
	}
	on := want == "true"

	level := srv.Properties["level-name"]
	if level == "" {
		level = "world"
	}
	// level-name доезжает сюда из properties, где KindText валидирует только
	// длину и переводы строк. Сегмент с разделителем или ".." увёл бы запись
	// за пределы data-dir.
	if strings.ContainsAny(level, `/\`) || level == "." || level == ".." {
		log.Printf("hardcore %q: refusing path-like level-name %q", srv.ID, level)
		return
	}

	for _, dir := range []string{level, level + "_nether", level + "_the_end"} {
		path := filepath.Join(dataDir, dir, "level.dat")
		if err := patchLevelHardcore(path, dataDir, on); err != nil {
			log.Printf("hardcore %q: %s: %v", srv.ID, dir, err)
		}
	}
}

// patchLevelHardcore rewrites one level.dat. A missing file is not an error:
// a server without a Nether, or a world that has not been generated yet, is
// the normal case (itzg will generate it with HARDCORE from the env).
//
// path must name a file inside dataDir, and every access below goes through
// the jail (os.OpenRoot, jailfs.go). The world is the tenant's to shape — their
// own jar runs as the game uid with /data writable — and the pre-jail version
// followed any symlink they planted: on level.dat (copying another tenant's
// world into level.dat_mchost.bak), on the world dir (patching that world in
// place), and on its own backup and predictable level.dat.tmp names (writing
// the world's bytes anywhere the control-plane can write). An escaping link is
// now refused, the backup is written as a fresh file, and the replacement goes
// through an unpredictable temp name.
func patchLevelHardcore(path, dataDir string, on bool) error {
	rel, err := filepath.Rel(dataDir, path)
	if err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("%s is not inside the data dir %s", path, dataDir)
	}
	rel = filepath.ToSlash(rel)
	j, err := openJail(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil // no data dir, so no world to patch — same as a missing level.dat
	}
	if err != nil {
		return err
	}
	defer j.close()

	// level.dat is customer-writable (SFTP is jailed to /data, and the file
	// manager writes arbitrary paths under it), so its size is attacker-chosen.
	// Stat and reject an oversized file BEFORE reading, which otherwise pulls
	// the whole thing into this process's memory regardless of what levelnbt
	// does with it afterwards — a multi-GB level.dat would OOM the agent
	// process serving every other tenant on the node before decode() ever gets
	// a chance to reject it on its own (levelnbt.MaxLevelDatBytes). The read
	// itself re-checks the same cap, and refuses a FIFO or other non-regular
	// file instead of blocking on it (jail.readFileMax).
	fi, err := j.root.Stat(rel)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Size() > levelnbt.MaxLevelDatBytes {
		return fmt.Errorf("%s is %d bytes, exceeds the %d byte cap: %w", path, fi.Size(), levelnbt.MaxLevelDatBytes, levelnbt.ErrLevelTooLarge)
	}

	orig, err := j.readFileMax(rel, levelnbt.MaxLevelDatBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil // removed between the Stat above and this read
	}
	if err != nil {
		return err
	}
	out, changed, err := levelnbt.SetHardcore(orig, on)
	if err != nil {
		if errors.Is(err, levelnbt.ErrNoHardcoreTag) {
			return nil // чужой формат — оставляем как есть
		}
		return err
	}
	if !changed {
		return nil
	}

	// Оба файла отдаём владельцу data-dir: rename меняет инод, и файл, который
	// игровой uid не может переписать, ломает сохранение мира (класс инцидента
	// 2026-07-20, elmsmp). Владельца temp-файлу возвращает writeOwnedAtomic
	// ДО подмены.
	owner := j.ownerOf(".")

	// Копия «до патча»: level.dat_old держит сам Minecraft и сам же его
	// перезаписывает, поэтому своя точка отката нужна отдельная. Имя наше, так
	// что что бы там ни лежало (прошлая копия или подложенная ссылка), оно
	// заменяется новым файлом, а не пишется насквозь.
	bak := rel + "_mchost.bak"
	if err := j.writeOwnedFresh(bak, orig, 0o600, owner); err != nil {
		return err
	}
	if err := j.writeOwnedAtomic(rel, out, fi.Mode().Perm(), owner); err != nil {
		_ = j.root.Remove(bak)
		return err
	}
	return nil
}
