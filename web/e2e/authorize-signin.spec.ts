// #3519 — an app signs a signed-out person in through atlas: /oauth/authorize
// on the web address, the sign-in page, back to authorize, the app's callback,
// then the code for a token. With a password and with SSO. Nothing is mocked;
// the app is a small local server and the identity provider is fake-idp.ts.
//
// atlas needs what sso-signin.spec.ts needs.

import { execFileSync } from "node:child_process";
import { createHash, randomBytes, randomUUID } from "node:crypto";
import { createServer, type Server } from "node:http";

import type { Page } from "@playwright/test";

import { startFakeIdP, type FakeIdP } from "./fake-idp";
import { expect, test } from "./fixtures";
import { seedFromFixture } from "./seed";
import { mintTenantJWT } from "./tenant-session";

const TENANT = "00000000-0000-0000-0000-2755a0003519";
const ADMIN = {
  tenantId: TENANT,
  userId: "44444444-4444-4444-4444-2755a0003519",
  roles: ["admin"],
};
const ATLAS = process.env.ATLAS_HTTP_URL ?? "http://localhost:8080";
const WEB = process.env.PLATFORM_BASE_URL ?? "http://localhost:3000";
const EMAIL = `app-person-${Date.now()}@example.invalid`;
const PASSWORD = `e2e ${randomUUID()}`;

function psql(sql: string): void {
  execFileSync(
    "psql",
    [process.env.DATABASE_URL ?? "", "-v", "ON_ERROR_STOP=1", "-c", sql],
    { stdio: "pipe" },
  );
}

// The app signing in: records what reaches its callback, and from whom.
let app: Server;
let callback = "";
const hits: { code: string; state: string }[] = [];

// A client of no tenant, and one bound to the spec's tenant.
const unbound = randomUUID();
const bound = randomUUID();
let idp: FakeIdP;

function register(clientId: string, boundTenant: string): void {
  psql(
    // A public client: no secret is ever presented, so no real hash.
    `INSERT INTO oauth_clients (client_id, client_secret_hash, name, bound_tenant_id)
     VALUES ('${clientId}', repeat('-', 24), 'e2e-3519-${clientId}', ${boundTenant});
     INSERT INTO oauth_client_redirect_uris (client_id, redirect_uri)
     VALUES ('${clientId}', '${callback}')`,
  );
}

function authorizeRequest(clientId: string, tenantId?: string) {
  const verifier = randomBytes(32).toString("base64url");
  const state = `state ${randomUUID()}&x=1`;
  const query = new URLSearchParams({
    response_type: "code",
    client_id: clientId,
    redirect_uri: callback,
    state,
    code_challenge: createHash("sha256").update(verifier).digest("base64url"),
    code_challenge_method: "S256",
    ...(tenantId ? { tenant_id: tenantId } : {}),
  });
  return { url: `${WEB}/oauth/authorize?${query}`, verifier, state };
}

// The callback was reached exactly once (a second hit would be a server that
// followed the redirect itself), and the code redeems.
async function expectSignedIn(
  page: Page,
  clientId: string,
  { verifier, state }: { verifier: string; state: string },
): Promise<void> {
  await expect(page.getByTestId("app-callback")).toBeVisible();
  expect(hits).toHaveLength(1);
  expect(hits[0].state).toBe(state);

  const res = await fetch(`${WEB}/oauth/token`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({
      grant_type: "authorization_code",
      code: hits[0].code,
      code_verifier: verifier,
      redirect_uri: callback,
      client_id: clientId,
    }),
  });
  expect(res.status).toBe(200);
  const { access_token } = (await res.json()) as { access_token: string };
  const claims = JSON.parse(
    Buffer.from(access_token.split(".")[1], "base64url").toString("utf8"),
  ) as Record<string, unknown>;
  expect(claims["atlas:current_tenant_id"]).toBe(TENANT);
}

async function enterPassword(page: Page, password: string): Promise<void> {
  await page.getByLabel("Email").fill(EMAIL);
  await page.getByLabel("Password").fill(password);
  // The developer token card has a "Sign in" button too.
  await page.getByLabel("Password").press("Enter");
}

async function sessionCookies(page: Page): Promise<string[]> {
  return (await page.context().cookies())
    .map((c) => c.name)
    .filter((n) => n === "atlas_jwt" || n === "atlas_session")
    .sort();
}

// One tenant, reset by the seed: the two tests do not run side by side.
test.describe.configure({ mode: "serial" });

test.beforeAll(async () => {
  seedFromFixture("authorize-signin");

  app = createServer((req, res) => {
    const url = new URL(req.url ?? "/", "http://app.invalid");
    if (url.pathname === "/callback") {
      hits.push({
        code: url.searchParams.get("code") ?? "",
        state: url.searchParams.get("state") ?? "",
      });
    }
    res.writeHead(200, { "Content-Type": "text/html" });
    res.end('<p data-testid="app-callback">signed in to the app</p>');
  });
  await new Promise<void>((done) => app.listen(0, "127.0.0.1", () => done()));
  const address = app.address();
  if (!address || typeof address === "string") throw new Error("no port");
  callback = `http://127.0.0.1:${address.port}/callback`;
  register(unbound, "NULL");
  register(bound, `'${TENANT}'`);

  const admin = await mintTenantJWT(ADMIN);
  const post = async (path: string, bearer: string, body: unknown) => {
    const res = await fetch(`${ATLAS}${path}`, {
      method: path.endsWith("/sso") ? "PATCH" : "POST",
      headers: {
        ...(bearer ? { Authorization: `Bearer ${bearer}` } : {}),
        "Content-Type": "application/json",
      },
      body: JSON.stringify(body),
    });
    expect(res.ok, `${path} returned ${res.status}`).toBe(true);
    return (await res.json()) as { token: string };
  };
  const invite = await post("/v1/admin/users/invites", admin, {
    display_name: "App Person",
    email: EMAIL,
    role: "viewer",
  });
  await post("/auth/local/invite", "", {
    token: invite.token,
    password: PASSWORD,
  });

  idp = await startFakeIdP({
    sub: `app-sso-${Date.now()}`,
    email: `app-sso-${Date.now()}@example.invalid`,
    name: "App SSO E2E",
  });
  await post("/v1/admin/sso", admin, {
    issuer_url: idp.issuer,
    client_id: "atlas-e2e",
    client_secret: randomUUID(),
    redirect_url: `${WEB}/auth/oidc/callback`,
    allowed_email_domains: ["example.invalid"],
  });
});

test.afterAll(() => {
  idp?.close();
  app?.close();
  psql(
    `DELETE FROM oidc_idp_configs WHERE tenant_id = '${TENANT}';
     DELETE FROM oauth_client_redirect_uris WHERE client_id IN ('${unbound}', '${bound}');
     DELETE FROM oauth_clients WHERE client_id IN ('${unbound}', '${bound}')`,
  );
});

test.beforeEach(async ({ page }) => {
  hits.length = 0;
  // The shared fixtures sign the page in to the demo tenant.
  await page.context().clearCookies();
});

test("a signed-out person signs in with a password and reaches the app", async ({
  page,
}) => {
  const request = authorizeRequest(unbound, TENANT);
  await page.goto(request.url);
  await expect(page).toHaveURL(/\/login\?from=/);
  // The page shows the organisation, and the person can change or clear it.
  for (const label of ["Tenant ID", "Organisation ID for SSO"]) {
    const field = page.getByLabel(label);
    await expect(field).toBeVisible();
    await expect(field).toHaveValue(TENANT);
    await field.clear();
    await expect(field).toHaveValue("");
    await field.fill(TENANT);
  }

  await enterPassword(page, `not ${PASSWORD}`);
  await expect(page.getByText("invalid credentials")).toBeVisible();
  expect(hits).toHaveLength(0);

  await enterPassword(page, PASSWORD);
  await expectSignedIn(page, unbound, request);

  // Signed in now: the next app sign-in goes straight through.
  hits.length = 0;
  const again = authorizeRequest(unbound, TENANT);
  await page.goto(again.url);
  await expectSignedIn(page, unbound, again);

  // The web session outlives atlas's: the form is shown, not a redirect loop.
  hits.length = 0;
  await page.context().clearCookies({ name: "atlas_session" });
  const expired = authorizeRequest(unbound, TENANT);
  await page.goto(expired.url);
  await expect(page).toHaveURL(/\/login\?from=/);
  await enterPassword(page, PASSWORD);
  await expectSignedIn(page, unbound, expired);

  // Signing out of the web app ends both.
  await page.goto("/dashboard");
  await page.getByRole("button", { name: "Sign out" }).first().click();
  await expect(page).toHaveURL(/\/login/);
  expect(await sessionCookies(page)).toEqual([]);
});

test("a signed-out person signs in with SSO and reaches the app", async ({
  page,
}) => {
  // A bound client names no tenant_id: the sign-in page gets it from atlas.
  const request = authorizeRequest(bound);
  await page.goto(request.url);
  await expect(page).toHaveURL(/\/login\?from=/);
  await expect(page.getByLabel("Organisation ID for SSO")).toHaveValue(TENANT);
  await page.getByRole("button", { name: "Continue with SSO" }).click();
  await expectSignedIn(page, bound, request);
});

// The request names another organisation; the person enters their own.
for (const [way, label] of [
  ["a password", "Tenant ID"],
  ["SSO", "Organisation ID for SSO"],
]) {
  test(`with ${way}, the organisation the person enters is the one signed in to`, async ({
    page,
  }) => {
    const request = authorizeRequest(unbound, randomUUID());
    await page.goto(request.url);
    await page.getByLabel(label).fill(TENANT);
    if (way === "SSO") {
      await page.getByRole("button", { name: "Continue with SSO" }).click();
    } else {
      await enterPassword(page, PASSWORD);
    }
    await expectSignedIn(page, unbound, request);
  });
}

test("a way back given twice still shows the sign-in page", async ({
  page,
}) => {
  await page.goto("/login?from=%2Frisks&from=%2Frisks");
  await expect(page.getByLabel("Email")).toBeVisible();
});
