import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { ChangeEmailForm } from "@/components/ChangeEmailForm";

describe("ChangeEmailForm", () => {
  it("change-email form posts new email + current password", async () => {
    const action = vi.fn(async (_prev: unknown, _form: FormData) => "");
    render(<ChangeEmailForm action={action} />);
    fireEvent.change(screen.getByLabelText(/new email/i), { target: { value: "new@example.com" } });
    fireEvent.change(screen.getByLabelText(/current password/i), { target: { value: "mypassword" } });
    fireEvent.click(screen.getByRole("button", { name: /change email/i }));
    await waitFor(() => expect(action).toHaveBeenCalled());
    const form = action.mock.calls[0][1] as FormData;
    expect(form.get("newEmail")).toBe("new@example.com");
    expect(form.get("currentPassword")).toBe("mypassword");
  });

  it("labeled fields, both required", () => {
    render(<ChangeEmailForm action={vi.fn(async () => "")} />);
    expect(screen.getByLabelText(/new email/i)).toBeRequired();
    expect(screen.getByLabelText(/current password/i)).toBeRequired();
  });

  it("shows the action's error text on failure", async () => {
    const action = vi.fn(async () => "Current password is incorrect");
    render(<ChangeEmailForm action={action} />);
    fireEvent.change(screen.getByLabelText(/new email/i), { target: { value: "new@example.com" } });
    fireEvent.change(screen.getByLabelText(/current password/i), { target: { value: "wrongpass" } });
    fireEvent.click(screen.getByRole("button", { name: /change email/i }));
    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent(/current password is incorrect/i);
    });
  });

  it("confirms success with the submitted new email and clears the fields", async () => {
    const action = vi.fn(async () => "");
    render(<ChangeEmailForm action={action} />);
    const newEmail = screen.getByLabelText(/new email/i) as HTMLInputElement;
    const currentPassword = screen.getByLabelText(/current password/i) as HTMLInputElement;
    fireEvent.change(newEmail, { target: { value: "new@example.com" } });
    fireEvent.change(currentPassword, { target: { value: "mypassword" } });
    fireEvent.click(screen.getByRole("button", { name: /change email/i }));
    await waitFor(() => {
      expect(screen.getByRole("status")).toHaveTextContent(/we sent a confirmation to new@example\.com/i);
    });
    expect(currentPassword.value).toBe("");
  });
});
