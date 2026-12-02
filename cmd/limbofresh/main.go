// Command limbofresh fails when Mojang has shipped a Minecraft release whose
// protocol the wake limbo does not speak.
//
// A player whose client protocol is missing from gen.Supported never reaches
// the limbo: they wait on the login screen and, if the wake takes longer than
// the hold, get kicked with "rejoin". Every Mojang release that bumps the
// protocol opens that gap again, silently: the limbo launched on 2026-07-14
// without 775 and 776, both already released, and it took live refusals in the
// edge logs to find out (docs/STATUS.md). This check turns the gap into a
// failing weekly workflow (.github/workflows/limbo-freshness.yml).
//
// Everything it reads is first-party: the newest release comes from Mojang's
// launcher manifest, and its protocol number from the version.json inside that
// release's own server jar (sha1-checked against Mojang's version json). Exit
// codes: 0 fresh, 1 stale (a newer protocol is out), 2 could not check.
//
//	go run ./cmd/limbofresh
package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"mchost/internal/limbo/gen"
	"mchost/internal/limbo/piston"
)

func main() {
	client := &http.Client{Timeout: 5 * time.Minute} // a server jar is ~60 MB
	os.Exit(run(client, piston.ManifestURL, gen.SupportedProtocols(), os.Stdout))
}

// run checks the newest release against supported and returns the exit code.
func run(client *http.Client, manifestURL string, supported []int, out io.Writer) int {
	release, proto, err := newestRelease(client, manifestURL)
	if err != nil {
		fmt.Fprintf(out, "limbo freshness: could not check — %v\n", err)
		return 2
	}
	if err := checkFreshness(release, proto, supported); err != nil {
		fmt.Fprintf(out, "limbo freshness: STALE — %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "limbo freshness: OK — newest release %s speaks protocol %d, which the wake limbo supports\n", release, proto)
	return 0
}

// checkFreshness fails when release's protocol is newer than every protocol in
// supported. A patch release that keeps a supported protocol is fresh.
func checkFreshness(release string, proto int, supported []int) error {
	if len(supported) == 0 {
		return fmt.Errorf("the wake limbo supports no protocol at all")
	}
	newest := supported[0]
	for _, p := range supported[1:] {
		if p > newest {
			newest = p
		}
	}
	if proto <= newest {
		return nil
	}
	return fmt.Errorf("Minecraft %s (protocol %d) is out, but the wake limbo speaks up to protocol %d, so players on %s wait on the login screen instead of in the limbo. "+
		"Add it: go run ./cmd/limbogen -out internal/limbo/gen -protocols %d, then -codeccheck (see cmd/limbogen), then gen.Supported, a manual DEV edge redeploy and DEV QA with the %s launcher; prod gets it on a manual edge redeploy",
		release, proto, newest, release, proto, release)
}

// newestRelease returns the id of Mojang's newest release and the protocol its
// own server jar reports.
func newestRelease(client *http.Client, manifestURL string) (string, int, error) {
	mb, err := get(client, manifestURL)
	if err != nil {
		return "", 0, err
	}
	m, err := piston.ParseManifest(mb)
	if err != nil {
		return "", 0, err
	}
	v, ok := m.Find(m.Latest.Release)
	if !ok {
		return "", 0, fmt.Errorf("the manifest's latest release %q has no entry", m.Latest.Release)
	}
	vj, err := get(client, v.URL)
	if err != nil {
		return "", 0, err
	}
	jarSHA1, jarURL, err := piston.ServerDownload(v, vj)
	if err != nil {
		return "", 0, err
	}
	jar, err := get(client, jarURL)
	if err != nil {
		return "", 0, err
	}
	if got := piston.SHA1Hex(jar); got != jarSHA1 {
		return "", 0, fmt.Errorf("%s server jar sha1 %s, version json says %s", v.ID, got, jarSHA1)
	}
	proto, _, err := piston.JarProtocol(jar)
	if err != nil {
		return "", 0, fmt.Errorf("%s: %w", v.ID, err)
	}
	return v.ID, proto, nil
}

func get(client *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mchost-limbofresh (cmd/limbofresh; wake-limbo protocol freshness check)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	return b, nil
}
