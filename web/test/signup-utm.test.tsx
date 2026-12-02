import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, waitFor } from "@testing-library/react";
import { AuthForm } from "@/components/AuthForm";
import { captureUtm } from "@/lib/utm";

// Signup attribution (2026-10-10): first-touch utm_* tags ride the tab's
// sessionStorage from the landing page to the signup form.
describe("captureUtm", () => {
  beforeEach(() => sessionStorage.clear());

  it("remembers the landing URL's tags", () => {
    expect(captureUtm("?utm_source=google&utm_medium=cpc&utm_campaign=test-2026-10")).toEqual({ source: "google", medium: "cpc", campaign: "test-2026-10" });
    expect(captureUtm("")).toEqual({ source: "google", medium: "cpc", campaign: "test-2026-10" });
  });

  it("first touch wins over a later tagged URL", () => {
    captureUtm("?utm_source=youtube&utm_campaign=ram-ep4");
    expect(captureUtm("?utm_source=google")).toEqual({ source: "youtube", medium: "", campaign: "ram-ep4" });
  });

  it("an untagged visit stores nothing", () => {
    expect(captureUtm("?ref=abc&gclid=xyz")).toEqual({ source: "", medium: "", campaign: "" });
    expect(sessionStorage.getItem("tt_utm")).toBeNull();
  });

  it("a corrupt stored value is ignored, not thrown", () => {
    sessionStorage.setItem("tt_utm", "{not json");
    expect(captureUtm("?utm_source=google").source).toBe("google");
  });
});

describe("AuthForm — utm hidden fields", () => {
  beforeEach(() => sessionStorage.clear());
  const noop = vi.fn(async () => "");

  it("signup posts the tab's tags", async () => {
    sessionStorage.setItem("tt_utm", JSON.stringify({ source: "google", medium: "cpc", campaign: "test-2026-10" }));
    const { container } = render(<AuthForm mode="signup" action={noop} />);
    await waitFor(() => expect(container.querySelector('input[name="utm_source"]')).toHaveAttribute("value", "google"));
    expect(container.querySelector('input[name="utm_medium"]')).toHaveAttribute("value", "cpc");
    expect(container.querySelector('input[name="utm_campaign"]')).toHaveAttribute("value", "test-2026-10");
  });

  it("a direct landing on /signup?utm_... posts the URL's tags", async () => {
    window.history.replaceState(null, "", "/signup?utm_source=reddit&utm_campaign=launch");
    try {
      const { container } = render(<AuthForm mode="signup" action={noop} />);
      await waitFor(() => expect(container.querySelector('input[name="utm_source"]')).toHaveAttribute("value", "reddit"));
      expect(container.querySelector('input[name="utm_campaign"]')).toHaveAttribute("value", "launch");
    } finally {
      window.history.replaceState(null, "", "/");
    }
  });

  it("login carries no utm fields", () => {
    const { container } = render(<AuthForm mode="login" action={noop} />);
    expect(container.querySelector('input[name="utm_source"]')).toBeNull();
  });
});
