import { NextResponse, type NextRequest } from "next/server";

import { ATLAS_JWT_COOKIE } from "@/lib/auth";

// Redirect unauthenticated page requests to /login; `/api/*` answers 401
// instead (#3302): a redirect there is followed to a 200 HTML page that a
// fetch or a download takes for the answer. The login page itself is
// excluded so the user can land there to enter a token. Next.js 16
// renamed this convention from `middleware` to `proxy`.
//
// Slice 092: /api/version is the public version-metadata BFF route
// (web/app/api/version/route.ts — comment there documents the
// intentional-public contract). The proxy used to redirect it to
// /login, so the deployed UI's version-footer showed `v(none)`. The
// match below is exact-equality, NOT a prefix or regex, because P0-A1
// of slice 092 forbids broadening exemptions: a `startsWith("/api/v")`
// would silently expose `/api/vendors`, `/api/audit/period`, etc. The
// equality form fails closed if a sub-route is ever added.
//
// Slice 123: /api/install-state is added to the public-route exemption
// set. It is the BFF counterpart of the platform's intentionally-public
// `/v1/install-state` endpoint (consumed by the unauthenticated login
// page to decide whether to render the first-install guidance card).
// Exact-equality match per the P0-A1 discipline above.
//
// Slice 206: /v1/* and /metrics are exempt from the redirect-to-login
// gate (#3224: /metrics only when WEB_FORWARD_METRICS is "true"). The Next.js host proxies direct curl-style traffic to the Go
// platform (the deployed self-host setup terminates HTTP on the Next.js
// process and reverse-proxies /v1/* to the atlas backend). Without this
// exemption, an unauthenticated curl to /v1/me would 307 to /login
// (the matcher catches everything except _next/*), masking the
// backend's real 401 response. P0-A2 contract: the exemption ONLY
// removes the Next.js-layer redirect — the backend's slice-190 jwtmw
// middleware still enforces auth on every /v1/* request and returns
// 401 on missing/invalid JWT. Verified via:
//
//   curl -i http://<host>:<port>/v1/me
//   # → HTTP/1.1 401 Unauthorized
//   # → WWW-Authenticate: Bearer realm="atlas", error="invalid_token"
//   # → {"error":"invalid_token"}
//
// /metrics is the slice-121 OTel runtime metrics endpoint. It asks for no
// sign-in, so without the setting it gets the redirect like any page.
//
// Slice 123: PUBLIC_STATIC_FILES is the explicit allow-list of static
// assets that live under web/public/ at the URL root and are referenced
// from the unauthenticated login page (favicon set + PWA icons + OG /
// Twitter unfurl cards + the two-theme logo SVG variants). Before this
// slice the proxy redirected requests for these assets to /login when
// no session cookie was present, so:
//   * page.request.get("/og-image.png") returned a 307 → 200 text/html
//     (the login page), breaking the slice-075 logo-render spec's
//     `expect(...).toBe("image/png")` assertion.
//   * Real OG scrapers fetching /og-image.png from a logged-out origin
//     would have received the login page HTML, breaking unfurls.
// The list is intentionally short + literal — broadening it via a
// regex (e.g. `\.(png|svg|ico)$`) would expose any future tenant-
// scoped asset under /something.png. New static assets that need to
// be public from the login page are added here explicitly.
const PUBLIC_STATIC_FILES = new Set<string>([
  "/icon-192.png",
  "/icon-512.png",
  "/apple-touch-icon.png",
  "/og-image.png",
  "/twitter-card.png",
  "/logo-light.svg",
  "/logo-dark.svg",
]);

// Slice 123: hardening headers applied to every Next.js response. The
// Go atlas backend has an equivalent middleware
// (internal/api/securityheaders/middleware.go, slice 087) — but every
// HTML response the browser sees on the dashboard is served by Next.js,
// not by atlas. Without this block, /login + /dashboard + every BFF
// route returned NO hardening headers, breaking the slice-087
// `security-headers.spec.ts` assertion + leaving the deployed UI
// clickjackable, MIME-sniffable, and Referer-leaky.
//
// Header values intentionally mirror the Go middleware's choices so the
// audit log entries that justified each directive (see
// docs/audit-log/087-security-http-headers-middleware-decisions.md)
// apply unchanged. CSP ships in report-only mode for the same
// hydration-violation reason — Next.js's inline hydration scripts would
// be blocked by an enforced `script-src 'self'`. The slice-087 D1
// decision applies identically here.
const CSP =
  "default-src 'self'; " +
  "img-src 'self' data:; " +
  "style-src 'self' 'unsafe-inline'; " +
  "script-src 'self'; " +
  "font-src 'self' data:; " +
  "frame-ancestors 'none'; " +
  "base-uri 'self'; " +
  "form-action 'self'";

const HSTS_MAX_AGE = "max-age=31536000; includeSubDomains";

function applySecurityHeaders(res: NextResponse): NextResponse {
  res.headers.set("Strict-Transport-Security", HSTS_MAX_AGE);
  res.headers.set("X-Content-Type-Options", "nosniff");
  res.headers.set("X-Frame-Options", "DENY");
  res.headers.set("Referrer-Policy", "strict-origin-when-cross-origin");
  res.headers.set("Content-Security-Policy-Report-Only", CSP);
  return res;
}

// #2024: the paths web forwards to atlas. The target is read from
// ATLAS_HTTP_URL on each request: `rewrites()` in next.config.ts is
// evaluated at build time, which fixed `localhost:8080` into the image.
//
// `/v1/*` is a prefix; the rest are exact. `/metrics` asks for no sign-in
// anywhere, so web forwards it only when WEB_FORWARD_METRICS is "true".
// Two /oauth/* paths are atlas's, each matched exactly because the others are
// web pages: `/oauth/token` (#3224, atlas-mcp exchanging an API key) and
// `/oauth/authorize` (#3519). None needs a session check here:
// atlas authenticates each request itself.
//
// Request headers go through as received. web/peer-chain.cjs has already
// replaced X-Forwarded-For with the client IP it resolved, and it keeps the
// x-middleware-rewrite header, which names the target, off the response.
//
// The hardening headers below are not added to these responses: atlas sets
// its own, and web never added to them.
function forwardedToAtlas(pathname: string): boolean {
  return (
    pathname.startsWith("/v1/") ||
    pathname === "/health" ||
    (pathname === "/metrics" && process.env.WEB_FORWARD_METRICS === "true") ||
    pathname === "/oauth/token" ||
    // #3524: what a client library reads to sign in and check tokens. Public
    // metadata and verification keys; atlas serves both without a sign-in.
    pathname === "/.well-known/openid-configuration" ||
    pathname === "/.well-known/jwks.json" ||
    // #3519: the browser entry point of an app signing in through atlas.
    pathname === "/oauth/authorize" ||
    // #3335: SSO sign-in starts and finishes at atlas, which sets the
    // session cookies on the way back.
    pathname === "/auth/oidc/login" ||
    pathname === "/auth/oidc/callback"
  );
}

// The fallback is for `next dev` and a native install on one host.
const ATLAS_HTTP_URL_DEFAULT = "http://localhost:8080";

// atlasTarget is where a forwarded request goes: the configured origin (and
// any base path) with the request's path and query. Nothing about the host
// comes from the request.
function atlasTarget(pathname: string, search: string): URL {
  const target = new URL(process.env.ATLAS_HTTP_URL || ATLAS_HTTP_URL_DEFAULT);
  target.pathname = target.pathname.replace(/\/$/, "") + pathname;
  target.search = search;
  return target;
}

export function proxy(request: NextRequest) {
  const { pathname } = request.nextUrl;

  if (forwardedToAtlas(pathname)) {
    return NextResponse.rewrite(atlasTarget(pathname, request.nextUrl.search));
  }

  if (
    pathname.startsWith("/login") ||
    pathname.startsWith("/_next") ||
    pathname === "/api/version" ||
    pathname === "/api/install-state" ||
    // #3232: these answer 401 JSON themselves.
    pathname === "/api/oauth/device/approve" ||
    pathname === "/api/oauth/device/deny" ||
    PUBLIC_STATIC_FILES.has(pathname)
  ) {
    return applySecurityHeaders(NextResponse.next());
  }

  const token = request.cookies.get(ATLAS_JWT_COOKIE);
  if (!token?.value) {
    if (pathname.startsWith("/api/")) {
      return applySecurityHeaders(
        NextResponse.json(
          { error: "unauthenticated" },
          { status: 401, headers: { "Cache-Control": "no-store" } },
        ),
      );
    }
    const url = request.nextUrl.clone();
    url.pathname = "/login";
    // #3232: keep the query, so /oauth/device?user_code= survives sign-in.
    url.search = "";
    url.searchParams.set("from", pathname + request.nextUrl.search);
    return applySecurityHeaders(NextResponse.redirect(url));
  }
  return applySecurityHeaders(NextResponse.next());
}

export const config = {
  matcher: ["/((?!_next/static|_next/image|favicon.ico).*)"],
};
