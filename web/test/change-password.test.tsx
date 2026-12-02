import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { ChangePasswordForm } from "@/components/ChangePasswordForm";

describe("ChangePasswordForm", () => {
  it("labeled fields, client-side 8+ minimum on the new password", () => {
    render(<ChangePasswordForm action={vi.fn(async () => "")} />);
    expect(screen.getByLabelText(/current password/i)).toBeRequired();
    const next = screen.getByLabelText(/new password/i);
    expect(next).toBeRequired();
    expect(next).toHaveAttribute("minlength", "8");
  });

  it("shows the action's error text on failure", async () => {
    const action = vi.fn(async () => "Current password is incorrect.");
    render(<ChangePasswordForm action={action} />);
    fireEvent.change(screen.getByLabelText(/current password/i), { target: { value: "wrongpass" } });
    fireEvent.change(screen.getByLabelText(/new password/i), { target: { value: "newpassword" } });
    fireEvent.click(screen.getByRole("button", { name: /change password/i }));
    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent(/current password is incorrect/i);
    });
  });

  it("confirms success and clears the fields", async () => {
    const action = vi.fn(async () => "");
    render(<ChangePasswordForm action={action} />);
    const current = screen.getByLabelText(/current password/i) as HTMLInputElement;
    fireEvent.change(current, { target: { value: "oldpassword" } });
    fireEvent.change(screen.getByLabelText(/new password/i), { target: { value: "newpassword" } });
    fireEvent.click(screen.getByRole("button", { name: /change password/i }));
    await waitFor(() => {
      expect(screen.getByRole("status")).toHaveTextContent(/password changed/i);
    });
    expect(current.value).toBe("");
  });
});
