// "Your server is up" chime for the server page. The sound is synthesised with
// Web Audio (no asset to license — Minecraft's own sounds are Mojang's), and the
// mute choice is a per-browser convenience in localStorage, so every access is
// wrapped: private windows and blocked storage must not break the page.

const MUTE_KEY = "truetick.readyChime.muted";

// A chime is earned only by a boot this page watched finish. Every start from
// the panel (Start, Restart) passes through "starting" while the page is
// polling; anything else that ends in "running" — the owner coming back to a
// tab that slept through a wake-on-join, or a start from the CLI — was not
// watched, and chiming then would ring when they look, not when it came up.
export function shouldChime(prev: string | null, next: string): boolean {
  return prev === "starting" && next === "running";
}

export function isChimeMuted(): boolean {
  try {
    return localStorage.getItem(MUTE_KEY) === "1";
  } catch {
    return false;
  }
}

export function setChimeMuted(muted: boolean) {
  try {
    if (muted) localStorage.setItem(MUTE_KEY, "1");
    else localStorage.removeItem(MUTE_KEY);
  } catch {
    // storage blocked — the toggle just won't stick past this page
  }
}

let ctx: AudioContext | null = null;

function audioContext(): AudioContext | null {
  if (ctx) return ctx;
  const AC = typeof window === "undefined" ? undefined
    : window.AudioContext ?? (window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext;
  if (!AC) return null;
  try {
    ctx = new AC();
  } catch {
    return null;
  }
  return ctx;
}

// Browsers keep an AudioContext suspended until it is resumed inside a user
// gesture (Safari/iOS strictly so; Chrome and Firefox also accept any earlier
// click on the page). Called from clicks/taps/keys on the page, so the first
// one — Start, Restart, or anything else — starts the context inside a gesture;
// after that, a later resume() is allowed without one. It is suspended again
// right away, so a panel tab holds no audio thread between chimes. The silent
// one-sample buffer is what iOS needs to really unlock.
let unlocked = false;
let playing = false;

export function unlockChime() {
  if (unlocked) return;
  const c = audioContext();
  if (!c) return;
  if (c.state !== "suspended") {
    unlocked = true;
    return;
  }
  c.resume().then(() => {
    unlocked = true;
    if (!playing) void c.suspend().catch(() => {});
  }, () => {});
  try {
    const src = c.createBufferSource();
    src.buffer = c.createBuffer(1, 1, 22050);
    src.connect(c.destination);
    src.start(0);
  } catch {
    // not fatal: resume() alone is enough outside iOS
  }
}

// A resume() the browser refuses stays pending until some later gesture lets
// it through — possibly minutes on. A chime that late is noise, not news.
const STALE_MS = 1500;

// Two short rising notes (E5 → A5), under half a second in total. The context
// is suspended again afterwards so an idle panel tab holds no audio thread.
export function playChime() {
  const c = audioContext();
  if (!c) return;
  const requested = Date.now();
  const play = () => {
    if (Date.now() - requested > STALE_MS) return;
    playing = true;
    const t0 = c.currentTime + 0.02;
    [659.25, 880].forEach((freq, i) => {
      const start = t0 + i * 0.16;
      const osc = c.createOscillator();
      const gain = c.createGain();
      osc.type = "sine";
      osc.frequency.value = freq;
      gain.gain.setValueAtTime(0.0001, start);
      gain.gain.exponentialRampToValueAtTime(0.18, start + 0.015);
      gain.gain.exponentialRampToValueAtTime(0.0001, start + 0.28);
      osc.connect(gain).connect(c.destination);
      osc.start(start);
      osc.stop(start + 0.3);
    });
    setTimeout(() => {
      playing = false;
      void c.suspend().catch(() => {});
    }, 800);
  };
  if (c.state === "running") play();
  else c.resume().then(play, () => {});
}

// Test seam: the context is a module singleton.
export function __resetChimeForTest() {
  ctx = null;
  unlocked = false;
  playing = false;
}
