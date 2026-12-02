"use client";
import { useConfirm } from "@/components/ui";
import { Button } from "@/components/ui";
import { IconTrash, IconAlert } from "@/components/icons";

// Small client child so the server-component page can include confirm demos.
// The ConfirmProvider is mounted by dashboard/layout.tsx (via ConfirmRoot),
// so useConfirm() is available to any client component inside /dashboard.
export function ConfirmDemo() {
  const confirm = useConfirm();

  async function runDanger() {
    await confirm({
      tone: "danger",
      icon: <IconTrash size={16} />,
      title: "Delete server",
      body: "This action is permanent and cannot be undone.",
      consequences: ["All world data will be wiped", "Active players will be disconnected"],
      requireText: "my-server",
      confirmLabel: "Delete forever",
      busyLabel: "Deleting…",
      run: () => new Promise((res) => setTimeout(res, 1200)),
    });
  }

  async function runDefault() {
    await confirm({
      title: "Restart server",
      body: "Players will be kicked for ~15 seconds.",
      confirmLabel: "Restart",
      busyLabel: "Restarting…",
      run: () => new Promise((res) => setTimeout(res, 800)),
    });
  }

  async function runRequireText() {
    await confirm({
      tone: "danger",
      icon: <IconAlert size={16} />,
      title: "Wipe world data",
      requireText: "wipe",
      confirmLabel: "Wipe",
    });
  }

  return (
    <div style={{ display: "flex", gap: 10, flexWrap: "wrap" }}>
      <Button variant="danger" onClick={runDanger}>
        Danger + requireText + run
      </Button>
      <Button onClick={runDefault}>
        Default + run (busy)
      </Button>
      <Button variant="ghost" onClick={runRequireText}>
        requireText only (no run)
      </Button>
    </div>
  );
}
