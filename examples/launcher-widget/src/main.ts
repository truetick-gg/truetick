import { mountWidget } from "./widget";

const root = document.getElementById("truetick");
if (!root) {
  throw new Error('missing <div id="truetick"> in index.html');
}

const clientId = import.meta.env.VITE_TRUETICK_CLIENT_ID as string | undefined;
const baseUrl = import.meta.env.VITE_TRUETICK_API_URL as string | undefined;
// Only for testing against a staging panel — see README's "Verification URL safety" section.
const panelOrigin = import.meta.env.VITE_TRUETICK_PANEL_URL as string | undefined;

if (!clientId) {
  root.textContent = "Set VITE_TRUETICK_CLIENT_ID in .env (see README.md) to run this example.";
} else {
  mountWidget(root, {
    clientId,
    baseUrl,
    panelOrigin,
    openUrl: (u: string) => window.open(u, "_blank", "noopener"),
  });
}
