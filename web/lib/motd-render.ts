// MOTD preview for the "Server list" card. Approximates how the multiplayer
// list draws the description: legacy § codes, a literal backslash-n (how the
// panel field stores a line break) starting line two, two lines at most.
// The preview is labelled "approximate font" — this is not the game's renderer.

export type MotdSpan = {
  text: string; color: string; bold: boolean; italic: boolean; underline: boolean; strike: boolean; obfuscated: boolean;
};

// Grey default for text before any colour code (preview approximation).
export const MOTD_DEFAULT_COLOR = "#808080";

const COLORS: Record<string, string> = {
  "0": "#000000", "1": "#0000AA", "2": "#00AA00", "3": "#00AAAA", "4": "#AA0000", "5": "#AA00AA",
  "6": "#FFAA00", "7": "#AAAAAA", "8": "#555555", "9": "#5555FF", a: "#55FF55", b: "#55FFFF",
  c: "#FF5555", d: "#FF55FF", e: "#FFFF55", f: "#FFFFFF",
};

type Style = Omit<MotdSpan, "text">;
const RESET: Style = { color: MOTD_DEFAULT_COLOR, bold: false, italic: false, underline: false, strike: false, obfuscated: false };

function rawLines(motd: string): string[] {
  return motd.replace(/\\n/g, "\n").split("\n").slice(0, 2);
}

// motdLineCount mirrors internal/proxy.ownerMOTDLines: an empty 2nd line
// (a trailing \n) is a one-line MOTD.
export function motdLineCount(motd: string): 0 | 1 | 2 {
  if (motd === "") return 0;
  const lines = rawLines(motd);
  return lines.length === 2 && lines[1] !== "" ? 2 : 1;
}

export function parseMotd(motd: string): MotdSpan[][] {
  if (motd === "") return [];
  return rawLines(motd).map(parseLine);
}

function parseLine(line: string): MotdSpan[] {
  const out: MotdSpan[] = [];
  let style: Style = { ...RESET };
  let buf = "";
  const flush = () => {
    if (buf) out.push({ text: buf, ...style });
    buf = "";
  };
  const chars = [...line];
  for (let i = 0; i < chars.length; i++) {
    if (chars[i] !== "§") {
      buf += chars[i];
      continue;
    }
    flush();
    const code = (chars[i + 1] ?? "").toLowerCase();
    i++; // the game consumes the code char even when it is unknown
    if (Object.hasOwn(COLORS, code)) style = { ...RESET, color: COLORS[code] };
    else if (code === "r") style = { ...RESET };
    else if (code === "l") style = { ...style, bold: true };
    else if (code === "o") style = { ...style, italic: true };
    else if (code === "n") style = { ...style, underline: true };
    else if (code === "m") style = { ...style, strike: true };
    else if (code === "k") style = { ...style, obfuscated: true };
  }
  flush();
  return out;
}
