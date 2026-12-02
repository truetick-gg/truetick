import { describe, it, expect, vi, beforeEach } from "vitest";
import { createElement, type ReactNode } from "react";
import { renderHook, act, screen, fireEvent, waitFor } from "@testing-library/react";

vi.mock("server-only", () => ({}));

import { useFileUpload } from "@/lib/useFileUpload";
import { MAX_UPLOAD_FILES } from "@/lib/dropEntries";
import { ConfirmProvider } from "@/components/ui";

// A .ts file (per the brief), not .tsx — createElement instead of JSX, same
// reason lib/useFileUpload.ts and lib/useFileDeletion.ts both use it.
function Wrapper({ children }: { children: ReactNode }) {
  return createElement(ConfirmProvider, null, children);
}

function baseArgs(overrides: Partial<{
  path: string;
  entries: { name: string; isDir: boolean; size: number }[];
}> = {}) {
  return {
    id: "srv1",
    path: overrides.path ?? "",
    entries: overrides.entries ?? [
      { name: "server.properties", isDir: false, size: 120 },
    ],
    reloadThenReport: vi.fn(async () => "ok" as const),
    setMsg: vi.fn(),
  };
}

function makeFile(name: string): File {
  return new File(["data"], name, { type: "text/plain" });
}

// A minimal array-like satisfying Array.from's requirements (length +
// numeric indices) — good enough for uploadFiles(), which never calls any
// FileList-specific method besides that. There is no DOM in this test
// (renderHook, not render()) to construct a real one from an <input>.
function makeFileList(files: File[]): globalThis.FileList {
  const fl: Record<number, File> & { length: number; item: (i: number) => File | null } = {
    length: files.length,
    item: (i: number) => files[i] ?? null,
  };
  files.forEach((f, i) => { fl[i] = f; });
  return fl as unknown as globalThis.FileList;
}

beforeEach(() => {
  vi.clearAllMocks();
  vi.stubGlobal("fetch", vi.fn(async () => new Response("ok", { status: 200 })));
});

// This is the ORIGIN of the panel's "ask before you replace something"
// pattern (S2b-2b Tasks 1-2 copied its shape onto the four name inputs) —
// these two properties are what makes the pattern honest rather than just
// polite. Before this task, the loop already got the first one right but
// silently got the second one wrong: a declined file was skipped, but the
// final "Uploaded N files" line still counted N as everything PICKED, not
// everything actually SENT — a partial success reporting itself as a full
// one.
describe("useFileUpload", () => {
  it("declining one file's overwrite still uploads the rest of the queue, and names the skipped file in the final message instead of silently counting it as uploaded", async () => {
    const args = baseArgs({
      entries: [{ name: "server.properties", isDir: false, size: 120 }],
    });
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    const files = [makeFile("server.properties"), makeFile("new-plugin.jar")];
    await act(async () => { result.current.uploadFiles(makeFileList(files)); });

    // The per-file overwrite confirm for the ONE colliding name.
    await screen.findByRole("heading", { name: "Overwrite server.properties?" });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    // The queue was not cancelled: the second (non-colliding) file still
    // went up the wire, and reloadThenReport (the only place the final
    // summary is reported) was reached.
    await vi.waitFor(() => expect(args.reloadThenReport).toHaveBeenCalled());

    expect(fetch).toHaveBeenCalledTimes(1);
    const [uploadedUrl] = (fetch as ReturnType<typeof vi.fn>).mock.calls[0];
    expect(String(uploadedUrl)).toContain("new-plugin.jar");
    expect(String(uploadedUrl)).not.toContain("server.properties");

    // Not "Uploaded 2 files" — that would claim the declined file went up
    // too. The decline is named, not folded silently into the count.
    expect(args.reloadThenReport).toHaveBeenCalledWith(
      "Uploaded 1 of 2. Skipped: server.properties",
    );
  });

  it("multiple declines in one queue are each named, and the rest of the queue between them still uploads", async () => {
    const args = baseArgs({
      entries: [
        { name: "server.properties", isDir: false, size: 120 },
        { name: "old-config.txt", isDir: false, size: 40 },
      ],
    });
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    // First and third collide; the middle one is free.
    const files = [
      makeFile("server.properties"),
      makeFile("new-plugin.jar"),
      makeFile("old-config.txt"),
    ];
    await act(async () => { result.current.uploadFiles(makeFileList(files)); });

    await screen.findByRole("heading", { name: "Overwrite server.properties?" });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    await screen.findByRole("heading", { name: "Overwrite old-config.txt?" });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    await vi.waitFor(() => expect(args.reloadThenReport).toHaveBeenCalled());

    // Only the free file in the middle actually went up the wire.
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(String((fetch as ReturnType<typeof vi.fn>).mock.calls[0][0])).toContain("new-plugin.jar");

    expect(args.reloadThenReport).toHaveBeenCalledWith(
      "Uploaded 1 of 3. Skipped: server.properties, old-config.txt",
    );
  });

  // Whole-branch review, Important 1: FileList's drop zone used to call
  // onDropFiles with no busy check of its own, and this hook only guarded
  // against a SECOND call while its own `uploading` was set — neither one
  // knew about a delete/rename/copy running elsewhere. `blocked` closes that
  // at the hook's own entry point, the same way useFileDeletion.ts's del()
  // guards itself with `if (deleteBusy || bulkBusy) return;` rather than
  // trusting only what the caller left disabled.
  it("uploadFiles refuses to start while blocked — no confirm dialog, no fetch, no reload", async () => {
    const args = baseArgs({ entries: [] });
    const { result } = renderHook(() => useFileUpload({ ...args, blocked: true }), { wrapper: Wrapper });

    await act(async () => { result.current.uploadFiles(makeFileList([makeFile("a.txt")])); });

    expect(fetch).not.toHaveBeenCalled();
    expect(args.reloadThenReport).not.toHaveBeenCalled();
    expect(args.setMsg).not.toHaveBeenCalled();
  });

  it("no collisions: the plain success message is unchanged ('Uploaded N files'), not the partial-failure shape", async () => {
    const args = baseArgs({ entries: [] });
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    const files = [makeFile("a.txt"), makeFile("b.txt")];
    await act(async () => { result.current.uploadFiles(makeFileList(files)); });

    await vi.waitFor(() => expect(args.reloadThenReport).toHaveBeenCalled());

    expect(fetch).toHaveBeenCalledTimes(2);
    expect(args.reloadThenReport).toHaveBeenCalledWith("Uploaded 2 files");
  });

  // Галка — это цепочка в клиенте, а не второй эндпоинт: сначала обычный
  // аплоад, потом обычный extract тем же RPC. Одна рискованная операция на
  // сервере, две кнопки в UI.
  it("with extractAfter, uploads the archive and then extracts it in place", async () => {
    const extract = vi.fn(async () => ({ ok: true as const, files: 3, dirs: 1, bytes: 50 }));
    const args = { ...baseArgs({ entries: [] }), extractAfter: true, extractArchive: extract };
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    await act(async () => {
      await result.current.uploadFiles([{ file: makeFile("world.tar.gz"), dir: "" }]);
    });

    // Порядок обязателен: распаковывать нечего, пока файл не лёг на диск.
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(extract).toHaveBeenCalledWith("srv1", "world.tar.gz", "");
    expect(args.reloadThenReport).toHaveBeenCalledWith(
      expect.stringMatching(/Uploaded 1 file.*Extracted 3 files/),
    );
  });

  // Аплоад прошёл, распаковка упала — сообщение обязано сказать оба факта, а не
  // показать одно «failed» над уже лежащим на диске архивом: файл там, повторить
  // можно только распаковку.
  it("reports the upload as done when only the extract step failed", async () => {
    const extract = vi.fn(async () => ({ ok: false as const, error: "not enough disk quota" }));
    const args = { ...baseArgs({ entries: [] }), extractAfter: true, extractArchive: extract };
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    await act(async () => {
      await result.current.uploadFiles([{ file: makeFile("world.tar.gz"), dir: "" }]);
    });

    const [msg] = (args.reloadThenReport as ReturnType<typeof vi.fn>).mock.calls[0];
    expect(msg).toMatch(/Uploaded 1 file/);
    expect(msg).toMatch(/not enough disk quota/);
  });

  // Аплоад прошёл, но распаковка не «failed» — она СВОИМ 120с-таймаутом
  // панели оборвала запрос, пока нода (бюджет 10 мин) вполне может ещё
  // дописывать архив. `r.error` в этом случае УЖЕ говорит "may still be
  // running" — оборачивать его в "Extract failed: " делает сообщение
  // самопротиворечивым ("failed ... may still be running" в одном
  // предложении) на операции без отката, где архив уже точно на диске.
  it("does not prefix a timed-out extract with 'Extract failed:' — the message would contradict itself", async () => {
    const extract = vi.fn(async () => ({
      ok: false as const,
      error: "Request timed out — the operation may still be running",
      timedOut: true as const,
    }));
    const args = { ...baseArgs({ entries: [] }), extractAfter: true, extractArchive: extract };
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    await act(async () => {
      await result.current.uploadFiles([{ file: makeFile("world.tar.gz"), dir: "" }]);
    });

    const [msg] = (args.reloadThenReport as ReturnType<typeof vi.fn>).mock.calls[0];
    // Both facts, per the task brief: the upload succeeded (archive is on
    // disk) and what's known about the extraction — without ever pairing
    // "failed" with "may still be running" in the same sentence.
    expect(msg).toMatch(/Uploaded 1 file/);
    expect(msg).toMatch(/Request timed out/);
    expect(msg).toMatch(/may still be running/);
    expect(msg).not.toMatch(/Extract failed/);
  });

  // Галка не превращает обычную заливку в распаковку: не архив — не трогаем.
  it("ignores extractAfter for a file that is not an archive", async () => {
    const extract = vi.fn();
    const args = { ...baseArgs({ entries: [] }), extractAfter: true, extractArchive: extract };
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    await act(async () => {
      await result.current.uploadFiles([{ file: makeFile("notes.txt"), dir: "" }]);
    });

    expect(extract).not.toHaveBeenCalled();
  });
});

// Whole-branch review, Important 6: a mid-queue upload failure used to
// `setMsg(...)` and `return` directly, skipping reloadThenReport entirely.
// Drop ten files, have #7 fail on quota: the owner saw only the failure, the
// listing never refreshed, and the six files that DID make it to disk were
// invisible — worse, re-dropping the same set wouldn't even ask "Overwrite
// X?" for those six, because `existing` (this hook's collision set) came
// from the never-refreshed `entries` prop. The fix reports what actually
// happened (how many went up, and the failure) THROUGH reloadThenReport, the
// same reporting path every other mutation in this codebase already uses,
// so the listing is current by the time the owner reads the message.
describe("useFileUpload: mid-queue failure", () => {
  it("a failure partway through still reports how many uploaded before it, refreshes the listing, and stops (does not attempt files after the failure)", async () => {
    const args = baseArgs({ entries: [] });
    (fetch as ReturnType<typeof vi.fn>)
      .mockResolvedValueOnce(new Response("ok", { status: 200 })) // file1: ok
      .mockResolvedValueOnce(new Response("quota exceeded", { status: 507 })); // file2: fails
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    const files = [makeFile("file1.txt"), makeFile("file2.txt"), makeFile("file3.txt")];
    await act(async () => { await result.current.uploadFiles(makeFileList(files)); });

    // Only the first two files were ever attempted — the third, after the
    // failure, must not be sent.
    expect(fetch).toHaveBeenCalledTimes(2);

    // The report goes through reloadThenReport (which refreshes the
    // listing FIRST) — not a bare setMsg that leaves the listing stale.
    expect(args.reloadThenReport).toHaveBeenCalledTimes(1);
    const [message] = (args.reloadThenReport as ReturnType<typeof vi.fn>).mock.calls[0];
    expect(message).toMatch(/1 of 3/);
    expect(message).toMatch(/quota exceeded/);
  });

  it("a failure on the very FIRST file still goes through reloadThenReport, not a bare setMsg", async () => {
    const args = baseArgs({ entries: [] });
    (fetch as ReturnType<typeof vi.fn>).mockResolvedValueOnce(new Response("disk full", { status: 500 }));
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    await act(async () => { await result.current.uploadFiles(makeFileList([makeFile("only.txt")])); });

    expect(fetch).toHaveBeenCalledTimes(1);
    expect(args.reloadThenReport).toHaveBeenCalledTimes(1);
    const [message] = (args.reloadThenReport as ReturnType<typeof vi.fn>).mock.calls[0];
    expect(message).toMatch(/0 of 1/);
    expect(message).toMatch(/disk full/);
  });

  it("a network-level failure (fetch rejects) also goes through reloadThenReport", async () => {
    const args = baseArgs({ entries: [] });
    (fetch as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new Error("network down"));
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    await act(async () => { await result.current.uploadFiles(makeFileList([makeFile("only.txt")])); });

    expect(args.reloadThenReport).toHaveBeenCalledTimes(1);
    const [message] = (args.reloadThenReport as ReturnType<typeof vi.fn>).mock.calls[0];
    expect(message).toMatch(/Upload failed/);
  });
});

// Whole-branch review, Important 3: `uploading` (which doubles as both the
// busy flag disabling Upload/New File/New Folder, and the Upload button's
// own label) was released to null BEFORE the reload — the panel read as
// fully interactive, with `entries` still holding the PRE-upload listing,
// for the whole span of the reload. useFileMutations.ts and
// useFileDeletion.ts both wrap their reload in the same try/finally as the
// action; this hook now matches them, with a truthful label ("Refreshing…",
// not a claim about a network request that already finished) for the window
// between the last fetch and the reload actually landing.
describe("useFileUpload: `uploading` stays held through the reload", () => {
  it("holds a truthful label through the reload instead of releasing to null before it, then clears once the reload lands", async () => {
    let resolveReload!: (v: "ok" | "cancelled" | "failed") => void;
    const reloadThenReport = vi.fn(() => new Promise<"ok" | "cancelled" | "failed">(res => { resolveReload = res; }));
    const args = { ...baseArgs({ entries: [] }), reloadThenReport };
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    // testing-library's waitFor (not vi.waitFor) — it wraps its polls in
    // act() so the state update inside uploadFiles' post-await continuation
    // (setUploading("Refreshing…"), which lands after the mocked fetch
    // resolves) is not left dangling outside React's own update tracking.
    let done!: Promise<void>;
    act(() => { done = result.current.uploadFiles(makeFileList([makeFile("a.txt")])); });

    await waitFor(() => expect(reloadThenReport).toHaveBeenCalled());
    // The reload is in flight — the panel must not read as idle. Not the
    // per-file "Uploading 1/1: a.txt…" label either: that fetch already
    // finished, so re-showing it would claim a request still in progress
    // that isn't.
    expect(result.current.uploading).toBe("Refreshing…");

    await act(async () => { resolveReload("ok"); await done; });
    expect(result.current.uploading).toBeNull();
  });

  it("clears `uploading` even when the post-upload reload is cancelled (owner declined to discard unsaved edits)", async () => {
    const args = { ...baseArgs({ entries: [] }), reloadThenReport: vi.fn(async () => "cancelled" as const) };
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    await act(async () => { await result.current.uploadFiles(makeFileList([makeFile("a.txt")])); });
    expect(result.current.uploading).toBeNull();
  });
});

// Folder upload (2026-09-06). The hook takes the walked items directly now;
// a FileList still works and still means "these files, in this folder", which
// is what every test above passes.
describe("useFileUpload: folders", () => {
  it("sends each file into its own subfolder, so the tree that was dropped is the tree that lands", async () => {
    const args = baseArgs({ path: "plugins" });
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    await act(async () => {
      await result.current.uploadFiles([
        { file: makeFile("config.yml"), dir: "MyPlugin" },
        { file: makeFile("en.yml"), dir: "MyPlugin/lang" },
      ]);
    });

    const urls = (fetch as ReturnType<typeof vi.fn>).mock.calls.map(c => String(c[0]));
    expect(urls[0]).toContain("path=plugins%2FMyPlugin&");
    expect(urls[0]).toContain("filename=config.yml");
    expect(urls[1]).toContain("path=plugins%2FMyPlugin%2Flang&");
    expect(urls[1]).toContain("filename=en.yml");
    expect(args.reloadThenReport).toHaveBeenCalledWith("Uploaded 2 files");
  });

  // The refusal has to land before anything is sent: this rail is one request
  // per file, so a world folder would otherwise upload for twenty minutes and
  // then still be the wrong tool.
  it("refuses a drop past the file limit before sending anything, and says what to use instead", async () => {
    const args = baseArgs({ entries: [] });
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    const many = Array.from({ length: MAX_UPLOAD_FILES + 1 }, (_, i) => ({
      file: makeFile(`f${i}.txt`),
      dir: "world",
    }));
    await act(async () => { await result.current.uploadFiles(many); });

    expect(fetch).not.toHaveBeenCalled();
    expect(args.reloadThenReport).not.toHaveBeenCalled();
    expect(args.setMsg).toHaveBeenCalledWith(expect.stringMatching(/import/i));
  });

  // A folder of 200 files must not mean 200 modals. The panel can only SEE the
  // current folder's listing, so it asks about what it can see — the top-level
  // name — and says plainly that same-named files inside will be replaced,
  // rather than promising something about nested files it never looked at.
  it("asks once per colliding top-level folder, and declining skips everything under it", async () => {
    const args = baseArgs({ entries: [{ name: "MyPlugin", isDir: true, size: 0 }] });
    const { result } = renderHook(() => useFileUpload(args), { wrapper: Wrapper });

    await act(async () => {
      result.current.uploadFiles([
        { file: makeFile("config.yml"), dir: "MyPlugin" },
        { file: makeFile("en.yml"), dir: "MyPlugin/lang" },
        { file: makeFile("other.jar"), dir: "" },
      ]);
    });

    await screen.findByRole("heading", { name: "Merge into MyPlugin?" });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Cancel" })); });

    await vi.waitFor(() => expect(args.reloadThenReport).toHaveBeenCalled());

    expect(fetch).toHaveBeenCalledTimes(1);
    expect(String((fetch as ReturnType<typeof vi.fn>).mock.calls[0][0])).toContain("other.jar");
    expect(args.reloadThenReport).toHaveBeenCalledWith("Uploaded 1 of 3. Skipped: MyPlugin");
  });
});
