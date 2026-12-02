import { SwitchAccountButton } from "@/components/SwitchAccountButton";

// Names the account a page is about to act on, for a user who belongs to more
// than one. Login now opens the account last chosen (ttk_last_acct), so a
// member working in someone else's account is the normal state for a whole
// session — and these pages act on "the active account" without saying which:
// the CLI grant and API keys mint account-wide keys, the wallet takes a card
// payment, creating a server spends the balance. One account: nothing to say.
//
// Takes the list rather than fetching it: the pages read it with myAccounts()
// (shared with the layout's account menu in the same render) and pass [] on a
// failed read, which renders nothing rather than a guessed name.
export function ActiveAccountNotice({ accounts, activeAccountId, lead }: {
  accounts: { accountId: string; name: string }[];
  activeAccountId: string;
  lead: string;
}) {
  if (accounts.length < 2) return null;
  const label = (a: { accountId: string; name: string }) => a.name || a.accountId.slice(0, 8);
  const active = accounts.find((a) => a.accountId === activeAccountId);
  const others = accounts.filter((a) => a.accountId !== activeAccountId);
  return (
    <div className="block" role="note" data-testid="active-account-notice" style={{ padding: "12px 16px", marginBottom: 22 }}>
      <p className="mono fs-sm" style={{ margin: "0 0 8px" }}>
        {lead} <strong>{active ? label(active) : activeAccountId.slice(0, 8)}</strong>. You belong to more than one account. Switch first if you meant another:
      </p>
      <ul role="list" style={{ listStyle: "none", margin: 0, padding: 0, display: "grid", gap: 6 }}>
        {others.map((a) => (
          <li key={a.accountId} style={{ display: "flex", alignItems: "center", gap: 12, flexWrap: "wrap" }}>
            <span className="mono fs-sm">{label(a)}</span>
            <SwitchAccountButton accountId={a.accountId} />
          </li>
        ))}
      </ul>
    </div>
  );
}
