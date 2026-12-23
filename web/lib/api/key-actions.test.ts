// #3391: what the API key pages say when a rotate or revoke fails.

import { afterEach, describe, expect, test, vi } from "vitest";

import { revokeAdminCredential, rotateAdminCredential } from "./admin";
import {
  KEY_GONE,
  keyActionFailed,
  keyActionRefused,
  keyActionUnconfirmed,
  revokeKey,
  rotateKey,
} from "./key-actions";

function answer(res: () => Response) {
  return vi.spyOn(globalThis, "fetch").mockImplementation(async () => res());
}

function json(status: number, body: unknown): () => Response {
  return () =>
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    });
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe.each([
  ["rotate", rotateKey],
  ["revoke", revokeKey],
] as const)("%s failures (#3391)", (action, call) => {
  test.each([500, 502, 503])("a %i says the server failed", async (status) => {
    answer(json(status, { error: "500 Internal Server Error" }));
    await expect(call("k1")).rejects.toThrow(keyActionFailed(action));
  });

  test("a dropped connection does not claim either outcome", async () => {
    vi.spyOn(globalThis, "fetch").mockRejectedValue(
      new TypeError("Failed to fetch"),
    );
    await expect(call("k1")).rejects.toThrow(keyActionUnconfirmed(action));
  });

  test("a 404 says no more than that the key is unavailable", async () => {
    answer(json(404, { error: "unknown credential id" }));
    await expect(call("k1")).rejects.toThrow(KEY_GONE);
  });

  test("a refusal keeps the platform's words", async () => {
    answer(json(403, { error: "admin credential required" }));
    await expect(call("k1")).rejects.toThrow("admin credential required");
  });

  test("a refusal with no words gets plain ones", async () => {
    answer(() => new Response("nope", { status: 403 }));
    await expect(call("k1")).rejects.toThrow(keyActionRefused(action));
  });
});

test("a rotate answer that cannot be read is unconfirmed", async () => {
  answer(() => new Response("<html>", { status: 200 }));
  await expect(rotateKey("k1")).rejects.toThrow(keyActionUnconfirmed("rotate"));
});

test("a revoke 204 succeeds", async () => {
  const spy = answer(() => new Response(null, { status: 204 }));
  await expect(revokeKey("k1")).resolves.toBeUndefined();
  expect(spy).toHaveBeenCalledWith("/api/admin/credentials/k1/revoke", {
    method: "POST",
  });
});

test.each([
  ["rotate", rotateAdminCredential],
  ["revoke", revokeAdminCredential],
] as const)(
  "the BFF's %s call never hands on a status line for a wordless 4xx",
  async (action, call) => {
    answer(() => new Response("", { status: 403, statusText: "Forbidden" }));
    await expect(call("b", "k1")).rejects.toThrow(keyActionRefused(action));
  },
);
