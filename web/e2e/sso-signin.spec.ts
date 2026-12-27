// #3335 — signing in to the web app with SSO, against a made-up identity
// provider (fake-idp.ts). Nothing is mocked: the sign-in page, the forwarded
// /auth/oidc routes, atlas and Postgres do the whole path.
//
// atlas needs ATLAS_OIDC_SECRET_KEY, ATLAS_OIDC_ALLOW_PRIVATE_ISSUERS=true
// (the provider is on 127.0.0.1) and ATLAS_ISSUER_URL.

import { execFileSync } from "node:child_process";
import { resolve } from "node:path";

import type { Page } from "@playwright/test";

import { startFakeIdP, type FakeIdP } from "./fake-idp";
import { expect, test } from "./fixtures";
import { seedFromFixture } from "./seed";
import { mintTenantJWT } from "./tenant-session";

const TENANT = "00000000-0000-0000-0000-2755a0003335";
const SETUP_ADMIN = {
  tenantId: TENANT,
  userId: "44444444-4444-4444-4444-2755a0003335",
  roles: ["admin"],
};
const REPO_ROOT = resolve(__dirname, "..", "..");
const ATLAS = process.env.ATLAS_HTTP_URL ?? "http://localhost:8080";
const WEB = process.env.PLATFORM_BASE_URL ?? "http://localhost:3000";

function psql(sql: string): void {
  execFileSync(
    "psql",
    [process.env.DATABASE_URL ?? "", "-v", "ON_ERROR_STOP=1", "-c", sql],
    { stdio: "pipe" },
  );
}

// One create_risk proposal in TENANT, filed as an MCP client files it.
function fileProposal(title: string, token: string): string {
  const requests = [
    {
      jsonrpc: "2.0",
      id: 1,
      method: "initialize",
      params: {
        protocolVersion: "2024-11-05",
        capabilities: {},
        clientInfo: { name: "e2e-3335", version: "1" },
      },
    },
    {
      jsonrpc: "2.0",
      id: 2,
      method: "tools/call",
      params: {
        name: "create_risk",
        arguments: { title, category: "operational" },
      },
    },
  ];
  const bin = process.env.ATLAS_MCP_BIN;
  const [cmd, argv] = bin ? [bin, []] : ["go", ["run", "./cmd/atlas-mcp"]];
  return execFileSync(cmd, argv, {
    cwd: REPO_ROOT,
    input: requests.map((r) => JSON.stringify(r)).join("\n") + "\n",
    encoding: "utf8",
    env: {
      ...process.env,
      ATLAS_BASE_URL: ATLAS,
      ATLAS_BEARER_TOKEN: token,
      ATLAS_MCP_AI_MODEL_NAME: "e2e-model",
      ATLAS_MCP_AI_MODEL_VERSION: "3335",
    },
  });
}

async function signInWithSSO(page: Page, target: string): Promise<void> {
  await page.goto(`/login?from=${encodeURIComponent(target)}`);
  const card = page.getByTestId("sso-signin-card");
  const org = card.getByLabel("Organisation ID for SSO");
  if (await org.count()) {
    await org.fill(TENANT);
  } else {
    // While nobody has signed in yet, the page names the bootstrap tenant
    // itself; this spec's tenant is another one.
    await card.locator('input[name="tenant_id"]').evaluate((el, id) => {
      (el as HTMLInputElement).value = id;
    }, TENANT);
  }
  await card.getByRole("button", { name: "Continue with SSO" }).click();
  await expect(page).toHaveURL(new RegExp(`${target}$`));
}

async function sessionCookies(page: Page): Promise<string[]> {
  return (await page.context().cookies())
    .map((c) => c.name)
    .filter((n) => n === "atlas_jwt" || n === "atlas_session")
    .sort();
}

// Both tests use this tenant and the hooks below. In two workers, one worker's
// hooks reset, repoint or delete the SSO config the other is signing in with.
test.describe.configure({ mode: "serial" });

let idp: FakeIdP;
const subject = `sso-e2e-${Date.now()}`;

test.beforeAll(async () => {
  seedFromFixture("sso-signin");
  idp = await startFakeIdP({
    sub: subject,
    email: `${subject}@example.invalid`,
    name: "SSO E2E",
  });
  const admin = await mintTenantJWT(SETUP_ADMIN);
  const res = await fetch(`${ATLAS}/v1/admin/sso`, {
    method: "PATCH",
    headers: {
      Authorization: `Bearer ${admin}`,
      "Content-Type": "application/json",
    },
    body: JSON.stringify({
      issuer_url: idp.issuer,
      client_id: "atlas-e2e",
      client_secret: "e2e-secret",
      redirect_url: `${WEB}/auth/oidc/callback`,
      allowed_email_domains: ["example.invalid"],
    }),
  });
  if (!res.ok) {
    throw new Error(`PATCH /v1/admin/sso = ${res.status}: ${await res.text()}`);
  }
});

test.afterAll(() => {
  idp?.close();
  // The SSO card shows on /login while any tenant has a config.
  psql(`DELETE FROM oidc_idp_configs WHERE tenant_id = '${TENANT}'`);
});

test("an SSO admin signs in and approves an AI proposal", async ({ page }) => {
  // `go run` compiles on a cold cache.
  test.setTimeout(180_000);

  // First sign-in: the account is made, with no role.
  await signInWithSSO(page, "/dashboard");
  expect(await sessionCookies(page)).toEqual(["atlas_jwt", "atlas_session"]);

  psql(
    `INSERT INTO user_roles (tenant_id, user_id, role, granted_by)
     SELECT tenant_id, id::text, 'admin', 'e2e:sso' FROM users
     WHERE tenant_id = '${TENANT}' AND idp_subject = '${subject}'`,
  );
  const title = `SSO approved risk ${Date.now()}`;
  const filer = await mintTenantJWT(SETUP_ADMIN);
  expect(fileProposal(title, filer)).toContain("ai_proposed");

  // Signing out ends both.
  await page.getByRole("button", { name: "Sign out" }).first().click();
  await expect(page).toHaveURL(/\/login/);
  expect(await sessionCookies(page)).toEqual([]);

  // Second sign-in carries the role, and lands where it was headed.
  await signInWithSSO(page, "/approvals");
  const row = page
    .getByTestId("approvals-group-ai_proposal")
    .getByTestId("approvals-row")
    .filter({ hasText: title });
  await row.getByRole("link").click();
  await page.getByTestId("proposal-approve").click();
  await expect(page.getByTestId("proposal-outcome")).toHaveAttribute(
    "data-state",
    "applied",
  );
});

// The web app forwards the browser's Sec-Fetch-Site to atlas.
test("a sign-in another site starts goes to the sign-in page", async ({
  request,
}) => {
  const res = await request.get("/auth/oidc/login?idp=primary", {
    headers: { "Sec-Fetch-Site": "cross-site" },
    maxRedirects: 0,
  });
  expect(res.status()).toBe(302);
  expect(res.headers()["location"]).toBe("/login");
});
