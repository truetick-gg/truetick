import { describe, it, expect } from "vitest";
import fs from "node:fs";
import path from "node:path";

// Список полей панели и реестр в internal/serverprops — две стороны одного
// контракта, и живут они в разных языках. Ключ, добавленный в Go и забытый
// здесь, невидим клиенту; забытый в Go — отвергается валидацией на сохранении.
// Тест читает ОБА файла, а не копию списка.
describe("server settings property fields", () => {
  const ui = fs.readFileSync(
    path.join(process.cwd(), "components", "server", "ServerSettings.tsx"), "utf8");
  const registry = fs.readFileSync(
    path.join(process.cwd(), "..", "internal", "serverprops", "serverprops.go"), "utf8");

  const registryKeys = [...registry.matchAll(/\{Key:\s*"([^"]+)"/g)].map((m) => m[1]);

  // level-name (itzg LEVEL env) is deliberately NOT a general-settings field:
  // it selects which world folder is active, and switching it needs two
  // guardrails the generic free-text properties path cannot give it —
  //   1. an owner-only role gate (requireMemberOf(ctx, accountID, "owner")
  //      in SetActiveWorld, internal/api/worlds.go:140) vs. the member-level
  //      gate on the generic path (ownServer -> requireMemberOf(..., "member"),
  //      internal/api/caller.go:103);
  //   2. a check that the target folder actually contains a world
  //      (isWorldDir, internal/api/worlds.go:146), so a typo can't silently
  //      orphan the real world on the next start — serverprops.Validate for
  //      KindText only checks length and newlines.
  //
  // Leaving level-name out of this form is safe: SetServerProperties merges
  // what it is sent into the stored map (a key left out keeps its value —
  // internal/api/service_properties_test.go), and the Settings Save sends only
  // the fields that changed (test/server-settings.test.tsx, "Save sends only
  // what changed"). Until 2026-09 the RPC replaced the whole map, so every
  // Settings save deleted the level-name SetActiveWorld had set.
  // The real UI is the Worlds tab (web/components/server/Worlds.tsx), which
  // calls SetActiveWorld, not setServerPropertiesAction. Design record:
  // docs/superpowers/specs/2026-06-25-worlds-spark-design.md:17-26.
  // This is a named, single-key exception — NOT a blanket skip. Any other
  // registry key missing from the panel must still fail this test.
  const NOT_IN_GENERAL_SETTINGS = ["level-name"];

  it("registry is non-empty (guards against a regex that stopped matching)", () => {
    expect(registryKeys.length).toBeGreaterThan(15);
  });

  it("every registry key has a field in the panel", () => {
    const missing = registryKeys
      .filter((k) => !NOT_IN_GENERAL_SETTINGS.includes(k))
      .filter((k) => !ui.includes(`key: "${k}"`));
    expect(missing).toEqual([]);
  });

  it("sync-chunk-writes is offered as a boolean", () => {
    expect(ui).toMatch(/key:\s*"sync-chunk-writes"[^}]*kind:\s*"bool"/);
  });
});
