// @vitest-environment jsdom
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { __resetChimeForTest, playChime, unlockChime } from "@/lib/readyChime";

// Minimal AudioContext stand-in: records oscillators started, and lets a test
// decide when (if ever) resume() resolves — the browser's autoplay gate.
class FakeCtx {
  static last: FakeCtx;
  state: "suspended" | "running" = "suspended";
  currentTime = 0;
  destination = {};
  oscillators = 0;
  resolveResume: () => void = () => {};
  constructor() { FakeCtx.last = this; }
  resumes = 0;
  // The browser's autoplay gate: once a resume() got through inside a gesture,
  // later ones go through without one.
  allowed = false;
  resume() {
    this.resumes++;
    if (this.allowed) { this.state = "running"; return Promise.resolve(); }
    return new Promise<void>((res) => {
      this.resolveResume = () => { this.allowed = true; this.state = "running"; res(); };
    });
  }
  suspend() { this.state = "suspended"; return Promise.resolve(); }
  createOscillator() {
    this.oscillators++;
    return { type: "", frequency: { value: 0 }, connect: (n: unknown) => n, start() {}, stop() {} };
  }
  createGain() {
    const node = { gain: { setValueAtTime() {}, exponentialRampToValueAtTime() {} }, connect: (n: unknown) => n };
    return node;
  }
  createBuffer() { return {}; }
  createBufferSource() { return { buffer: null, connect() {}, start() {} }; }
}

beforeEach(() => {
  __resetChimeForTest();
  vi.stubGlobal("AudioContext", FakeCtx);
  vi.useFakeTimers();
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

async function flush() {
  for (let i = 0; i < 5; i++) await Promise.resolve();
}

test("the first gesture unlocks, then the context is suspended until a chime", async () => {
  unlockChime();
  FakeCtx.last.resolveResume();
  await flush();
  expect(FakeCtx.last.state).toBe("suspended");

  unlockChime();
  expect(FakeCtx.last.resumes).toBe(1);
});

test("after unlock, a chime plays and the context is suspended again", async () => {
  unlockChime();
  FakeCtx.last.resolveResume();
  await flush();
  playChime();
  await flush();
  expect(FakeCtx.last.oscillators).toBe(2);
  vi.advanceTimersByTime(1000);
  await flush();
  expect(FakeCtx.last.state).toBe("suspended");
});

test("a resume the browser lets through only much later plays nothing", async () => {
  playChime();
  vi.advanceTimersByTime(5 * 60_000);
  FakeCtx.last.resolveResume();
  await flush();
  expect(FakeCtx.last.oscillators).toBe(0);
});
