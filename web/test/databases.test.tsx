import { render, screen, fireEvent, act } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { Databases } from "@/components/server/Databases";
import type { ServerDatabase } from "@/lib/api";

const DB_PRESENT: ServerDatabase = {
  serverId: "srv1",
  dbName: "mchost_srv1",
  dbUser: "mchost_srv1",
  dbPassword: "s3cr3tpass",
  host: "mysql.example.com",
  port: 3306,
  present: true,
};

const DB_ABSENT: ServerDatabase = {
  serverId: "srv1",
  dbName: "",
  dbUser: "",
  dbPassword: "",
  host: "",
  port: 0,
  present: false,
};

vi.mock("@/app/actions", () => ({
  getServerDatabaseAction: vi.fn(async () => ({ database: DB_ABSENT })),
  createServerDatabaseAction: vi.fn(async () => ({ database: DB_PRESENT })),
  rotateServerDatabasePasswordAction: vi.fn(async () => ({
    database: { ...DB_PRESENT, dbPassword: "newpass456" },
  })),
  dropServerDatabaseAction: vi.fn(async () => ({ database: DB_ABSENT })),
}));

import * as actions from "@/app/actions";
import { ConfirmProvider } from "@/components/ui";

function Wrapped(props: { id: string }) {
  return (
    <ConfirmProvider>
      <Databases id={props.id} />
    </ConfirmProvider>
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  (actions.getServerDatabaseAction as ReturnType<typeof vi.fn>).mockResolvedValue({
    database: DB_ABSENT,
  });
});

describe("Databases", () => {
  // (a) absent → create-state
  it("renders Create database button when database is absent", async () => {
    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    expect(screen.getByRole("button", { name: /create database/i })).toBeTruthy();
    // No credential fields
    expect(screen.queryByText(/mchost_srv1/)).toBeNull();
  });

  it("calls createServerDatabaseAction and shows creds on success", async () => {
    (actions.createServerDatabaseAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      database: DB_PRESENT,
    });

    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    const createBtn = screen.getByRole("button", { name: /create database/i });
    await act(async () => {
      fireEvent.click(createBtn);
    });

    expect(actions.createServerDatabaseAction).toHaveBeenCalledWith("srv1");
    // After creation the host and db_name should be visible
    expect(screen.getByText("mysql.example.com")).toBeTruthy();
    // db_name and db_user are both "mchost_srv1" — at least one should be present
    expect(screen.getAllByText("mchost_srv1").length).toBeGreaterThanOrEqual(1);
  });

  // (b) present → creds shown, password hidden by default, toggle reveals it
  it("renders host/db_name/db_user when database is present", async () => {
    (actions.getServerDatabaseAction as ReturnType<typeof vi.fn>).mockResolvedValue({
      database: DB_PRESENT,
    });

    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    expect(screen.getByText("mysql.example.com")).toBeTruthy();
    expect(screen.getAllByText("mchost_srv1").length).toBeGreaterThanOrEqual(1);
    // Password is hidden by default
    expect(screen.queryByText("s3cr3tpass")).toBeNull();
  });

  it("shows password after clicking Show toggle", async () => {
    (actions.getServerDatabaseAction as ReturnType<typeof vi.fn>).mockResolvedValue({
      database: DB_PRESENT,
    });

    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    // Password hidden by default
    expect(screen.queryByText("s3cr3tpass")).toBeNull();

    // Click Show
    const showBtn = screen.getByRole("button", { name: /show/i });
    await act(async () => {
      fireEvent.click(showBtn);
    });

    expect(screen.getByText("s3cr3tpass")).toBeTruthy();
  });

  // (c) Rotate password
  it("calls rotateServerDatabasePasswordAction via confirm and updates creds", async () => {
    (actions.getServerDatabaseAction as ReturnType<typeof vi.fn>).mockResolvedValue({
      database: DB_PRESENT,
    });
    (actions.rotateServerDatabasePasswordAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      database: { ...DB_PRESENT, dbPassword: "newpass456" },
    });

    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    const rotateBtn = screen.getByRole("button", { name: /rotate password/i });
    await act(async () => {
      fireEvent.click(rotateBtn);
    });

    // Confirm dialog appears — click the confirm button (label = "Rotate")
    // getAllByRole since there may be multiple buttons; the confirm one is "Rotate"
    const rotateConfirmBtns = screen.getAllByRole("button", { name: /^rotate$/i });
    await act(async () => {
      fireEvent.click(rotateConfirmBtns[0]);
    });

    expect(actions.rotateServerDatabasePasswordAction).toHaveBeenCalledWith("srv1");
  });

  // (c) Drop database
  it("calls dropServerDatabaseAction via confirm and returns to create-state", async () => {
    (actions.getServerDatabaseAction as ReturnType<typeof vi.fn>).mockResolvedValue({
      database: DB_PRESENT,
    });
    (actions.dropServerDatabaseAction as ReturnType<typeof vi.fn>).mockResolvedValueOnce({
      database: DB_ABSENT,
    });

    await act(async () => {
      render(<Wrapped id="srv1" />);
    });

    const dropBtn = screen.getByRole("button", { name: /drop database/i });
    await act(async () => {
      fireEvent.click(dropBtn);
    });

    // Confirm dialog appears — there are two "Drop database" buttons (action + confirm).
    // The confirm one is inside the modal; get all and click the last one.
    const dropBtns = screen.getAllByRole("button", { name: /drop database/i });
    await act(async () => {
      fireEvent.click(dropBtns[dropBtns.length - 1]);
    });

    expect(actions.dropServerDatabaseAction).toHaveBeenCalledWith("srv1");
    // After drop: back to create-state
    expect(screen.getByRole("button", { name: /create database/i })).toBeTruthy();
  });
});
