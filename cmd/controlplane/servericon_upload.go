package main

import (
	"fmt"

	"mchost/internal/servericon"
)

// iconSizeError words the refusal for a server-icon upload that passes
// servericon.Validate (a real 64×64 PNG) but is larger than
// servericon.MaxBytes. That second cap belongs to internal/servericon.Loader
// — it's what the sleep ping enforces when it reads server-icon.png back off
// the node's disk — so the upload handler names the exact same number rather
// than let a padded PNG upload "fine" and then silently drop out of a
// sleeping server's list entry.
func iconSizeError(n int) string {
	return fmt.Sprintf("icon is %d bytes; the limit is %d", n, servericon.MaxBytes)
}
