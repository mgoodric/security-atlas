import { describe, expect, test } from "vitest";

import type { Notification } from "@/lib/api/audit";

import {
  inAppPath,
  mergeNotificationPages,
  notificationView,
} from "./notification-view";

function note(type: string, payload: Record<string, unknown>): Notification {
  return {
    id: "n1",
    type,
    payload,
    created_at: "2026-01-01T00:00:00Z",
  } as Notification;
}

describe("notificationView (#3231)", () => {
  test("an owner assignment lists each control with its action and link", () => {
    const v = notificationView(
      note("control.owner_assigned", {
        controls: [
          { title: "A", action: "Attest", link: "/controls/a/attest" },
          { title: "B", action: "Check evidence source", link: "/controls/b" },
        ],
      }),
    );
    expect(v.heading).toBe("You were made the owner of 2 controls");
    expect(v.lines).toEqual([
      { text: "A", action: "Attest", href: "/controls/a/attest" },
      { text: "B", action: "Check evidence source", href: "/controls/b" },
    ]);
  });

  test("one control reads in the singular", () => {
    const v = notificationView(
      note("control.owner_assigned", { controls: [{ title: "A" }] }),
    );
    expect(v.heading).toBe("You were made the owner of a control");
  });

  test("a refused SCIM deactivation says what to do", () => {
    const v = notificationView(
      note("super_admin.deprovision_refused", { user_id: "u1" }),
    );
    expect(v.heading).toBe("Deactivation of the last super admin was refused");
    expect(v.lines).toEqual([
      {
        text: "The account stays active. Grant super admin to someone else, then deactivate it again.",
        href: "/admin/super-admins",
      },
    ]);
  });

  test("an unknown type gets a generic heading, never the raw type", () => {
    expect(notificationView(note("x.y", {}))).toEqual({
      heading: "Notification",
      lines: [],
    });
  });

  test("only same-origin paths become links", () => {
    expect(inAppPath("/controls/a")).toBe("/controls/a");
    for (const bad of [
      "https://example.test/a",
      "//example.test/a",
      "/\\example.test",
      "javascript:alert(1)",
      7,
    ]) {
      expect(inAppPath(bad)).toBeUndefined();
    }
  });
});

describe("notification paging", () => {
  const row = (id: string) => ({ id }) as Notification;
  const full = { notifications: [row("a"), row("b")] };

  test("drops a row repeated across pages", () => {
    const merged = mergeNotificationPages([
      full,
      { notifications: [row("b"), row("c")] },
    ]);
    expect(merged.map((n) => n.id)).toEqual(["a", "b", "c"]);
  });
});
