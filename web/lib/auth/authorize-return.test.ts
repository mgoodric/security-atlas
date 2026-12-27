// #3519 — only this install's own authorize request is treated as a way back.

import { describe, expect, test } from "vitest";

import {
  afterSignIn,
  authorizeReturn,
  authorizeTenant,
} from "./authorize-return";

const WAY = "/oauth/authorize?client_id=c&state=s";
const TENANT = "00000000-0000-0000-0000-2755a0003519";

describe("authorizeReturn", () => {
  test("keeps the authorize request as it is", () => {
    const full = `${WAY}&redirect_uri=https%3A%2F%2Fapp.example%2Fcb`;
    expect(authorizeReturn(full)).toBe(full);
  });

  test.each([
    [undefined],
    [""],
    ["/dashboard"],
    ["/oauth/authorize"],
    ["/oauth/authorizex?a=1"],
    ["/oauth/authorize/../x?a=1"],
    ["/oauth%2Fauthorize?a=1"],
    ["/oauth/%61uthorize?a=1"],
    ["https://evil.example/oauth/authorize?a=1"],
    ["//evil.example/oauth/authorize?a=1"],
    ["/\\evil.example/oauth/authorize?a=1"],
    ["/oauth/authorize?a=\r\n"],
    ["javascript:alert(1)"],
  ])("drops %j", (from) => {
    expect(authorizeReturn(from)).toBeNull();
  });
});

test("authorizeTenant takes only a UUID", () => {
  expect(authorizeTenant(`${WAY}&tenant_id=${TENANT}`)).toBe(TENANT);
  expect(authorizeTenant(WAY)).toBeNull();
  expect(authorizeTenant(`${WAY}&tenant_id=x`)).toBeNull();
});

describe("afterSignIn", () => {
  test("never redirects a server action to authorize itself", () => {
    expect(afterSignIn(WAY)).toBe(
      `/login/continue?from=${encodeURIComponent(WAY)}`,
    );
  });

  test("leaves every other target alone", () => {
    expect(afterSignIn("/risks")).toBe("/risks");
  });
});
