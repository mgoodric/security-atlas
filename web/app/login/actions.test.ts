// #2062 — the signIn server action is the server-side gate for the
// developer token card. It must refuse a pasted token after first install
// unless ATLAS_WEB_DEV_TOKEN_SIGNIN=true, re-reading install-state on every
// call, and must fail closed when install-state cannot be read.

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

const setCookie = vi.fn();
const deleteCookie = vi.fn();
const cookieValues = new Map<string, string>();

vi.mock("next/headers", () => ({
  cookies: async () => ({
    set: setCookie,
    delete: deleteCookie,
    get: (name: string) =>
      cookieValues.has(name) ? { value: cookieValues.get(name) } : undefined,
  }),
  headers: async () => new Headers(),
}));

class RedirectSignal extends Error {
  constructor(readonly target: string) {
    super(`redirect:${target}`);
  }
}

vi.mock("next/navigation", () => ({
  redirect: (target: string) => {
    throw new RedirectSignal(target);
  },
}));

import { ATLAS_JWT_COOKIE, OIDC_SESSION_COOKIE } from "@/lib/auth";

import {
  acceptInvite,
  resetPassword,
  signIn,
  signInLocal,
  signOut,
} from "./actions";

type FetchCall = { url: string; init?: RequestInit };

function stubFetch(
  installState: Response | Error,
  markStatus: number | Error = 204,
): FetchCall[] {
  const calls: FetchCall[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url, init });
      if (url.endsWith("/v1/install-state")) {
        if (installState instanceof Error) throw installState;
        return installState.clone();
      }
      if (url.endsWith("/v1/install/mark-first-signin")) {
        if (markStatus instanceof Error) throw markStatus;
        return new Response(null, { status: markStatus });
      }
      return new Response(null, { status: 204 });
    }),
  );
  return calls;
}

function form(token: string): FormData {
  const fd = new FormData();
  fd.set("token", token);
  fd.set("from", "/risks");
  return fd;
}

async function redirectOf(p: Promise<void>): Promise<string> {
  try {
    await p;
  } catch (err) {
    if (err instanceof RedirectSignal) return err.target;
    throw err;
  }
  throw new Error("signIn did not redirect");
}

const json = (body: unknown) =>
  new Response(JSON.stringify(body), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });

beforeEach(() => {
  setCookie.mockReset();
  deleteCookie.mockReset();
  cookieValues.clear();
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.unstubAllEnvs();
});

// #3375 — a key the API refuses gets a message, not a dead session.
describe("signIn with a refused token (#3375)", () => {
  const refused = async (token: string, status: number) => {
    stubFetch(json({ first_install: true }), status);
    const target = await redirectOf(signIn(form(token)));
    expect(target.startsWith("/login?error=")).toBe(true);
    expect(setCookie).not.toHaveBeenCalled();
    return new URL(target, "http://web.test").searchParams.get("error");
  };

  test.each([401, 403])("names the way back for an API key (%i)", async (s) => {
    const error = await refused("FAKE_opaque_key", s);
    expect(error).toContain("atlas-cli users reset-password");
    expect(error).toContain("SSO");
    expect(error).toContain("Change, reset or recover a password");
    expect(error).toContain("3.0.0");
  });

  test("names the way back when the token card is off", async () => {
    stubFetch(json({ first_install: false }));
    const target = await redirectOf(signIn(form("FAKE_opaque_key")));
    expect(decodeURIComponent(target)).toContain("users reset-password");
    expect(setCookie).not.toHaveBeenCalled();
  });

  test("calls a refused JWT invalid or expired", async () => {
    expect(await refused("eyJfake.jwt.sig", 401)).toBe(
      "that token is invalid or has expired",
    );
  });

  test.each([
    ["a non-admin JWT", "eyJfake.jwt.sig", 403],
    ["a server error", "FAKE_opaque_key", 503],
    ["a network failure", "FAKE_opaque_key", new Error("down")],
  ])("still signs in on %s", async (_name, token, status) => {
    stubFetch(json({ first_install: true }), status);
    expect(await redirectOf(signIn(form(token)))).toBe("/risks");
    expect(setCookie).toHaveBeenCalledOnce();
  });
});

describe("signIn gate (#2062)", () => {
  test("refuses after first install with the flag off; sets no cookie", async () => {
    stubFetch(json({ first_install: false }));
    const target = await redirectOf(signIn(form("eyJfake.jwt.sig")));
    expect(target.startsWith("/login?error=")).toBe(true);
    expect(decodeURIComponent(target)).toContain(
      "token sign-in is not enabled",
    );
    expect(setCookie).not.toHaveBeenCalled();
  });

  test("fails closed when install-state cannot be read", async () => {
    stubFetch(new Error("connection refused"));
    const target = await redirectOf(signIn(form("tok")));
    expect(target.startsWith("/login?error=")).toBe(true);
    expect(setCookie).not.toHaveBeenCalled();
  });

  test("fails closed on a non-2xx install-state", async () => {
    stubFetch(new Response("", { status: 503 }));
    const target = await redirectOf(signIn(form("tok")));
    expect(target.startsWith("/login?error=")).toBe(true);
    expect(setCookie).not.toHaveBeenCalled();
  });

  test("allows a token the API takes during first install", async () => {
    const calls = stubFetch(json({ first_install: true }));
    const target = await redirectOf(signIn(form("tok")));
    expect(target).toBe("/risks");
    expect(setCookie).toHaveBeenCalledOnce();
    // install-state is read fresh, never from a cache.
    const read = calls.find((c) => c.url.endsWith("/v1/install-state"));
    expect(read?.init?.cache).toBe("no-store");
  });

  test("allows any time with ATLAS_WEB_DEV_TOKEN_SIGNIN=true", async () => {
    vi.stubEnv("ATLAS_WEB_DEV_TOKEN_SIGNIN", "true");
    stubFetch(json({ first_install: false }));
    const target = await redirectOf(signIn(form("tok")));
    expect(target).toBe("/risks");
    expect(setCookie).toHaveBeenCalledOnce();
  });

  test("re-checks on every call, not once per process", async () => {
    stubFetch(json({ first_install: true }));
    expect(await redirectOf(signIn(form("tok")))).toBe("/risks");
    stubFetch(json({ first_install: false }));
    expect(
      (await redirectOf(signIn(form("tok")))).startsWith("/login?error="),
    ).toBe(true);
  });
});

describe("signOut revokes the session (#2618)", () => {
  function stubRevoke(result: Response | Error): FetchCall[] {
    const calls: FetchCall[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string, init?: RequestInit) => {
        calls.push({ url, init });
        if (result instanceof Error) throw result;
        return result.clone();
      }),
    );
    return calls;
  }

  test("revokes the cookie's token as its own bearer, then signs out", async () => {
    cookieValues.set(ATLAS_JWT_COOKIE, "session-jwt");
    const calls = stubRevoke(new Response(null, { status: 200 }));
    expect(await redirectOf(signOut())).toBe("/login");
    expect(calls).toHaveLength(1);
    expect(calls[0].url.endsWith("/oauth/revoke")).toBe(true);
    expect(calls[0].init?.method).toBe("POST");
    const h = calls[0].init?.headers as Record<string, string>;
    expect(h.Authorization).toBe("Bearer session-jwt");
    expect(h["Content-Type"]).toBe("application/x-www-form-urlencoded");
    expect(new URLSearchParams(String(calls[0].init?.body)).get("token")).toBe(
      "session-jwt",
    );
    expect(deleteCookie).toHaveBeenCalledWith(ATLAS_JWT_COOKIE);
  });

  // #3335: an SSO sign-in also holds atlas's session cookie.
  test("ends the SSO session, naming the tenant that holds it", async () => {
    const claims = {
      "atlas:current_tenant_id": "switched-to",
      "atlas:available_tenants": ["switched-to", "home"],
    };
    const jwt = `x.${Buffer.from(JSON.stringify(claims)).toString(
      "base64url",
    )}.y`;
    cookieValues.set(ATLAS_JWT_COOKIE, jwt);
    cookieValues.set(OIDC_SESSION_COOKIE, "sso-session");
    const calls: FetchCall[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string, init?: RequestInit) => {
        calls.push({ url, init });
        const tenant = new Headers(init?.headers).get("X-Tenant-Id");
        return new Response(null, {
          status: tenant === "switched-to" ? 404 : 204,
        });
      }),
    );
    expect(await redirectOf(signOut())).toBe("/login");
    const logouts = calls.filter((c) => c.url.endsWith("/auth/logout"));
    expect(
      logouts.map((c) => new Headers(c.init?.headers).get("X-Tenant-Id")),
    ).toEqual(["switched-to", "home"]);
    expect(new Headers(logouts[1].init?.headers).get("Cookie")).toBe(
      `${OIDC_SESSION_COOKIE}=sso-session`,
    );
    expect(deleteCookie).toHaveBeenCalledWith(OIDC_SESSION_COOKIE);
    expect(deleteCookie).toHaveBeenCalledWith(ATLAS_JWT_COOKIE);
  });

  test("still signs out when the revoke fails", async () => {
    const quiet = vi.spyOn(console, "error").mockImplementation(() => {});
    cookieValues.set(ATLAS_JWT_COOKIE, "session-jwt");
    stubRevoke(new Error("connection refused"));
    expect(await redirectOf(signOut())).toBe("/login");
    expect(deleteCookie).toHaveBeenCalledWith(ATLAS_JWT_COOKIE);

    stubRevoke(new Response("{}", { status: 500 }));
    expect(await redirectOf(signOut())).toBe("/login");
    expect(deleteCookie).toHaveBeenCalledTimes(2);
    expect(quiet).toHaveBeenCalled();
    quiet.mockRestore();
  });

  test("a hung revoke times out and still signs out", async () => {
    const quiet = vi.spyOn(console, "error").mockImplementation(() => {});
    cookieValues.set(ATLAS_JWT_COOKIE, "session-jwt");
    let signal: AbortSignal | undefined;
    vi.stubGlobal(
      "fetch",
      vi.fn(
        (_url: string, init?: RequestInit) =>
          new Promise<Response>((_resolve, reject) => {
            signal = init?.signal ?? undefined;
            signal?.addEventListener("abort", () => reject(signal?.reason));
          }),
      ),
    );
    vi.useFakeTimers();
    try {
      const out = redirectOf(signOut());
      await vi.advanceTimersByTimeAsync(3000);
      expect(await out).toBe("/login");
    } finally {
      vi.useRealTimers();
    }
    expect(signal?.aborted).toBe(true);
    expect(deleteCookie).toHaveBeenCalledWith(ATLAS_JWT_COOKIE);
    quiet.mockRestore();
  });

  test("calls nothing when there is no session cookie", async () => {
    const calls = stubRevoke(new Response(null, { status: 200 }));
    expect(await redirectOf(signOut())).toBe("/login");
    expect(calls).toHaveLength(0);
    expect(deleteCookie).toHaveBeenCalledWith(ATLAS_JWT_COOKIE);
  });
});

// #3225 — accepting an invite signs the person in with the platform's token.
describe("acceptInvite", () => {
  afterEach(() => vi.unstubAllGlobals());

  const form = (password: string, confirm = password) => {
    const fd = new FormData();
    fd.set("token", "tenant.secret");
    fd.set("password", password);
    fd.set("confirm", confirm);
    return fd;
  };

  test("a mismatched confirmation never reaches the platform", async () => {
    const fetchSpy = vi.fn();
    vi.stubGlobal("fetch", fetchSpy);
    await expect(
      acceptInvite({ error: "" }, form("a-long-password", "another-one")),
    ).resolves.toEqual({ error: "the passwords do not match" });
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  test("a refusal comes back as state with the platform's words", async () => {
    vi.stubGlobal("fetch", async () =>
      Response.json(
        { error: "this invite link is not valid" },
        { status: 400 },
      ),
    );
    await expect(
      acceptInvite({ error: "" }, form("a-long-password")),
    ).resolves.toEqual({ error: "this invite link is not valid" });
  });

  test("a 5xx body is not shown", async () => {
    vi.stubGlobal("fetch", async () =>
      Response.json({ error: "pq: secret detail" }, { status: 500 }),
    );
    await expect(
      acceptInvite({ error: "" }, form("a-long-password")),
    ).resolves.toEqual({ error: "could not accept the invite" });
  });

  test("success posts the token in the body, sets the cookie, redirects", async () => {
    setCookie.mockClear();
    const calls: { url: string; init?: RequestInit }[] = [];
    vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
      calls.push({ url, init });
      return Response.json({ token: "jwt-3225" });
    });
    await expect(
      acceptInvite({ error: "" }, form("a-long-password")),
    ).rejects.toThrow("redirect:/dashboard");
    expect(calls[0].url).toMatch(/\/auth\/local\/invite$/);
    expect(calls[0].url).not.toContain("secret");
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      token: "tenant.secret",
      password: "a-long-password",
    });
    expect(setCookie).toHaveBeenCalledWith(
      ATLAS_JWT_COOKIE,
      "jwt-3225",
      expect.objectContaining({ httpOnly: true }),
    );
  });
});

// #3226 — a reset link sets the password and signs nobody in.
describe("resetPassword", () => {
  afterEach(() => vi.unstubAllGlobals());

  const form = (password: string, confirm = password) => {
    const fd = new FormData();
    fd.set("token", "tenant.secret");
    fd.set("password", password);
    fd.set("confirm", confirm);
    return fd;
  };
  const prev = { error: "", done: false };

  test("a mismatched confirmation never reaches the platform", async () => {
    const spy = vi.fn();
    vi.stubGlobal("fetch", spy);
    await expect(
      resetPassword(prev, form("a-long-password", "another-one")),
    ).resolves.toEqual({ error: "the passwords do not match", done: false });
    expect(spy).not.toHaveBeenCalled();
  });

  test("success reports done and sets no session cookie", async () => {
    setCookie.mockClear();
    vi.stubGlobal("fetch", async () => new Response(null, { status: 204 }));
    await expect(resetPassword(prev, form("a-long-password"))).resolves.toEqual(
      { error: "", done: true },
    );
    expect(setCookie).not.toHaveBeenCalled();
  });

  test("a refusal comes back with the platform's words", async () => {
    vi.stubGlobal("fetch", async () =>
      Response.json({ error: "this reset link is not valid" }, { status: 400 }),
    );
    await expect(resetPassword(prev, form("a-long-password"))).resolves.toEqual(
      { error: "this reset link is not valid", done: false },
    );
  });
});

test("a pasted-token sign-in drops any atlas session cookie (#3519)", async () => {
  stubFetch(json({ first_install: true }));
  await redirectOf(signIn(form(`eyJ${crypto.randomUUID()}`)));
  expect(deleteCookie).toHaveBeenCalledWith(OIDC_SESSION_COOKIE);
});

// #3519 — a password sign-in gives the browser the session cookie
// /oauth/authorize reads, and never redirects the action to authorize itself.
describe("signInLocal with a way back to authorize (#3519)", () => {
  const way = "/oauth/authorize?client_id=c&state=s";
  const expiry = new Date(Date.now() + 60_000);
  expiry.setMilliseconds(0);
  const value = crypto.randomUUID();

  const signInWith = async (
    from: string,
    setCookieHeader: string | null,
    tenant?: string,
  ) => {
    const headers = new Headers({ "Content-Type": "application/json" });
    if (setCookieHeader) headers.append("Set-Cookie", setCookieHeader);
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response('{"token":"t"}', { headers })),
    );
    const fd = new FormData();
    fd.set("email", "person@example.invalid");
    fd.set("password", crypto.randomUUID());
    fd.set("from", from);
    if (tenant !== undefined) fd.set("tenant_id", tenant);
    return redirectOf(signInLocal(fd));
  };

  const upstream = `${OIDC_SESSION_COOKIE}=${value}; Path=/; Expires=${expiry.toUTCString()}; HttpOnly`;

  test("relays the session cookie and goes through /login/continue", async () => {
    expect(await signInWith(way, upstream)).toBe(
      `/login/continue?from=${encodeURIComponent(way)}`,
    );
    expect(setCookie).toHaveBeenCalledWith(
      OIDC_SESSION_COOKIE,
      value,
      expect.objectContaining({
        httpOnly: true,
        sameSite: "lax",
        path: "/",
        expires: expiry,
      }),
    );
  });

  const a = "00000000-0000-0000-0000-00000000000a";
  const b = "00000000-0000-0000-0000-00000000000b";

  test.each([
    ["another organisation", b, `${way}&tenant_id=${b}`],
    ["a cleared field", "", way],
    // #3524: authorize would refuse it after sign-in.
    ["no organisation when the text is not a UUID", "acme", way],
  ])("takes the way back to %s", async (_name, sent, back) => {
    expect(await signInWith(`${way}&tenant_id=${a}`, upstream, sent)).toBe(
      `/login/continue?from=${encodeURIComponent(back)}`,
    );
  });

  test("redirects straight to any other target", async () => {
    expect(await signInWith("/risks", upstream)).toBe("/risks");
  });

  test("drops an earlier session cookie when the sign-in sets none", async () => {
    await signInWith("/risks", null);
    expect(deleteCookie).toHaveBeenCalledWith(OIDC_SESSION_COOKIE);
  });
});
