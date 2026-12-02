import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, act } from "@testing-library/react";

vi.mock("server-only", () => ({}));
vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: vi.fn() }) }));

vi.mock("@/app/actions", () => ({
  listFilesAction: vi.fn(async () => ({
    entries: [
      { name: "archive-2026-09-06T135939Z.tar.gz", isDir: false, size: 4096, modTime: 0 },
      { name: "server.properties", isDir: false, size: 120, modTime: 0 },
      { name: "plugins", isDir: true, size: 0, modTime: 0 },
    ],
  })),
  readFileAction: vi.fn(async () => ({ content: "" })),
  writeFileAction: vi.fn(async () => ({ ok: true })),
  createFileAction: vi.fn(async () => ({ ok: true })),
  deleteFileAction: vi.fn(async () => ({ ok: true })),
  renameFileAction: vi.fn(async () => ({ ok: true })),
  mkdirAction: vi.fn(async () => ({ ok: true })),
  copyFileAction: vi.fn(async () => ({ ok: true })),
  extractArchiveAction: vi.fn(async () => ({ ok: true, files: 128, dirs: 12, bytes: 432013312 })),
}));

import { FileBrowser } from "@/components/FileBrowser";
import { ConfirmProvider, PromptProvider } from "@/components/ui";
import * as actions from "@/app/actions";

function renderBrowser() {
  return render(
    <PromptProvider>
      <ConfirmProvider>
        <FileBrowser id="srv1" />
      </ConfirmProvider>
    </PromptProvider>,
  );
}

async function openRowMenu(name: string) {
  const btn = await screen.findByRole("button", { name: `Actions for ${name}` });
  await act(async () => { fireEvent.click(btn); });
}

beforeEach(() => { vi.clearAllMocks(); });

// Task 7 review, Critical: the upload-checkbox path has no second dialog —
// ticking it IS the consent for an overwrite, so the label itself has to say
// what it authorises, the same fact extractHere's own confirm dialog states
// out loud ("Files with the same names in this folder will be replaced.").
// "Extract after upload" alone reads as a convenience toggle, not a warning,
// and (per the review's ruling) the checkbox is deliberately sticky across
// uploads — so this disclosure has to hold up as a STANDING label, not a
// one-time prompt, which is exactly why it belongs in the label text itself.
it("discloses the overwrite consequence in the upload checkbox's own label, not a separate dialog", async () => {
  renderBrowser();
  expect(await screen.findByRole("checkbox", { name: /replaces files with the same name/i })).toBeTruthy();
});

// Пункт есть только у архивов: предлагать «Extract here» у server.properties —
// обещание операции, которая гарантированно откажет.
it("shows Extract here only for archive rows", async () => {
  renderBrowser();

  await openRowMenu("archive-2026-09-06T135939Z.tar.gz");
  expect(screen.getByRole("menuitem", { name: "Extract here" })).toBeTruthy();

  await act(async () => { fireEvent.keyDown(window, { key: "Escape" }); });
  await openRowMenu("server.properties");
  expect(screen.queryByRole("menuitem", { name: "Extract here" })).toBeNull();
});

// Один вопрос перед стартом, и он не обещает ничего про содержимое архива:
// панель в него не заглядывала.
it("asks once before extracting and says same-named files will be replaced", async () => {
  renderBrowser();
  await openRowMenu("archive-2026-09-06T135939Z.tar.gz");
  await act(async () => { fireEvent.click(screen.getByRole("menuitem", { name: "Extract here" })); });

  await screen.findByRole("heading", { name: /Extract archive-2026-09-06T135939Z\.tar\.gz\?/ });
  expect(screen.getByText(/same names in this folder will be replaced/i)).toBeTruthy();

  // Отказ ничего не запускает.
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });
  expect(actions.extractArchiveAction).not.toHaveBeenCalled();
});

// Отчёт — числами из ответа, а не «готово».
it("reports the files and bytes the server actually wrote", async () => {
  renderBrowser();
  await openRowMenu("archive-2026-09-06T135939Z.tar.gz");
  await act(async () => { fireEvent.click(screen.getByRole("menuitem", { name: "Extract here" })); });
  await screen.findByRole("heading", { name: /Extract .*\?/ });
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Extract" })); });

  expect(actions.extractArchiveAction).toHaveBeenCalledWith(
    "srv1", "archive-2026-09-06T135939Z.tar.gz", "",
  );
  expect(await screen.findByText(/Extracted 128 files/)).toBeTruthy();
});

// Отказ показывается как есть. Вариант A не откатывается, поэтому «часть уже
// заменена» — это факт, который обязан дойти до владельца.
it("surfaces a mid-way failure instead of claiming success", async () => {
  (actions.extractArchiveAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
    ok: false, error: "extract failed partway — some files were already replaced",
  });
  renderBrowser();
  await openRowMenu("archive-2026-09-06T135939Z.tar.gz");
  await act(async () => { fireEvent.click(screen.getByRole("menuitem", { name: "Extract here" })); });
  await screen.findByRole("heading", { name: /Extract .*\?/ });
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Extract" })); });

  expect(await screen.findByText(/already replaced/)).toBeTruthy();
  expect(screen.queryByText(/Extracted \d+ files/)).toBeNull();
});
