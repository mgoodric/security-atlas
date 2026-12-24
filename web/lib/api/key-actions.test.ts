// #3391: what the API key pages say when a rotate or revoke fails.

import { afterEach, describe, expect, test, vi } from "vitest";

import { revokeAdminCredential, rotateAdminCredential } from "./admin";
import {
  KEY_GONE,
  KEY_WIDER_THAN_CALLER,
  PLATFORM_KEY_ONLY,
  SESSION_ENDED,
  keyActionForbidden,
  keyName,
  shownKeyError,
  successorsById,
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
  test.each([500, 503])("a %i says the server failed", async (status) => {
    answer(json(status, { error: "500 Internal Server Error" }));
    await expect(call("k1")).rejects.toThrow(keyActionFailed(action));
  });

  test.each([502, 504])(
    "a %i does not claim either outcome",
    async (status) => {
      answer(() => new Response("bad gateway", { status }));
      await expect(call("k1")).rejects.toThrow(keyActionUnconfirmed(action));
    },
  );

  test("a 500 the BFF marks unconfirmed does not claim either", async () => {
    answer(json(500, { error: "fetch failed", unconfirmed: true }));
    await expect(call("k1")).rejects.toThrow(keyActionUnconfirmed(action));
  });

  test("a 401 says the session ended", async () => {
    answer(json(401, { error: "invalid_token" }));
    await expect(call("k1")).rejects.toThrow(SESSION_ENDED);
  });

  test.each(["forbidden", "admin credential required"])(
    "a 403 %j is a plain refusal",
    async (error) => {
      answer(json(403, { error }));
      await expect(call("k1")).rejects.toThrow(keyActionForbidden(action));
    },
  );

  test.each([
    [
      "this key is outside what a tenant admin manages: a tenant admin cannot mint an is_admin key",
      PLATFORM_KEY_ONLY,
    ],
    [
      "rotating this key would mint one wider than the calling key: ttl_seconds must end no later than the calling key expires",
      KEY_WIDER_THAN_CALLER,
    ],
  ])("a 403 naming fields is reworded", async (error, shown) => {
    answer(json(403, { error }));
    await expect(call("k1")).rejects.toThrow(shown);
  });

  test("a 400 naming the request's parts is reworded", async () => {
    answer(json(400, { error: "invalid credential id" }));
    await expect(call("k1")).rejects.toThrow(keyActionRefused(action));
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

  test("a refusal that says what to do keeps the platform's words", async () => {
    const error =
      "a personal API key cannot be rotated; revoke it and create another";
    answer(json(403, { error }));
    await expect(call("k1")).rejects.toThrow(error);
  });

  test("a refusal with no words gets plain ones", async () => {
    answer(() => new Response("nope", { status: 409 }));
    await expect(call("k1")).rejects.toThrow(keyActionRefused(action));
  });
});

test("a rotate answer that cannot be read is unconfirmed", async () => {
  answer(() => new Response("<html>", { status: 200 }));
  await expect(rotateKey("k1")).rejects.toThrow(keyActionUnconfirmed("rotate"));
});

test("only a rotate says how to get a secret that was never shown", () => {
  expect(keyActionUnconfirmed("rotate")).toContain("rotate the new key");
  expect(keyActionUnconfirmed("revoke")).not.toContain("secret");
});

test("the reload advice goes once the list was read again", () => {
  const thrown = keyActionUnconfirmed("rotate");
  expect(thrown).toContain("Reload the page to check.");
  expect(shownKeyError("rotate", thrown, false)).toBe(thrown);
  const fresh = shownKeyError("rotate", thrown, true);
  expect(fresh).not.toContain("Reload");
  expect(fresh).toContain("then revoke the key whose secret was lost.");
  expect(shownKeyError("revoke", KEY_GONE, true)).toBe(KEY_GONE);
});

test("a predecessor maps to the listed key that replaced it", () => {
  const m = successorsById([
    { id: "a", last4: "aaaa" },
    { id: "b", last4: "bbbb", rotated_from: "a" },
  ]);
  expect(m.get("a")).toEqual({ id: "b", last4: "bbbb" });
  expect(m.has("b")).toBe(false);
});

test("a key is named by its last 4 and any label", () => {
  expect(keyName({ last4: "one1" })).toBe("one1");
  expect(keyName({ last4: "one1", label: "CI deploy" })).toBe(
    "one1 (CI deploy)",
  );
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
