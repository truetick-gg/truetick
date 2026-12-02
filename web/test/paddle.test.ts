import { describe, it, expect, afterEach, vi } from "vitest";
import { isPaddleConfigured, paddleConfig } from "@/lib/paddle";

afterEach(() => vi.unstubAllEnvs());

describe("paddle config", () => {
  it("isPaddleConfigured reflects the client token", () => {
    vi.stubEnv("NEXT_PUBLIC_PADDLE_CLIENT_TOKEN", "");
    expect(isPaddleConfigured()).toBe(false);
    vi.stubEnv("NEXT_PUBLIC_PADDLE_CLIENT_TOKEN", "live_token");
    expect(isPaddleConfigured()).toBe(true);
  });
  it("paddleConfig reflects token + environment", () => {
    vi.stubEnv("NEXT_PUBLIC_PADDLE_CLIENT_TOKEN", "tok");
    vi.stubEnv("NEXT_PUBLIC_PADDLE_ENV", "production");
    const cfg = paddleConfig();
    expect(cfg.token).toBe("tok");
    expect(cfg.environment).toBe("production");
  });
  it("paddleConfig defaults to sandbox when env is unset", () => {
    vi.stubEnv("NEXT_PUBLIC_PADDLE_CLIENT_TOKEN", "tok");
    const cfg = paddleConfig();
    expect(cfg.environment).toBe("sandbox");
  });
});
