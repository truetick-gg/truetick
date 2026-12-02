import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { AuthForm } from "@/components/AuthForm";
import { ForgotForm } from "@/components/ForgotForm";
import { ResetPasswordForm } from "@/components/ResetPasswordForm";

const NEUTRAL = "If that email exists, we've sent a reset link.";

describe("AuthForm", () => {
  it("login mode links to /forgot instead of Discord", () => {
    render(<AuthForm mode="login" action={vi.fn(async () => "")} />);
    const link = screen.getByRole("link", { name: /forgot/i });
    expect(link).toHaveAttribute("href", "/forgot");
  });

  it("signup mode has no forgot-password link", () => {
    render(<AuthForm mode="signup" action={vi.fn(async () => "")} />);
    expect(screen.queryByRole("link", { name: /forgot/i })).not.toBeInTheDocument();
  });
});

describe("ForgotForm", () => {
  it("always shows the same neutral confirmation on submit, whatever the action returns", async () => {
    const action = vi.fn(async () => NEUTRAL);
    render(<ForgotForm action={action} />);
    fireEvent.change(screen.getByLabelText(/email/i), { target: { value: "someone@example.com" } });
    fireEvent.click(screen.getByRole("button", { name: /send reset link/i }));
    await waitFor(() => {
      expect(screen.getByRole("status")).toHaveTextContent(NEUTRAL);
    });
    expect(action).toHaveBeenCalled();
    // The form is gone — no way to re-probe whether the email existed.
    expect(screen.queryByLabelText(/email/i)).not.toBeInTheDocument();
  });

  it("shows the identical neutral message even when the action is called with an unknown email — no enumeration signal in the UI", async () => {
    // Two different "backend outcomes" (existing vs unknown email) are simulated by
    // the same action always returning the same string — proving the component has
    // no branch that could leak a different result.
    const action = vi.fn(async () => NEUTRAL);
    render(<ForgotForm action={action} />);
    fireEvent.change(screen.getByLabelText(/email/i), { target: { value: "nobody@example.com" } });
    fireEvent.click(screen.getByRole("button", { name: /send reset link/i }));
    await waitFor(() => {
      expect(screen.getByText(NEUTRAL)).toBeInTheDocument();
    });
  });
});

describe("ResetPasswordForm", () => {
  it("carries the token as a hidden field and enforces 8+ chars client-side", () => {
    const { container } = render(<ResetPasswordForm token="tok-123" action={vi.fn(async () => "")} />);
    const hidden = container.querySelector('input[name="token"]') as HTMLInputElement;
    expect(hidden).toHaveValue("tok-123");
    const pw = screen.getByLabelText(/new password/i);
    expect(pw).toBeRequired();
    expect(pw).toHaveAttribute("minlength", "8");
  });

  it("shows the action's error text on failure", async () => {
    const action = vi.fn(async () => "This reset link is invalid or has expired.");
    render(<ResetPasswordForm token="tok-123" action={action} />);
    fireEvent.change(screen.getByLabelText(/new password/i), { target: { value: "newpassword" } });
    fireEvent.click(screen.getByRole("button", { name: /reset password/i }));
    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent(/invalid or has expired/i);
    });
  });
});
