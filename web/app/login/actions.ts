"use server";

import { cookies, headers } from "next/headers";
import { redirect } from "next/navigation";

import { upstreamErrorMessage } from "@/lib/api/_shared";
import { apiBaseURL } from "@/lib/api/base";
import { ATLAS_JWT_COOKIE, OIDC_SESSION_COOKIE } from "@/lib/auth";
import { afterSignIn, inTenant } from "@/lib/auth/authorize-return";
import {
  devTokenFlagEnabled,
  devTokenSignInAllowed,
} from "@/lib/auth/dev-token-signin";
import { localLoginBody } from "@/lib/auth/login-tenant";
import { fetchInstallState } from "@/lib/auth/login.server";
import { forwardedForHeaders } from "@/lib/client-ip";
import { safeRedirectTarget } from "@/lib/safe-redirect";
import { shouldUseSecureCookie } from "@/lib/secure-cookie";

const REFUSED_JWT = "that token is invalid or has expired";
const REFUSED_KEY =
  "That key cannot sign in to the web app. Sign in with a local account's " +
  "email and password, or with SSO. Locked out of a local account? Use " +
  "`atlas-cli users reset-password` (from release 3.0.0), as described " +
  'under "Change, reset or recover a password" in the install guide.';

// signIn stores the supplied bearer token in an httpOnly cookie. Dev-mode
// auth: the human pastes an atlas JWT. With the issuer set the API accepts
// only JWTs, so an API key (from `atlas-cli credentials issue`, the
// bootstrap token, or a --reset-bootstrap recovery key) is refused here
// (#3375).
//
// Slice 073 — server-side POST the bearer to
// /v1/install/mark-first-signin so the platform flips the
// first_signin_at marker AND atomically deletes the bootstrap-token
// file (load-bearing P0-A1 safety property). A network or server failure
// does NOT block sign-in. The handler is idempotent platform-side, so
// subsequent sign-ins are no-ops. #3375: a 401 means the API will not take
// the bearer at all, so no cookie is set and /login says why.
//
// Slice 086 — every redirect target sourced from the `from` form field
// flows through `safeRedirectTarget` (web/lib/safe-redirect.ts) before
// reaching `redirect()`. Defends against the HIGH open-redirect finding
// in the 2026-Q2 security audit. Two call sites below:
//
//   1. Empty-token error branch — `target` is re-encoded into the
//      `?from=` query param of the error redirect. The error redirect
//      lands back on `/login`, which re-fires `signIn` with the same
//      `from`; validating here prevents the error path from carrying a
//      poisoned target forward into a second-order attack.
//   2. Happy-path redirect — the post-sign-in destination.
//
// Both call sites fall back to `/dashboard` on any non-safe target.
//
// #2062 — the action is the server-side gate for the developer token card:
// it re-checks devTokenSignInAllowed on every call (install-state is read
// fresh, never cached), so hiding the card is not the only defence. An
// unreadable install-state refuses unless ATLAS_WEB_DEV_TOKEN_SIGNIN=true.
export async function signIn(formData: FormData): Promise<void> {
  const token = String(formData.get("token") ?? "").trim();
  const target = safeRedirectTarget(
    String(formData.get("from") ?? "/dashboard"),
  );

  const flagEnabled = devTokenFlagEnabled(process.env);
  if (
    !devTokenSignInAllowed(
      flagEnabled,
      flagEnabled ? null : await fetchInstallState(),
    )
  ) {
    redirect(
      `/login?error=${encodeURIComponent(
        token && !token.startsWith("eyJ")
          ? REFUSED_KEY
          : "token sign-in is not enabled",
      )}` + `&from=${encodeURIComponent(target)}`,
    );
  }

  if (!token) {
    redirect(
      `/login?error=${encodeURIComponent("token is required")}` +
        `&from=${encodeURIComponent(target)}`,
    );
  }

  // Slice 073 — mark-first-signin. Direct upstream call (the bearer is in
  // scope here); the dedicated BFF route exists for client-side fallback
  // paths and tests. A network failure is swallowed (P0-A5).
  let status: number | undefined;
  try {
    const res = await fetch(`${apiBaseURL()}/v1/install/mark-first-signin`, {
      method: "POST",
      headers: { Authorization: `Bearer ${token}` },
    });
    status = res.status;
  } catch {
    // Intentionally swallowed — P0-A5: existing sign-in flow preserved.
  }

  // #3375 — an opaque key never passes /v1: 401, or 403 for a policy-sync
  // key. A JWT can get 403 here just for not being an admin, so it stays.
  const isJWT = token.startsWith("eyJ");
  if (status === 401 || (status === 403 && !isJWT)) {
    redirect(
      `/login?error=${encodeURIComponent(isJWT ? REFUSED_JWT : REFUSED_KEY)}` +
        `&from=${encodeURIComponent(target)}`,
    );
  }

  const jar = await cookies();
  // Slice 146 — pick `secure` based on the actual transport (per-request,
  // via X-Forwarded-Proto / Forwarded) rather than a blunt build-time
  // NODE_ENV check. The old check broke every self-hosted operator that
  // serves the production-build standalone over plain HTTP: Secure cookies
  // were emitted but the browser refused to round-trip them, the BFF saw
  // no cookie, web/proxy.ts redirected /api/dashboard/** to /login, and
  // panels rendered "Unexpected token '<'". See web/lib/secure-cookie.ts +
  // docs/runbooks/bff-cookie-forwarding.md.
  const reqHeaders = await headers();
  jar.set(ATLAS_JWT_COOKIE, token, {
    httpOnly: true,
    sameSite: "lax",
    secure: shouldUseSecureCookie(reqHeaders),
    path: "/",
    // 8 hours — short-lived, matching the typical CI bearer's TTL.
    maxAge: 60 * 60 * 8,
  });
  // #3519: a pasted token is a new sign-in with no atlas session of its own.
  jar.delete(OIDC_SESSION_COOKIE);

  redirect(afterSignIn(target));
}

// signOut ends the session server-side as well as in the browser (#2618).
// Deleting the cookie alone left a copied session JWT valid until it
// expired; revoking it first puts its jti on the slice-190 denylist, which
// the request middleware checks on every call. The revoke is the RFC 7009
// self-revocation path: the token revokes itself, presented as its own
// bearer. It is best effort: a failure is logged and the cookie is still
// deleted and the redirect still happens, so signing out never strands
// the user. See docs/audit-log/2618-signout-revocation-decisions.md.
export async function signOut(): Promise<void> {
  const jar = await cookies();
  const token = jar.get(ATLAS_JWT_COOKIE)?.value;
  if (token) await revokeSession(token, await headers());
  // #3335, #3519: an SSO, password or invite sign-in also leaves atlas's own
  // session cookie, which outlives the token by days.
  const atlasSession = jar.get(OIDC_SESSION_COOKIE)?.value;
  if (atlasSession) {
    await endAtlasSession(atlasSession, token, await headers());
    jar.delete(OIDC_SESSION_COOKIE);
  }
  jar.delete(ATLAS_JWT_COOKIE);
  redirect("/login");
}

const REVOKE_TIMEOUT_MS = 3000;

async function revokeSession(token: string, reqHeaders: Headers) {
  try {
    const res = await fetch(`${apiBaseURL()}/oauth/revoke`, {
      method: "POST",
      headers: {
        Authorization: `Bearer ${token}`,
        "Content-Type": "application/x-www-form-urlencoded",
        // The revoke endpoint throttles per client IP (#2041); name the
        // user's, not the web container's.
        ...forwardedForHeaders(reqHeaders),
      },
      body: new URLSearchParams({ token }).toString(),
      cache: "no-store",
      // A hung API must not hold sign-out open; past this the cookie is
      // deleted anyway.
      signal: AbortSignal.timeout(REVOKE_TIMEOUT_MS),
    });
    if (!res.ok) {
      console.error(`signOut: session revoke answered ${res.status}`);
    }
  } catch (err) {
    console.error("signOut: session revoke failed", err);
  }
}

// endAtlasSession ends the server-side session behind the atlas_session cookie
// (POST /auth/logout). That needs the session's home tenant, which is one of
// the token's tenants: the current one first, then the others after a tenant
// switch. With no readable token a single-tenant install still resolves it.
// Best effort, like the revoke.
async function endAtlasSession(
  session: string,
  token: string | undefined,
  reqHeaders: Headers,
) {
  for (const tenantID of tokenTenants(token)) {
    try {
      const res = await fetch(`${apiBaseURL()}/auth/logout`, {
        method: "POST",
        headers: {
          Cookie: `${OIDC_SESSION_COOKIE}=${session}`,
          ...(tenantID ? { "X-Tenant-Id": tenantID } : {}),
          ...forwardedForHeaders(reqHeaders),
        },
        cache: "no-store",
        signal: AbortSignal.timeout(REVOKE_TIMEOUT_MS),
      });
      if (res.ok) return;
      // 404: that tenant does not hold the session.
      if (res.status !== 404) {
        console.error(`signOut: session logout answered ${res.status}`);
        return;
      }
    } catch (err) {
      console.error("signOut: session logout failed", err);
      return;
    }
  }
  console.error("signOut: no tenant of this token holds the session");
}

// tokenTenants reads the tenant claims without verifying the token: they only
// say which tenant to name, and atlas decides what the cookie may end.
function tokenTenants(token: string | undefined): string[] {
  try {
    const claims = JSON.parse(
      Buffer.from(token!.split(".")[1], "base64url").toString("utf8"),
    ) as Record<string, unknown>;
    const all = [
      claims["atlas:current_tenant_id"],
      ...[claims["atlas:available_tenants"]].flat(),
    ].filter((t): t is string => typeof t === "string" && t !== "");
    return all.length > 0 ? [...new Set(all)] : [""];
  } catch {
    return [""];
  }
}

// signInLocal — slice 209. POSTs (tenant_id, email, password) to
// /auth/local/login and stores the response token in ATLAS_JWT_COOKIE —
// the same cookie the OAuth callback finalize endpoint writes (slice 189).
// 401 redirects with "invalid credentials" (no oracle — same message
// regardless of email-exists vs password-mismatched).
export async function signInLocal(formData: FormData): Promise<void> {
  const tenantID = String(formData.get("tenant_id") ?? "").trim();
  const email = String(formData.get("email") ?? "").trim();
  const password = String(formData.get("password") ?? "");
  // #3519: the way back goes to the organisation the form names.
  const target = inTenant(
    safeRedirectTarget(String(formData.get("from") ?? "/dashboard")),
    formData.has("tenant_id") ? tenantID : null,
  );

  // #1756 — tenant_id may be empty: on a single-tenant install the
  // server resolves the only tenant, and on a multi-tenant one it
  // answers 400, surfaced below as a tenant error.
  if (!email || !password) {
    redirect(
      `/login?error=${encodeURIComponent("email and password are required")}` +
        `&from=${encodeURIComponent(target)}`,
    );
  }

  // #2040 — forward the browser's IP, derived from this server's own
  // trusted chain (lib/client-ip.ts), so the API's per-IP login bucket
  // is per browser rather than one bucket for the whole BFF.
  const reqHeaders = await headers();
  let response: Response;
  try {
    response = await fetch(`${apiBaseURL()}/auth/local/login`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        ...forwardedForHeaders(reqHeaders),
      },
      body: JSON.stringify(localLoginBody(tenantID, email, password)),
    });
  } catch {
    // Network error reaching the backend — surface as a non-credential
    // error so the operator knows it's infrastructure, not credentials.
    redirect(
      `/login?error=${encodeURIComponent("sign-in service unavailable")}` +
        `&from=${encodeURIComponent(target)}`,
    );
  }

  if (response.status === 401) {
    // No oracle — same message regardless of email-exists vs. wrong-password.
    redirect(
      `/login?error=${encodeURIComponent("invalid credentials")}` +
        `&from=${encodeURIComponent(target)}`,
    );
  }
  if (response.status === 400) {
    // Missing or malformed tenant_id on a multi-tenant install (#1756).
    redirect(
      `/login?error=${encodeURIComponent("enter a valid tenant ID")}` +
        `&from=${encodeURIComponent(target)}`,
    );
  }
  if (!response.ok) {
    redirect(
      `/login?error=${encodeURIComponent("sign-in failed")}` +
        `&from=${encodeURIComponent(target)}`,
    );
  }

  type LocalLoginResponse = {
    user_id: string;
    tenant_id: string;
    display: string;
    token?: string;
  };
  const body: LocalLoginResponse = await response.json();
  if (!body.token) {
    // Backend didn't include a token — atlas was started without the
    // OAuth signer wired. Log the specific cause server-side; surface a
    // generic message to the operator.
    console.warn(
      "signInLocal: backend response missing token; ATLAS_ISSUER_URL likely unset",
    );
    redirect(
      `/login?error=${encodeURIComponent(
        "sign-in is not configured on this server",
      )}` + `&from=${encodeURIComponent(target)}`,
    );
  }

  await setLocalSessionCookies(response, body.token, reqHeaders);

  redirect(afterSignIn(target));
}

// setLocalSessionCookies stores what the platform returned for a local sign-in
// (password login, or an accepted invite): the atlas JWT, and the session
// cookie /oauth/authorize reads (#3519), which the platform set on this
// server's request and the browser would otherwise never get. 1 hour matches
// AccessTokenLifetime (oauthapi.AccessTokenLifetime) and the JWT exp the
// backend minted; the platform's JWT validator is the source of truth.
async function setLocalSessionCookies(
  response: Response,
  token: string,
  reqHeaders: Headers,
) {
  const jar = await cookies();
  const session = sessionCookie(response);
  if (session) {
    jar.set(OIDC_SESSION_COOKIE, session.value, {
      httpOnly: true,
      sameSite: "lax",
      secure: shouldUseSecureCookie(reqHeaders),
      path: "/",
      expires: session.expires,
    });
  } else {
    jar.delete(OIDC_SESSION_COOKIE);
  }
  jar.set(ATLAS_JWT_COOKIE, token, {
    httpOnly: true,
    sameSite: "lax",
    secure: shouldUseSecureCookie(reqHeaders),
    path: "/",
    maxAge: 60 * 60,
  });
}

// sessionCookie reads the platform's session cookie off a sign-in response.
function sessionCookie(response: Response) {
  for (const header of response.headers.getSetCookie()) {
    const [pair, ...attributes] = header.split(";").map((part) => part.trim());
    const [name, ...rest] = pair.split("=");
    const value = rest.join("=");
    if (name !== OIDC_SESSION_COOKIE || !value) continue;
    const expiry = attributes.find((a) =>
      a.toLowerCase().startsWith("expires="),
    );
    const at = expiry ? new Date(expiry.slice("expires=".length)) : undefined;
    return {
      value,
      expires: at && !Number.isNaN(at.getTime()) ? at : undefined,
    };
  }
  return null;
}

// acceptInvite (#3225) sends the link's token and the chosen password to the
// platform and signs the new user in. A refusal comes back as state, not a
// redirect: the token lives in the page's URL fragment, and a redirect would
// drop it, stranding someone whose first password was too short.
export async function acceptInvite(
  _prev: { error: string },
  formData: FormData,
): Promise<{ error: string }> {
  const token = String(formData.get("token") ?? "");
  const password = String(formData.get("password") ?? "");
  if (password !== String(formData.get("confirm") ?? "")) {
    return { error: "the passwords do not match" };
  }

  const reqHeaders = await headers();
  let response: Response;
  try {
    response = await fetch(`${apiBaseURL()}/auth/local/invite`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        // The API rate-limits link attempts per client IP.
        ...forwardedForHeaders(reqHeaders),
      },
      body: JSON.stringify({ token, password }),
      cache: "no-store",
    });
  } catch {
    return { error: "sign-in service unavailable" };
  }
  if (!response.ok) {
    return {
      error: await upstreamErrorMessage(
        response,
        "could not accept the invite",
      ),
    };
  }

  const body = (await response.json()) as { token?: string };
  if (!body.token) {
    // No authorization server wired: the account exists, the session does not.
    redirect(
      `/login?error=${encodeURIComponent("your account is ready; sign in")}`,
    );
  }
  await setLocalSessionCookies(response, body.token, reqHeaders);
  redirect("/dashboard");
}

// resetPassword (#3226) sends a reset link's token and the new password to the
// platform. It signs nobody in: the reset ends every session, and the person
// signs in with the password they just chose. Refusals come back as state for
// the same reason as acceptInvite's.
export async function resetPassword(
  _prev: { error: string; done: boolean },
  formData: FormData,
): Promise<{ error: string; done: boolean }> {
  const token = String(formData.get("token") ?? "");
  const password = String(formData.get("password") ?? "");
  if (password !== String(formData.get("confirm") ?? "")) {
    return { error: "the passwords do not match", done: false };
  }

  const reqHeaders = await headers();
  let response: Response;
  try {
    response = await fetch(`${apiBaseURL()}/auth/local/reset`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        // The API rate-limits link attempts per client IP.
        ...forwardedForHeaders(reqHeaders),
      },
      body: JSON.stringify({ token, password }),
      cache: "no-store",
    });
  } catch {
    return { error: "password service unavailable", done: false };
  }
  if (!response.ok) {
    return {
      error: await upstreamErrorMessage(response, "could not set the password"),
      done: false,
    };
  }
  return { error: "", done: true };
}
