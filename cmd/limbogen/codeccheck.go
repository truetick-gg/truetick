package main

// -codeccheck: decode what the engine actually sends with Mojang's own codecs.
//
// The engine's play packets (Login, the chunk, ...) are built in Go from our
// reading of each layout; internal/limbo's tests pin that reading, not the
// truth. The truth is the codec in the server jar. -codeccheck runs the
// embedded LimboCodecCheck.java against the unpacked server jar of each
// protocol (the data generator's work dir already holds it) over a wire dump
// written by internal/limbo's TestWalkEverySupportedProtocol:
//
//	LIMBO_WIRE_DUMP=<dir> go test ./internal/limbo -run TestWalkEverySupportedProtocol -count=1
//	go run ./cmd/limbogen -codeccheck <dir> -protocols 775,776,777
//
// A new protocol has to be in gen.Supported (locally) for the walk to dump it.
// It found the four 26.x layout changes (chunk fluid count, Login Success
// session id, Login online mode, previous game type) on 2026-09-23.

import (
	_ "embed"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"mchost/internal/provision"
)

//go:embed codeccheck/LimboCodecCheck.java
var codecCheckSource []byte

// codecCheckable reports whether proto's server jar can run the harness: it
// names Mojang's classes, so the jar must be unobfuscated (26.1 / 775 on,
// every protocol limbogen takes from the vanilla report).
func codecCheckable(proto int) error {
	vi, ok := versionTable[proto]
	if !ok {
		return fmt.Errorf("protocol %d is not in versionTable", proto)
	}
	if vi.Source != sourceVanillaReport {
		return fmt.Errorf("protocol %d (%s): its server jar is obfuscated; -codeccheck needs 775+", proto, vi.MCVersion)
	}
	return nil
}

// codecCheckClasspath returns the unpacked server jar (versions/*/*.jar, first)
// and every library jar under libraries/ in a data-generator work dir.
func codecCheckClasspath(workDir string) ([]string, error) {
	servers, err := filepath.Glob(filepath.Join(workDir, "versions", "*", "*.jar"))
	if err != nil {
		return nil, err
	}
	if len(servers) != 1 {
		return nil, fmt.Errorf("%s: want exactly one unpacked server jar under versions/, found %d (has the data generator run there?)", workDir, len(servers))
	}
	var libs []string
	root := filepath.Join(workDir, "libraries")
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".jar") {
			libs = append(libs, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", root, err)
	}
	sort.Strings(libs)
	return append(servers, libs...), nil
}

// javaClasspathArgfile renders cp as a java @argfile. Inside a quoted argfile
// argument a backslash is an escape, so paths are written with forward
// slashes; quoting keeps paths with spaces in one argument.
func javaClasspathArgfile(cp []string) string {
	parts := make([]string, len(cp))
	for i, p := range cp {
		parts[i] = strings.ReplaceAll(p, `\`, "/")
	}
	return "-cp\n\"" + strings.Join(parts, string(os.PathListSeparator)) + "\"\n"
}

// runCodecCheck checks <dumpDir>/<proto>.bin for every protocol, each against
// its own server jar, and reports whether all of them passed.
func runCodecCheck(client *http.Client, cacheDir, javaBin, dumpDir string, protocols []int) bool {
	src := filepath.Join(cacheDir, "codeccheck", "LimboCodecCheck.java")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		log.Fatalf("limbogen: %v", err)
	}
	if err := os.WriteFile(src, codecCheckSource, 0o644); err != nil {
		log.Fatalf("limbogen: %v", err)
	}
	allOK := true
	for _, proto := range protocols {
		if err := codecCheckOne(client, cacheDir, javaBin, src, dumpDir, proto); err != nil {
			log.Printf("limbogen: codeccheck %d: FAIL — %v", proto, err)
			allOK = false
			continue
		}
		log.Printf("limbogen: codeccheck %d: PASS — every packet decodes with Mojang's codecs", proto)
	}
	return allOK
}

func codecCheckOne(client *http.Client, cacheDir, javaBin, src, dumpDir string, proto int) error {
	if err := codecCheckable(proto); err != nil {
		return err
	}
	vi := versionTable[proto]
	dump, err := filepath.Abs(filepath.Join(dumpDir, fmt.Sprintf("%d.bin", proto)))
	if err != nil {
		return err
	}
	if _, err := os.Stat(dump); err != nil {
		return fmt.Errorf("no wire dump (is %d in gen.Supported for the walk?): %w", proto, err)
	}
	jarPath, err := fetchServerJar(client, cacheDir, pistonManifestURL, vi.MCVersion, vi.ServerJarSHA1, proto)
	if err != nil {
		return err
	}
	workDir := filepath.Join(cacheDir, "datagen", vi.ServerJarSHA1)
	if _, err := runDataGenerator(javaBin, jarPath, workDir); err != nil { // unpacks versions/ and libraries/
		return err
	}
	cp, err := codecCheckClasspath(workDir)
	if err != nil {
		return err
	}
	argfile := filepath.Join(workDir, "codeccheck.args")
	if err := os.WriteFile(argfile, []byte(javaClasspathArgfile(cp)), 0o644); err != nil {
		return err
	}
	absSrc, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	cmd := exec.Command(javaBin, "@"+argfile, absSrc, dump)
	cmd.Dir = workDir // Bootstrap writes logs/ into the working directory
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		// PROBLEM lines mean Mojang's codecs refused the engine's bytes; without
		// them (a compile error, a Java older than the jar needs) the check
		// itself did not run, which says nothing about the bytes.
		return fmt.Errorf("%s: the check failed (%v) — PROBLEM lines above are packets Mojang's codecs refused; any other error above means it could not run (the %s jar needs Java %s)",
			vi.MCVersion, err, vi.MCVersion, provision.JavaRuntimeForVersion(vi.MCVersion))
	}
	return nil
}
