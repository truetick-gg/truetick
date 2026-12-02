import { describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { ModsManager, modVerdictLabel } from "@/components/ModsManager";

// Earn and referral rewards ended on 2026-11-05 (lib/pricing UNPAID_CREDIT_ENDED).
// These tests cover those paths, which stay in place: run them with the switch
// off. The ended state is test/unpaid-credit-ended.test.tsx.
vi.mock("@/lib/pricing", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/pricing")>()), UNPAID_CREDIT_ENDED: false }));

vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
// browseResult backs ModCatalog's automatic on-mount browse call (Task 6: the
// catalog is now embedded in ModsManager, not a bare search box) — most tests
// here don't care about it and leave it at the default empty catalog.
const browseResult: { hits?: unknown[]; error?: string } = { hits: [] };
const addResult: { error?: string } = {};
vi.mock("@/app/actions", () => ({
  addServerModAction: async () => addResult,
  removeServerModAction: async () => ({}),
  searchProjectsAction: async () => ({ hits: [] }),
  browseProjectsAction: async () => browseResult,
}));

describe("ModsManager", () => {
  it("renders honest empty state for plugins", async () => {
    render(<ModsManager serverId="s1" serverType="PAPER" mods={[]} cfEnabled={false} canUpload={false} />);
    expect(screen.getByText(/No managed plugins yet/)).toBeTruthy();
    // The search box itself now lives in ModCatalog, embedded here.
    expect(screen.getByPlaceholderText("Search plugins…")).toBeTruthy();
    // Let ModCatalog's on-mount browse settle before the test unmounts, so its
    // resolution doesn't land as an act() warning outside this test's turn.
    await waitFor(() => {});
  });

  it("lists managed mods with remove buttons and restart hint", async () => {
    render(<ModsManager serverId="s1" serverType="FABRIC"
      mods={[{ source: "modrinth", projectId: "sodium", name: "Sodium", versionSpec: "" }]} cfEnabled={false} canUpload={false} />);
    expect(screen.getByText("Sodium")).toBeTruthy();
    expect(screen.getByText("Remove")).toBeTruthy();
    expect(screen.getByText(/Changes apply on the next start/)).toBeTruthy();
    await waitFor(() => {});
  });

  it("hides the CF platform selector when CF is disabled", async () => {
    render(<ModsManager serverId="s1" serverType="FABRIC" mods={[]} cfEnabled={false} canUpload={false} />);
    expect(screen.queryByText("CurseForge")).toBeNull();
    await waitFor(() => {});
  });

  it("shows the upload control for an uploadable server", async () => {
    render(<ModsManager serverId="s1" serverType="PAPER" mods={[]} cfEnabled={false} canUpload={true} />);
    expect(screen.getByText(/upload \.jar/i)).toBeInTheDocument();
    await waitFor(() => {});
  });

  it("hides the upload control when not uploadable", async () => {
    render(<ModsManager serverId="s1" serverType="VANILLA" mods={[]} cfEnabled={false} canUpload={false} />);
    expect(screen.queryByText(/upload \.jar/i)).not.toBeInTheDocument();
    await waitFor(() => {});
  });

  // A failed action must not silently disappear, and the alternatives we
  // actually offer this server are named. Search/degraded/hit-list behavior
  // itself moved to test/mod-catalog.test.tsx along with the search box —
  // this exercises the same "alternatives" guarantee through the surviving
  // ModsManager-owned path (adding a hit the catalog surfaced).
  it("offers the remaining rails when adding a plugin fails", async () => {
    browseResult.hits = [{ platform: "MODRINTH", id: "1u6JkXh5", slug: "worldedit", name: "WorldEdit", iconUrl: "", description: "editor" }];
    addResult.error = "Modrinth didn't answer — try again in a minute.";
    render(<ModsManager serverId="s1" serverType="PAPER" mods={[]} cfEnabled={true} canUpload={true} />);
    await waitFor(() => expect(screen.getByText("WorldEdit")).toBeInTheDocument(), { timeout: 10_000 });
    fireEvent.click(screen.getByText("Add"));
    // Explicit budget, not waitFor's 1s default: this assertion timed out once
    // on a CI runner (run 33259753760, main @8158f2e) on a tree that had passed
    // twice on develop, and it blocked a prod deploy — the whole suite runs four
    // jsdom workers on a 2-core runner, where a worker can starve past a second.
    // The claim is unchanged; only the patience is. Both waits still FAIL if the
    // message never renders, which is the thing worth testing.
    await waitFor(() => expect(screen.getByText(/didn't answer/)).toBeInTheDocument(), { timeout: 10_000 });
    expect(screen.getByText(/search CurseForge instead.*upload a \.jar/i)).toBeInTheDocument();
    // The per-test budget must exceed the two waits above, or their patience is
    // unreachable: nothing sets `testTimeout` in vitest.config.ts, so vitest's
    // 5s default killed the test while each waitFor still believed it had 10s —
    // "Test timed out in 5000ms", the exact failure the comment above was
    // written to fix. Raising the waits alone was inert; the budget had to move
    // with them. Blocked a second deploy (CI on develop @3f7f034c) and
    // reproduced locally at 1 failure in 8 runs before this line existed.
  }, 30_000);
});

// Three shapes, three different behaviours. They looked identical before, which
// is why owners chased versions by hand for a result the catalog already gave
// them (measured 2026-08-10: PlayerKits2 uploaded at four versions, grimac at
// four builds, SMPCore at three).
describe("install provenance", () => {
  it("says a catalog install with no pin takes the latest compatible build", async () => {
    render(<ModsManager serverId="s1" serverType="PAPER" cfEnabled={false} canUpload
      mods={[{ source: "modrinth", projectId: "chunky", name: "Chunky", versionSpec: "" }]} />);
    expect(screen.getByText(/latest compatible build is installed on start/i)).toBeTruthy();
    await waitFor(() => {});
  });

  it("names the pinned version when there is one", async () => {
    render(<ModsManager serverId="s1" serverType="PAPER" cfEnabled={false} canUpload
      mods={[{ source: "modrinth", projectId: "chunky", name: "Chunky", versionSpec: "abc123" }]} />);
    expect(screen.getByText(/pinned to abc123/i)).toBeTruthy();
    await waitFor(() => {});
  });

  it("says an uploaded jar never changes", async () => {
    render(<ModsManager serverId="s1" serverType="PAPER" cfEnabled={false} canUpload
      mods={[{ source: "upload", projectId: "plugins/Chunky.jar", name: "Chunky.jar", versionSpec: "" }]} />);
    expect(screen.getByText(/uploaded by you: this file does not change/i)).toBeTruthy();
    await waitFor(() => {});
  });

  // The banned claim. A floating version can also install a build that fails to
  // start; the copy must not sell one half of that.
  it("never promises automatic updates", async () => {
    render(<ModsManager serverId="s1" serverType="PAPER" cfEnabled={false} canUpload
      mods={[{ source: "modrinth", projectId: "chunky", name: "Chunky", versionSpec: "" }]} />);
    expect(screen.queryByText(/auto-updat|updates itself|automatically updat/i)).toBeNull();
    await waitFor(() => {});
  });

  // The DEV measurement (docs/superpowers/specs/2026-08-10-floating-version-
  // measurement.md) only ever read Modrinth's resolver (MODRINTH_PROJECTS).
  // CurseForge resolves through a different env var and upstream lookup
  // (CURSEFORGE_FILES) that was never observed, so an unpinned CurseForge row
  // must not borrow the Modrinth-measured "latest compatible build" sentence.
  it("does not extend the modrinth-measured claim to an unpinned CurseForge install", async () => {
    render(<ModsManager serverId="s1" serverType="PAPER" cfEnabled={false} canUpload
      mods={[{ source: "curseforge", projectId: "chunky", name: "Chunky", versionSpec: "" }]} />);
    expect(screen.getByText(/^catalog: version not pinned$/)).toBeTruthy();
    expect(screen.queryByText(/latest compatible build/i)).toBeNull();
    await waitFor(() => {});
  });
});

// A customer with a Skript script hit "filename must be a single .jar name"
// from the API and then spent two hours in Discord being told, variously, to
// rename the file, use SFTP, or blame the plugin's licence. The rule is right
// — this uploader writes into plugins/ or mods/, and a .sk belongs in
// Skript's own scripts folder — but naming a rule without naming the way
// through is what turned a 30-second answer into a support thread.
//
// The guard is client-side and does NOT replace the server's check:
// provision.SanitizeJarName still rejects a non-.jar that reaches the API by
// any other route. It exists so the answer arrives before the round trip, and
// so the message can say where the file actually goes.
//
// The path is not folklore: Skript reads its scripts from
// `new File(getDataFolder(), SCRIPTSFOLDER)` with SCRIPTSFOLDER = "scripts"
// (SkriptLang/Skript, src/main/java/ch/njol/skript/Skript.java:388 and :1295,
// read 2026-08-15), and a Bukkit plugin's data folder is plugins/<name>/ —
// hence plugins/Skript/scripts/.
describe("ModsManager non-jar upload", () => {
  function pick(name: string) {
    // Resolves a minimal Response, never a bare vi.fn(): the component awaits
    // this call and then reads `res.ok` (ModsManager.tsx), so an undefined
    // resolution threw "Cannot read properties of undefined (reading 'ok')"
    // AFTER the awaiting test had already asserted and finished. vitest then
    // attributed the unhandled rejection to whichever test happened to be
    // running, failing the file at random — 1 run in 20 here. The stub is not
    // asserted on beyond "was it called", so giving it a real shape costs the
    // tests nothing and removes the race rather than hiding it.
    const fetchSpy = vi.fn(async () => ({ ok: true, text: async () => "" }));
    vi.stubGlobal("fetch", fetchSpy);
    const { container } = render(
      <ModsManager serverId="s1" serverType="PAPER" mods={[]} cfEnabled={false} canUpload={true} />);
    const input = container.querySelector('input[type="file"]') as HTMLInputElement;
    const file = new File(["on join:"], name, { type: "text/plain" });
    fireEvent.change(input, { target: { files: [file] } });
    return fetchSpy;
  }

  it("answers a .sk with its real destination instead of posting it", async () => {
    const fetchSpy = pick("welcome.sk");
    await waitFor(() => expect(screen.getByText(/plugins\/Skript\/scripts/)).toBeTruthy());
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it("does not let a non-jar of any other kind through either", async () => {
    const fetchSpy = pick("config.yml");
    // Matched on the sentence, not on ".jar" alone: the Upload button's own
    // label carries ".jar" too, so the loose pattern matched the wrong node.
    await waitFor(() => expect(screen.getByText(/only takes \.jar files/)).toBeTruthy());
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it("still uploads an actual .jar", async () => {
    const fetchSpy = pick("EssentialsX.jar");
    await waitFor(() => expect(fetchSpy).toHaveBeenCalled());
  });
});

describe("modVerdictLabel", () => {
  it("says what is wrong, naming the Minecraft version", () => {
    expect(modVerdictLabel("prerelease_only", "1.21.11", "PAPER")).toBe(
      "can't be installed: only pre-releases for 1.21.11",
    );
    expect(modVerdictLabel("no_build", "1.21.11", "PAPER")).toBe(
      "can't be installed: no build for 1.21.11",
    );
    expect(modVerdictLabel("not_found", "1.21.11", "PAPER")).toBe(
      "can't be installed: the project no longer exists",
    );
  });

  // Round 2 review: this branch shipped hardcoded to "plugin" with zero test
  // coverage, so a FABRIC/FORGE/NEOFORGE owner read "this project is not a
  // plugin for this server" about a mod, on a server with no plugins tab at
  // all — the fourth time this exact server-type-dependent noun shipped
  // wrong (internal/catalog.ErrWrongProjectKind fires in both directions:
  // "a mod ... offered to a server that takes plugins, and vice versa").
  // modKindFor is the single source now; both directions get their own case.
  it("names the right kind of project for the server's own loader family", () => {
    expect(modVerdictLabel("wrong_kind", "1.21.11", "PAPER")).toBe(
      "can't be installed: this project is not a plugin for this server",
    );
    expect(modVerdictLabel("wrong_kind", "1.21.11", "FABRIC")).toBe(
      "can't be installed: this project is not a mod for this server",
    );
  });

  // Server.version is optional in the TS types — nothing in the type system
  // guarantees a caller always has one — so an empty mcVersion must not
  // render a dangling "no build for " with nothing after it.
  it("omits the dangling 'for <version>' clause when the version is unknown", () => {
    expect(modVerdictLabel("no_build", "", "PAPER")).toBe("can't be installed: no build");
    expect(modVerdictLabel("prerelease_only", "", "PAPER")).toBe(
      "can't be installed: only pre-releases",
    );
  });

  it("shows nothing for a healthy or unchecked entry", () => {
    // An unchecked row is installed exactly as before; claiming anything about
    // it would be inventing a state the platform has not measured.
    expect(modVerdictLabel("", "1.21.11", "PAPER")).toBeNull();
    expect(modVerdictLabel("ok", "1.21.11", "PAPER")).toBeNull();
  });

  // A code this build does not recognise must still surface, not silently
  // disappear (§4.1 rules out a silent skip in any state of the system) —
  // but it must NOT claim the refusal it hasn't earned. store.IsFatalModState
  // (internal/store/modvalidity.go) treats an unrecognised code as installed
  // as before ("a verdict we cannot read is not permission to drop a paying
  // customer's plugin") — this switch cannot tell a future FATAL code from a
  // future ADVISORY one, so it must not guess "can't be installed" for
  // either. It reports the raw verdict instead.
  it("renders an unrecognised, non-empty, non-ok state without claiming an outcome", () => {
    expect(modVerdictLabel("banana", "1.21.11", "PAPER")).toBe("catalog verdict: banana");
  });
});

// The row-level badge and the aggregate banner both read off the same
// verdict — this exercises them wired into the real component, not just the
// pure function above.
describe("ModsManager install verdict", () => {
  it("shows the verdict and last-checked date next to a fatal row", async () => {
    render(<ModsManager serverId="s1" serverType="PAPER" version="1.21.11" cfEnabled={false} canUpload={false}
      mods={[{ source: "modrinth", projectId: "x", name: "Old Plugin", versionSpec: "", installState: "no_build", checkedAtUnix: 1735689600 }]} />);
    expect(screen.getByText(/can't be installed: no build for 1\.21\.11/)).toBeTruthy();
    expect(screen.getByText(/checked 2025-01-01/)).toBeTruthy();
    await waitFor(() => {});
  });

  it("shows nothing next to a row that was never checked", async () => {
    render(<ModsManager serverId="s1" serverType="PAPER" version="1.21.11" cfEnabled={false} canUpload={false}
      mods={[{ source: "modrinth", projectId: "x", name: "Untouched Plugin", versionSpec: "" }]} />);
    expect(screen.queryByText(/can't be installed/)).toBeNull();
    await waitFor(() => {});
  });

  it("banners the count and the action without claiming what happens to the server", async () => {
    render(<ModsManager serverId="s1" serverType="PAPER" version="1.21.11" cfEnabled={false} canUpload={true}
      mods={[
        { source: "modrinth", projectId: "a", name: "A", versionSpec: "", installState: "no_build", checkedAtUnix: 1 },
        { source: "modrinth", projectId: "b", name: "B", versionSpec: "" },
      ]} />);
    // Exactly one of the two entries is a fatal verdict.
    expect(screen.getByText(/^1 plugin in this list can't be installed/)).toBeTruthy();
    // The consequence for the server is neither asserted nor denied here —
    // that claim depends on modSkipEnabled, which the panel does not know.
    expect(screen.queryByText(/skipped|still runs|blocks the server|fail to start/i)).toBeNull();
    // canUpload is true here, so the upload alternative is a real option.
    expect(screen.getByText(/or upload the jar yourself/)).toBeTruthy();
    await waitFor(() => {});
  });

  // Round 2 review: the banner unconditionally recommended uploading a jar,
  // but this same file already gates that exact advice on `canUpload` for
  // the alternatives list — a modpack-locked server (canUpload=false) can
  // still carry fatal verdicts on its rows, and telling that owner to use a
  // button they do not have is the same class of false claim as the banner
  // wording this task started by fixing.
  it("does not recommend uploading a jar when the server can't accept one", async () => {
    render(<ModsManager serverId="s1" serverType="PAPER" version="1.21.11" cfEnabled={false} canUpload={false}
      mods={[{ source: "modrinth", projectId: "a", name: "A", versionSpec: "", installState: "no_build", checkedAtUnix: 1 }]} />);
    expect(screen.getByText(/^1 plugin in this list can't be installed/)).toBeTruthy();
    expect(screen.queryByText(/upload the jar/)).toBeNull();
    await waitFor(() => {});
  });

  it("shows no banner when nothing is a fatal verdict", async () => {
    render(<ModsManager serverId="s1" serverType="PAPER" version="1.21.11" cfEnabled={false} canUpload={false}
      mods={[{ source: "modrinth", projectId: "a", name: "A", versionSpec: "" }]} />);
    expect(screen.queryByText(/can't be installed/)).toBeNull();
    await waitFor(() => {});
  });

  // Same wrong_kind check as the pure-function test above, but through the
  // real component on a FABRIC server — the exact rendering path the bug
  // actually shipped on.
  it("names a mod, not a plugin, for a wrong_kind verdict on a FABRIC server", async () => {
    render(<ModsManager serverId="s1" serverType="FABRIC" version="1.21.11" cfEnabled={false} canUpload={true}
      mods={[{ source: "modrinth", projectId: "a", name: "A", versionSpec: "", installState: "wrong_kind", checkedAtUnix: 1 }]} />);
    expect(screen.getByText(/can't be installed: this project is not a mod for this server/)).toBeTruthy();
    expect(screen.queryByText(/not a plugin for this server/)).toBeNull();
    await waitFor(() => {});
  });
});

describe("pinned builds (feat/mod-pin-tails)", () => {
  it("names the pinned build by its version number when one was recorded, by its id otherwise", async () => {
    render(<ModsManager serverId="s1" serverType="NEOFORGE" version="1.21.1" cfEnabled={false} canUpload={false} mods={[
      { source: "modrinth", projectId: "59ZceYlU", name: "Pixelmon", versionSpec: "tY57GRtu", versionLabel: "9.4.1" },
      { source: "modrinth", projectId: "jei", name: "JEI", versionSpec: "abc123" },
    ]} />);
    expect(screen.getByText("catalog: pinned to 9.4.1")).toBeTruthy();
    expect(screen.getByText("catalog: pinned to abc123")).toBeTruthy();
    await waitFor(() => {});
  });

  // pin_mismatch is advisory: the entry still installs, so it is labelled on
  // its row but kept out of the "can't be installed" banner, and never says so.
  it("labels a pin that doesn't fit the current version without calling it uninstallable", async () => {
    render(<ModsManager serverId="s1" serverType="NEOFORGE" version="1.21.4" cfEnabled={false} canUpload={false} mods={[
      { source: "modrinth", projectId: "59ZceYlU", name: "Pixelmon", versionSpec: "tY57GRtu", versionLabel: "9.4.1", installState: "pin_mismatch" },
    ]} />);
    expect(screen.getByText(/pinned build isn't published for NeoForge 1\.21\.4/)).toBeTruthy();
    expect(screen.queryByText(/can't be installed/)).toBeNull();
    await waitFor(() => {});
  });
});
