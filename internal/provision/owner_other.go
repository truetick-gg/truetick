//go:build !unix

package provision

// defaultChownSupported is false off Unix (the boxes are Linux; Windows is a
// dev-only target): os.Chown itself returns "not supported by windows" there.
// The jailed writers read their target owner through jailOwnerOf, whose
// ok=false off Unix already skips the chown; a caller that chowns to a FIXED
// uid/gid (writePumpkinConfigSeed's 2613:2613, not one read from disk) has no
// such natural gate and must check this before calling chownFile at all.
func defaultChownSupported() bool { return false }
