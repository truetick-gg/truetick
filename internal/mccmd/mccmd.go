// Package mccmd holds the console-command checks shared by the console API
// (RunCommand, scheduled commands) and the assistant's run_command, so the
// two can never disagree about what reaches the server's console.
package mccmd

import (
	"strings"
	"unicode"
)

// Lifecycle reports whether cmd stops or restarts the server's JVM — which
// must go through the lifecycle (Stop button / power), never the console.
// stop or restart counts as the first word and after any "run" word, since
// "execute ... run stop" stops the server just the same (assistant review
// 2026-10-08, I2). Leading slashes and namespaces are stripped from every
// word: "//stop", "minecraft:stop".
func Lifecycle(cmd string) bool {
	fields := strings.Fields(cmd)
	for i, f := range fields {
		if v := verb(f); (v == "stop" || v == "restart") && (i == 0 || verb(fields[i-1]) == "run") {
			return true
		}
	}
	return false
}

func verb(word string) string {
	v := strings.ToLower(strings.TrimLeft(word, "/"))
	if i := strings.LastIndex(v, ":"); i >= 0 {
		v = v[i+1:]
	}
	return v
}

// Printable reports whether every rune of cmd is printable: no control
// characters (a newline is a second command), no format characters (bidi
// overrides make a card show text other than what runs), no line or
// paragraph separators. Only the ASCII space counts as whitespace.
func Printable(cmd string) bool {
	for _, r := range cmd {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}
