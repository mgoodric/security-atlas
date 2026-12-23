import { describe, expect, test, vi } from "vitest";

import { SIGNED_OUT_MESSAGE } from "@/lib/api/download";

import { createApiLinkGuard } from "./api-link-guard";

const ORIGIN = "http://web";
const settle = () => new Promise((r) => setTimeout(r, 0));

function setup(status: number | Error = 200) {
  const location = {
    origin: ORIGIN,
    pathname: "/risks",
    search: "?owner=me",
    assign: vi.fn(),
  };
  const fetch = vi.fn(async () => {
    if (status instanceof Error) throw status;
    return { status };
  });
  return { location, fetch, guard: createApiLinkGuard({ location, fetch }) };
}

function click(href: string | null, over: Partial<MouseEvent> = {}) {
  const link = { href: href ?? "", click: vi.fn() };
  const event = {
    button: 0,
    defaultPrevented: false,
    preventDefault: vi.fn(),
    target: { closest: () => (href === null ? null : link) },
    ...over,
  } as unknown as MouseEvent;
  return { link, event };
}

describe("createApiLinkGuard", () => {
  test("an expired session goes to sign-in and the link is not followed", async () => {
    const { guard, fetch, location } = setup(401);
    const { link, event } = click(`${ORIGIN}/api/risks/export?format=csv`);
    guard(event);
    expect(event.preventDefault).toHaveBeenCalled();
    await settle();
    expect(fetch).toHaveBeenCalledWith("/api/me", {
      cache: "no-store",
      signal: expect.any(AbortSignal),
    });
    expect(link.click).not.toHaveBeenCalled();
    const to = new URL(location.assign.mock.calls[0][0], ORIGIN);
    expect(to.pathname).toBe("/login");
    expect(Object.fromEntries(to.searchParams)).toEqual({
      from: "/risks?owner=me",
      error: SIGNED_OUT_MESSAGE,
    });
  });

  test.each<[string, number | Error]>([
    ["a live session", 200],
    ["a failing platform", 502],
    ["a check that cannot be made", new TypeError("offline")],
  ])("%s follows the link, checked once", async (_name, status) => {
    const { guard, fetch, location } = setup(status);
    const { link, event } = click(`${ORIGIN}/api/risks/export`);
    guard(event);
    await settle();
    expect(link.click).toHaveBeenCalledTimes(1);
    expect(location.assign).not.toHaveBeenCalled();

    // The click the guard itself made goes through untouched.
    const again = click(link.href).event;
    Object.assign(again, { target: { closest: () => link } });
    guard(again);
    expect(again.preventDefault).not.toHaveBeenCalled();
    expect(fetch).toHaveBeenCalledTimes(1);

    // The person's next click is checked afresh.
    guard(again);
    expect(again.preventDefault).toHaveBeenCalled();
  });

  test("a check that never answers still follows the link", async () => {
    const limit = new AbortController();
    const timeout = vi
      .spyOn(AbortSignal, "timeout")
      .mockReturnValue(limit.signal);
    const { location } = setup();
    const guard = createApiLinkGuard({
      location,
      fetch: (_input, init) =>
        new Promise((_resolve, reject) => {
          init?.signal?.addEventListener("abort", () =>
            reject(init.signal?.reason),
          );
        }),
    });
    const { link, event } = click(`${ORIGIN}/api/risks/export`);
    guard(event);
    await settle();
    expect(timeout).toHaveBeenCalledWith(3000);
    expect(link.click).not.toHaveBeenCalled();

    limit.abort();
    await settle();
    expect(link.click).toHaveBeenCalledTimes(1);
    expect(location.assign).not.toHaveBeenCalled();
    timeout.mockRestore();
  });

  test.each<[string, string | null, Partial<MouseEvent>?]>([
    ["not on a link", null],
    ["a page link", `${ORIGIN}/risks`],
    ["a saved blob", "blob:http://web/1234"],
    ["another origin", "http://elsewhere/api/x"],
    ["a handled click", `${ORIGIN}/api/x`, { defaultPrevented: true }],
    ["a middle button", `${ORIGIN}/api/x`, { button: 1 }],
    ["a meta click", `${ORIGIN}/api/x`, { metaKey: true }],
    ["a ctrl click", `${ORIGIN}/api/x`, { ctrlKey: true }],
    ["a shift click", `${ORIGIN}/api/x`, { shiftKey: true }],
    ["an alt click", `${ORIGIN}/api/x`, { altKey: true }],
  ])("leaves %s alone", (_name, href, over) => {
    const { guard, fetch } = setup(401);
    const { event } = click(href, over);
    guard(event);
    expect(event.preventDefault).not.toHaveBeenCalled();
    expect(fetch).not.toHaveBeenCalled();
  });
});
