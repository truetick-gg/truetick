// Package mcver compares free-form Minecraft version strings for feature
// gates. Fail direction matters: gates that unlock behavior must fail CLOSED
// on anything unparseable.
package mcver

import (
	"strconv"
	"strings"
)

// AtLeast reports whether version names a release at or above
// major.minor.patch. "LATEST"/"" (itzg resolves those to the newest release)
// count as at-least; unparseable strings do not (fail-closed).
func AtLeast(version string, major, minor, patch int) bool {
	v := strings.TrimSpace(version)
	if v == "" || strings.EqualFold(v, "LATEST") {
		return true
	}
	var nums [3]int
	for i, p := range strings.SplitN(v, ".", 3) {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return false
		}
		nums[i] = n
	}
	want := [3]int{major, minor, patch}
	for i := range nums {
		if nums[i] != want[i] {
			return nums[i] > want[i]
		}
	}
	return true
}
