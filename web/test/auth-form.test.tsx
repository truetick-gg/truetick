import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, act, waitFor, within } from "@testing-library/react";
import { AuthForm } from "@/components/AuthForm";

const noop = vi.fn(async () => "");

describe("AuthForm", () => {
  it("login: labeled fields, required, link home and to signup", () => {
    render(<AuthForm mode="login" action={noop} />);
    expect(screen.getByRole("heading", { level: 1, name: /log in/i })).toBeInTheDocument();
    expect(screen.getByLabelText(/email/i)).toBeRequired();
    expect(screen.getByLabelText(/password/i)).toBeRequired();
    expect(screen.getByRole("link", { name: /truetick/i })).toHaveAttribute("href", "/");
    expect(screen.getByRole("link", { name: /sign up/i })).toHaveAttribute("href", "/signup");
  });

  it("signup: enforces 8+ chars on the client", () => {
    render(<AuthForm mode="signup" action={noop} />);
    expect(screen.getByLabelText(/password/i)).toHaveAttribute("minlength", "8");
  });

  it("show/hide password toggle flips the input type", () => {
    render(<AuthForm mode="login" action={noop} />);
    const pw = screen.getByLabelText(/password/i);
    expect(pw).toHaveAttribute("type", "password");
    fireEvent.click(screen.getByRole("button", { name: /show password/i }));
    expect(pw).toHaveAttribute("type", "text");
  });
});

// UI/UX wave 1 (C, D) — the form must not throw away what the user typed, must
// explain the password rule where it stays visible, and must carry `next`
// between login and signup so a modpack/invite deep link survives either path.
describe("AuthForm — funnel fixes", () => {
  it("keeps the typed email after the server returns an error", async () => {
    const failing = vi.fn(async () => "Sign-up failed");
    render(<AuthForm mode="signup" action={failing} />);
    const email = screen.getByLabelText(/email/i) as HTMLInputElement;
    fireEvent.change(email, { target: { value: "steve@example.com" } });
    fireEvent.change(screen.getByLabelText(/password/i), { target: { value: "password123" } });
    await act(async () => { fireEvent.submit(email.form!); });
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("Sign-up failed"));
    expect((screen.getByLabelText(/email/i) as HTMLInputElement).value).toBe("steve@example.com");
  });

  it("signup: states the password rule as visible help text tied to the field", () => {
    render(<AuthForm mode="signup" action={noop} />);
    const pw = screen.getByLabelText(/password/i);
    const hintId = pw.getAttribute("aria-describedby");
    expect(hintId).toBeTruthy();
    expect(document.getElementById(hintId!)).toHaveTextContent("At least 8 characters.");
  });

  it("signup: the referral select has an accessible name", () => {
    render(<AuthForm mode="signup" action={noop} />);
    expect(screen.getByRole("combobox", { name: /how did you hear about us/i })).toBeInTheDocument();
  });

  it("an already-registered email offers log in and password reset", async () => {
    const taken = vi.fn(async () => "That email is already registered");
    render(<AuthForm mode="signup" action={taken} />);
    const email = screen.getByLabelText(/email/i) as HTMLInputElement;
    fireEvent.change(email, { target: { value: "steve@example.com" } });
    fireEvent.change(screen.getByLabelText(/password/i), { target: { value: "password123" } });
    await act(async () => { fireEvent.submit(email.form!); });
    const alert = await screen.findByRole("alert");
    expect(within(alert).getByRole("link", { name: /log in/i })).toHaveAttribute("href", "/login");
    expect(within(alert).getByRole("link", { name: /forgot password/i })).toHaveAttribute("href", "/forgot");
  });

  it("login: the sign-up link carries next", () => {
    render(<AuthForm mode="login" action={noop} next="/dashboard/servers/new?modpack=atm10" />);
    expect(screen.getByRole("link", { name: /sign up/i })).toHaveAttribute(
      "href", "/signup?next=%2Fdashboard%2Fservers%2Fnew%3Fmodpack%3Datm10");
  });

  it("signup: posts next and the log-in link carries it", () => {
    const { container } = render(<AuthForm mode="signup" action={noop} next="/invite?token=abc" />);
    expect(container.querySelector('input[type="hidden"][name="next"]')).toHaveAttribute("value", "/invite?token=abc");
    expect(screen.getByRole("link", { name: /^log in$/i })).toHaveAttribute("href", "/login?next=%2Finvite%3Ftoken%3Dabc");
  });
});
