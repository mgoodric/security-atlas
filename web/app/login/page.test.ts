// #3524 — the sign-in page's way back carries no tenant_id that
// /oauth/authorize would refuse.

import type { ReactElement, ReactNode } from "react";
import { describe, expect, test, vi } from "vitest";

vi.mock("next/headers", () => ({
  cookies: async () => ({ get: () => undefined }),
}));
vi.mock("next/navigation", () => ({ redirect: vi.fn() }));
vi.mock("./actions", () => ({ signIn: vi.fn(), signInLocal: vi.fn() }));
vi.mock("@/lib/auth/login.server", () => ({
  fetchInstallState: async () => ({ single_tenant: true, sso: true }),
  hasValidSession: async () => false,
}));

import LoginPage from "./page";

// The values the page's forms send under name.
function sent(node: ReactNode, name: string): unknown[] {
  if (Array.isArray(node)) return node.flatMap((n) => sent(n, name));
  const props = (node as ReactElement<Record<string, unknown>> | null)?.props;
  if (!props) return [];
  const own = props.name === name ? [props.value] : [];
  return [...own, ...sent(props.children as ReactNode, name)];
}

describe("LoginPage way back to authorize", () => {
  const way = "/oauth/authorize?client_id=c&state=s";
  const tenant = "00000000-0000-0000-0000-2755a0001111";

  test.each([
    [`${way}&tenant_id=acme`, way],
    [`${way}&tenant_id=${tenant}`, `${way}&tenant_id=${tenant}`],
  ])("sends %s on as %s", async (from, back) => {
    const page = await LoginPage({
      searchParams: Promise.resolve({ from, error: "x" }),
    });
    expect(sent(page, "from")).toEqual([back]);
    expect(sent(page, "return_to")).toEqual([back]);
  });
});
