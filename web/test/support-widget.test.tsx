import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";

vi.mock("next/navigation", () => ({ usePathname: () => "/pricing" }));
import { SupportWidget } from "@/components/SupportWidget";

describe("SupportWidget", () => {
  it("opens the panel with a Discord link, a form and a mailto fallback", () => {
    render(<SupportWidget action={vi.fn(async () => ({ ok: true }))} />);
    fireEvent.click(screen.getByRole("button", { name: /support/i }));
    expect(screen.getByRole("link", { name: /discord/i })).toBeInTheDocument();
    expect(screen.getByLabelText(/your email/i)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /support@truetick\.gg/i }))
      .toHaveAttribute("href", "mailto:support@truetick.gg");
  });

  it("submits the form (with the current page) and shows the sent confirmation", async () => {
    const action = vi.fn(async (_fd: FormData) => ({ ok: true }));
    render(<SupportWidget action={action} />);
    fireEvent.click(screen.getByRole("button", { name: /support/i }));
    fireEvent.change(screen.getByLabelText(/your email/i), { target: { value: "u@e.com" } });
    fireEvent.change(screen.getByLabelText(/message/i), { target: { value: "hi" } });
    fireEvent.click(screen.getByRole("button", { name: /send/i }));
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent(/we.ll reply to u@e\.com/i));
    const form = action.mock.calls[0][0] as FormData;
    expect(form.get("page")).toBe("/pricing");
    expect(form.get("website")).toBe(""); // honeypot present and empty
  });

  it("shows the action's error and keeps the form for retry", async () => {
    const action = vi.fn(async () => ({ error: "Too many messages — please try again later." }));
    render(<SupportWidget action={action} />);
    fireEvent.click(screen.getByRole("button", { name: /support/i }));
    fireEvent.change(screen.getByLabelText(/your email/i), { target: { value: "u@e.com" } });
    fireEvent.change(screen.getByLabelText(/message/i), { target: { value: "hi" } });
    fireEvent.click(screen.getByRole("button", { name: /send/i }));
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(/too many/i));
    expect(screen.getByLabelText(/message/i)).toBeInTheDocument();
  });

  it("recovers when the action transport rejects: shows an error and re-enables Send", async () => {
    const action = vi.fn(async () => { throw new Error("boom"); });
    render(<SupportWidget action={action} />);
    fireEvent.click(screen.getByRole("button", { name: /support/i }));
    fireEvent.change(screen.getByLabelText(/your email/i), { target: { value: "u@e.com" } });
    fireEvent.change(screen.getByLabelText(/message/i), { target: { value: "hi" } });
    fireEvent.click(screen.getByRole("button", { name: /send/i }));
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(/could not send/i));
    const send = screen.getByRole("button", { name: /send/i });
    expect(send).not.toBeDisabled();
    expect(send).toHaveTextContent("Send");
  });

  it("prefills the reply email for logged-in users", () => {
    render(<SupportWidget action={vi.fn(async () => ({ ok: true }))} defaultEmail="me@acc.com" />);
    fireEvent.click(screen.getByRole("button", { name: /support/i }));
    expect(screen.getByLabelText(/your email/i)).toHaveValue("me@acc.com");
  });

  it("closes on Escape", () => {
    render(<SupportWidget action={vi.fn(async () => ({ ok: true }))} />);
    fireEvent.click(screen.getByRole("button", { name: /support/i }));
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });
});
