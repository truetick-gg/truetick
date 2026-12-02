import { describe, it, expect } from "vitest";
import { parseSSE } from "@/lib/assistant";

describe("parseSSE", () => {
  it("parses whole frames and carries a partial one", () => {
    const a = parseSSE('data: {"type":"text","text":"hi"}\n\ndata: {"type":"do', "");
    expect(a.events).toEqual([{ type: "text", text: "hi" }]);
    const b = parseSSE('ne"}\n\n', a.carry);
    expect(b.events).toEqual([{ type: "done" }]);
    expect(b.carry).toBe("");
  });

  it("drops a malformed frame instead of throwing", () => {
    const r = parseSSE("data: {not json}\n\n", "");
    expect(r.events).toEqual([]);
  });
});
