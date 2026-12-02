package provision

import (
	"strconv"
	"strings"
)

// imageForVersion picks the itzg image for a server's Minecraft version. itzg
// pins the JRE per image tag and cannot switch JDK in-container, so the tag is
// chosen from the Minecraft version. cfgImage (dataPlane.image) supplies the
// REPO only — a private registry or renamed image keeps working; its tag is
// ignored.
//
// The tag used to fall back to cfgImage for versions javaTagForVersion had no
// opinion about, and every config in this repo sets that to
// "itzg/minecraft-server:latest" — so those servers ran on whatever JRE itzg
// had last pushed to `latest`. Deciding it here instead buys two things:
// itzg republishing `latest` can no longer move a running fleet's Java, and
// the version→JRE mapping becomes derivable WITHOUT reading any node's config
// (dataPlane.image is per-node, so a claim derived from the control node's
// config would describe a different machine than the server's own).
//
// Changing this does not disturb anything already running: EnsureCurrent
// recreates a container on ENV drift only and never compares images, so a
// container built earlier from `:latest` keeps running until some other change
// recreates it.
func imageForVersion(cfgImage, mcVersion string) string {
	return imageRepo(cfgImage) + ":" + javaTagForVersion(mcVersion)
}

// JavaRuntimeForVersion returns the Java feature release a Minecraft version
// runs on here ("8", "17", "21", "25"), for showing an owner which JRE their
// server got. Same source as the image tag, so the panel cannot drift from
// what provisioning actually picks. Version-only by design — see
// imageForVersion on why config must not enter this.
func JavaRuntimeForVersion(mcVersion string) string {
	return strings.TrimPrefix(javaTagForVersion(mcVersion), "java")
}

// javaTagForVersion returns the itzg JRE tag a Minecraft version requires. itzg
// pins the JRE per image tag and cannot switch JDK in-container:
//   - Forge ≤1.16.5 needs Java 8.
//   - MC 1.17–1.20.4 needs Java 17.
//   - MC 1.21.9+ ("Minecraft 26.1"+) requires Java 25; "LATEST" tracks newest so
//     it pins Java 25 too.
//
// 1.20.5–1.21.8 need Java 21, and so do unparseable/empty versions — that keeps
// legacy modpacks with empty game_versions on the safe java21 default rather
// than forcing them onto a JRE that breaks old Forge. Never returns "": a
// caller that cannot name the JRE would be back to inheriting whatever tag
// config happened to carry.
func javaTagForVersion(mcVersion string) string {
	if strings.EqualFold(mcVersion, "LATEST") {
		return "java25"
	}
	// New year-based Minecraft versioning ("26.1", "26.2", …): the scheme jumped
	// from "1.21.x" straight to "26.x", and "Minecraft 26.1 and newer" requires
	// Java 25. Any leading major >= 26 (and future majors) pins java25. Old "1.x"
	// versions keep parts[0]=="1" and fall through to parseRelease below.
	if major, err := strconv.Atoi(strings.SplitN(mcVersion, ".", 2)[0]); err == nil && major >= 26 {
		return "java25"
	}
	feature, patch, ok := parseRelease(mcVersion)
	if !ok {
		return "java21"
	}
	switch {
	case feature <= 16:
		return "java8"
	case feature <= 19:
		return "java17"
	case feature == 20 && patch <= 4:
		return "java17"
	case feature == 21 && patch >= 9:
		return "java25"
	case feature >= 22:
		return "java25"
	default:
		return "java21" // 1.20.5–1.21.8
	}
}

// isNewSchemeRelease reports whether v is a concrete release under
// Minecraft's post-1.21 "NN.x[.y]" numbering (major >= 26 — the scheme that
// replaced "1.x", see javaTagForVersion above). Deliberately stricter than
// javaTagForVersion's own major-only check there: that one only picks a Java
// tag, so being loose about the trailing segments barely matters if it's
// wrong. This one gates readVanillaInstalled's decision to trust a jar
// already on disk instead of asking Mojang, so every segment must be purely
// numeric — otherwise a pre-release/snapshot string like "26.1-pre1" would be
// misread as the concrete release "26.1" and risk booting the wrong jar.
// Refusing costs one networked install; wrongly accepting costs a
// wrong-jar boot. Kept separate from parseRelease (which is keyed to the old
// "1.FEATURE[.PATCH]" shape) rather than folded into it, so this change can't
// alter javaTagForVersion's behavior.
func isNewSchemeRelease(v string) bool {
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil || major < 26 {
		return false
	}
	for _, p := range parts[1:] {
		if _, err := strconv.Atoi(p); err != nil {
			return false
		}
	}
	return true
}

// parseRelease parses a "1.FEATURE[.PATCH]" Minecraft release into its numbers.
// Snapshots, "LATEST", "" and anything not shaped 1.x[.y] return ok=false.
func parseRelease(v string) (feature, patch int, ok bool) {
	parts := strings.Split(v, ".")
	if len(parts) < 2 || parts[0] != "1" {
		return 0, 0, false
	}
	feature, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, false
	}
	if len(parts) >= 3 {
		patch, _ = strconv.Atoi(parts[2]) // tolerate odd suffixes -> patch 0
	}
	return feature, patch, true
}

// imageRepo strips a trailing tag from a docker image reference, leaving the
// repository. A ':' is a tag separator only when no '/' follows it, so a
// registry "host:port/repo" is preserved.
func imageRepo(image string) string {
	colon := strings.LastIndex(image, ":")
	if colon < 0 || strings.Contains(image[colon+1:], "/") {
		return image
	}
	return image[:colon]
}
