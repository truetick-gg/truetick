import { describe, it, expect } from "vitest";
import { describeAccountAudit } from "@/lib/accountAudit";
import type { AccountAuditEntry } from "@/lib/api";

const base: AccountAuditEntry = {
  actorUserId: "u-host", actorEmail: "host@x.com", actorKind: "user",
  action: "member.remove", targetUserId: "u-joey", targetEmail: "joey@x.com",
  detail: "owner", createdAt: "2026-09-28T10:00:00Z",
};

describe("describeAccountAudit", () => {
  it("names who removed whom and the role they had", () => {
    expect(describeAccountAudit(base, "u-other")).toBe("host@x.com removed joey@x.com (was owner)");
  });

  it("says you for the viewer, on either side", () => {
    expect(describeAccountAudit(base, "u-host")).toBe("You removed joey@x.com (was owner)");
    expect(describeAccountAudit(base, "u-joey")).toBe("host@x.com removed you (was owner)");
    expect(describeAccountAudit({ ...base, action: "member.role", detail: "owner -> member" }, "u-joey"))
      .toBe("host@x.com changed your role: owner -> member");
  });

  it("role change, scope change and accepted invite", () => {
    expect(describeAccountAudit({ ...base, action: "member.role", detail: "member -> owner" }, "x"))
      .toBe("host@x.com changed joey@x.com's role: member -> owner");
    expect(describeAccountAudit({ ...base, action: "member.servers", detail: "cedarsmp,lobby" }, "x"))
      .toBe("host@x.com set joey@x.com's servers: cedarsmp, lobby");
    expect(describeAccountAudit({ ...base, action: "member.servers", detail: "none" }, "x"))
      .toBe("host@x.com set joey@x.com's servers: none");
    expect(describeAccountAudit({ ...base, action: "member.join", actorUserId: "u-joey", actorEmail: "joey@x.com", detail: "owner (already a member as owner)" }, "x"))
      .toBe("joey@x.com accepted an invite as owner (already a member as owner)");
  });

  it("never invents a person: no signed-in actor is a bot or integration, a vanished user is a deleted user", () => {
    expect(describeAccountAudit({ ...base, actorUserId: "", actorEmail: "", actorKind: "account" }, "x")).toBe("A bot or integration removed joey@x.com (was owner)");
    expect(describeAccountAudit({ ...base, actorUserId: "", actorEmail: "", actorKind: "user" }, "x")).toBe("An unknown caller removed joey@x.com (was owner)");
    expect(describeAccountAudit({ ...base, targetEmail: "" }, "x")).toBe("host@x.com removed a deleted user (was owner)");
  });

  it("marks changes the AI assistant made for someone", () => {
    expect(describeAccountAudit({ ...base, actorKind: "assistant" }, "x")).toBe("host@x.com (via the AI assistant) removed joey@x.com (was owner)");
  });
});
