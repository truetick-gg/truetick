import { describe, it, expect, beforeEach, afterEach } from "vitest";
import { createSession } from "@/lib/session";

// L-1: the dev secret fallback must apply ONLY in an explicit development/test
// environment. A missing SESSION_SECRET under any other NODE_ENV (unset, staging,
// production) must fail closed — otherwise cookies are signed with a public
// constant and admin sessions are forgeable. secret() reads process.env at call
// time, so mutating it per test exercises the gate.

// NODE_ENV is typed read-only by the Next types; mutate via a string-indexed view.
const env = process.env as Record<string, string | undefined>;
function setEnv(k: string, v: string | undefined) {
  if (v === undefined) delete env[k];
  else env[k] = v;
}

describe("session secret fallback (L-1)", () => {
  let origEnv: string | undefined;
  let origSecret: string | undefined;
  beforeEach(() => {
    origEnv = env.NODE_ENV;
    origSecret = env.SESSION_SECRET;
  });
  afterEach(() => {
    setEnv("NODE_ENV", origEnv);
    setEnv("SESSION_SECRET", origSecret);
  });

  it("fails closed when NODE_ENV is not development/test and no secret is set", () => {
    setEnv("SESSION_SECRET", undefined);
    setEnv("NODE_ENV", "staging");
    expect(() => createSession("a", "e@x.com")).toThrow(/SESSION_SECRET/);
  });

  it("still allows the dev fallback in development", () => {
    setEnv("SESSION_SECRET", undefined);
    setEnv("NODE_ENV", "development");
    expect(() => createSession("a", "e@x.com")).not.toThrow();
  });
});
