// #3519 — only this install's own authorize request is treated as a way back.

import { describe, expect, test } from "vitest";

import {
  afterSignIn,
  authorizeReturn,
  authorizeTenant,
  inTenant,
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
    // ?from= given twice.
    [[WAY, WAY]],
  ])("drops %j", (from) => {
    expect(authorizeReturn(from)).toBeNull();
  });
});

test("authorizeTenant takes only a UUID", () => {
  expect(authorizeTenant(`${WAY}&tenant_id=${TENANT}`)).toBe(TENANT);
  expect(authorizeTenant(WAY)).toBeNull();
  expect(authorizeTenant(`${WAY}&tenant_id=x`)).toBeNull();
});

describe("inTenant", () => {
  const named = `${WAY}&tenant_id=${TENANT}`;
  const other = "00000000-0000-0000-0000-2755a0009999";

  test("replaces the organisation with the one sent", () => {
    expect(inTenant(named, other)).toBe(`${WAY}&tenant_id=${other}`);
  });

  test("removes it when the field was cleared", () => {
    expect(inTenant(named, "")).toBe(WAY);
  });

  // #3524: authorize refuses these after sign-in.
  test.each(["acme", "00000000-0000-0000-0000-000000000000"])(
    "drops %s, sent or already there",
    (bad) => {
      expect(inTenant(named, bad)).toBe(WAY);
      expect(inTenant(WAY, bad)).toBe(WAY);
      expect(inTenant(`${WAY}&tenant_id=${bad}`, null)).toBe(WAY);
      expect(inTenant(`${WAY}&tenant_id=${bad}`, other)).toBe(
        `${WAY}&tenant_id=${other}`,
      );
    },
  );

  // atlas reads these as the same ID, so they are not dropped.
  test.each([
    "000000000000000000002755a0009999",
    `{${other}}`,
    `urn:uuid:${other}`,
  ])("keeps %s", (form) => {
    expect(inTenant(WAY, form)).toBe(
      `${WAY}&${new URLSearchParams({ tenant_id: form })}`,
    );
  });

  test("leaves the target alone otherwise", () => {
    expect(inTenant(named, TENANT)).toBe(named);
    expect(inTenant(named, null)).toBe(named);
    expect(inTenant("/risks", other)).toBe("/risks");
  });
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
