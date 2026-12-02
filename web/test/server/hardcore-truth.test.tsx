import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";

// ServerSettings ("use client") statically imports every settings pane —
// General/Version/Properties/Alerts/Public/Resources/Wake/SFTP/Ports/
// Bedrock/External backend/Danger — and each of those imports its own
// action(s) from "@/app/actions". That module has "use server" at the top
// and pulls in next/headers + @/lib/session, which throws outside a server
// context (`server-only`'s guard). Mirrors the mocking convention already
// used by test/resources-pane.test.tsx for the same reason.
vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));
vi.mock("@/app/actions", () => ({
  setServerMotdAction: vi.fn(async () => ({})),
  setServerPropertiesAction: vi.fn(async () => ({})),
  setServerAlertWebhookAction: vi.fn(async () => ({})),
  restartServerAction: vi.fn(async () => ({})),
  setPublicStatusAction: vi.fn(async () => ({})),
  setWakeOnJoinAction: vi.fn(async () => ({})),
  enableSftpAction: vi.fn(async () => ({})),
  rotateSftpPasswordAction: vi.fn(async () => ({})),
  disableSftpAction: vi.fn(async () => ({})),
  addServerPortAction: vi.fn(async () => ({})),
  removeServerPortAction: vi.fn(async () => ({})),
  setBedrockCrossplayAction: vi.fn(async () => ({})),
  setExternalBackendAction: vi.fn(async () => ({})),
  getResizeQuoteAction: vi.fn(async () => ({})),
  resizeServerAction: vi.fn(async () => ({})),
  updateServerVersionAction: vi.fn(async () => ({})),
  deleteServerAction: vi.fn(async () => ({})),
  resetServerWorldAction: vi.fn(async () => ({})),
}));

import { ServerSettings } from "@/components/server/ServerSettings";

const base = {
  id: "s1", hostname: "s1.truetick.gg", running: false, state: "hibernated",
  motd: "", properties: { hardcore: "true" }, idleTimeoutMinutes: 0,
  alertWebhookUrl: "", type: "PAPER", version: "1.21.11", blocked: false,
  modpackManaged: false, publicSlug: "", publicStatusEnabled: false,
  publicShowAddress: false, publicBaseUrl: "https://truetick.gg", wakeOnJoin: true,
  plan: "metered", ramMb: 4096, maxRamMb: 8192, ports: [], sftpEnabled: false,
  domains: [], domainSetup: { cnameTarget: "", aRecordIp: "" },
  bedrockEnabled: false, bedrockPort: null, bedrockPendingRestart: false,
  externalBackendEnabled: false, externalBackendAddress: "", javaRuntime: "",
  currentRegion: "", regions: [], moveSizeMb: 0,
  canRename: false, renaming: false, nextRenameAt: "", previousNames: [],
  renameHoldUntil: "", renameNextIfNow: "", cooldownApplies: true,
};

describe("hardcore tells the truth about the world", () => {
  // The fact-line renders inside PropertiesPane, which ServerSettings only
  // mounts when its "Properties" subtab is selected (default tab is
  // "General") — so every case switches tabs before asserting.
  it("says the world is not hardcore yet when the toggle is ahead of it", () => {
    render(<ServerSettings {...base} worldHardcore={false} />);
    fireEvent.click(screen.getByRole("button", { name: /properties/i }));
    // Панель обязана назвать фактическое состояние мира, а не повторить тумблер.
    expect(screen.getByText(/this world is not hardcore/i)).toBeTruthy();
  });

  it("confirms when the world itself is hardcore", () => {
    render(<ServerSettings {...base} worldHardcore={true} />);
    fireEvent.click(screen.getByRole("button", { name: /properties/i }));
    expect(screen.getByText(/this world is hardcore/i)).toBeTruthy();
  });

  it("claims nothing when the world could not be read", () => {
    render(<ServerSettings {...base} worldHardcore={null} />);
    fireEvent.click(screen.getByRole("button", { name: /properties/i }));
    expect(screen.queryByText(/this world is/i)).toBeNull();
  });
});
