// #3232 — the approval page `atlas-cli login` links to: a signed-out visitor
// signs in, comes back with the code, and Approve lets the CLI's poll have a
// token. The CLI itself runs in deploy/docker/test-self-host-bundle.sh; here
// its two requests are made directly against the atlas server.

import { execFileSync } from "node:child_process";
import { randomBytes, randomUUID } from "node:crypto";
import { resolve } from "node:path";

import {
  expect,
  test,
  type APIRequestContext,
  type Page,
} from "@playwright/test";

const REPO_ROOT = resolve(__dirname, "..", "..");
// The spec's own tenant, and a second row so that the sign-in page asks which
// one, whatever tenants other specs have created (#3526).
const TENANT = "00000000-0000-0000-0000-2755a0003232";
const OTHER_TENANT = "00000000-0000-0000-0000-2755b0003232";
const atlasURL = process.env.ATLAS_HTTP_URL || "http://localhost:8080";

function atlasCLI(args: string[], input?: string): string {
  return execFileSync("go", ["run", "./cmd/atlas-cli", ...args], {
    cwd: REPO_ROOT,
    input,
    encoding: "utf8",
  }).trim();
}

function psql(sql: string, vars: Record<string, string>): void {
  const url = process.env.DATABASE_URL;
  if (!url) throw new Error("device-login spec: DATABASE_URL is required");
  const args = [url, "-v", "ON_ERROR_STOP=1", "-At"];
  for (const [k, v] of Object.entries(vars)) args.push("-v", `${k}=${v}`);
  execFileSync("psql", args, { input: sql, encoding: "utf8" });
}

// The test types a real password; keep it out of failure artifacts.
test.use({ trace: "off", video: "off" });

test.describe("device-code approval page", () => {
  // `go run` compiles atlas-cli on a cold cache.
  test.describe.configure({ timeout: 300_000 });

  const password = randomBytes(18).toString("base64url");
  const email = `device-login-${randomUUID()}@example.invalid`;
  const userID = randomUUID();
  const vars = { tenant: TENANT, uid: userID, email };
  let clientID = "";

  test.beforeAll(() => {
    psql(
      `BEGIN;
       INSERT INTO tenants (id, name, is_bootstrap_tenant)
         VALUES (:'tenant', 'Device login (e2e)', false),
                (:'other', 'Device login, second (e2e)', false)
         ON CONFLICT DO NOTHING;
       SELECT set_config('app.current_tenant', :'tenant', true);
       INSERT INTO users (id, tenant_id, email, display_name, status)
         VALUES (:'uid', :'tenant', :'email', 'Device Login E2E', 'active');
       INSERT INTO local_credentials (user_id, tenant_id, password_hash, algo, params)
         VALUES (:'uid', :'tenant', :'hash', 'argon2id', '{}'::jsonb);
       INSERT INTO user_roles (tenant_id, user_id, role, granted_by)
         VALUES (:'tenant', :'uid', 'viewer', 'e2e:device-login');
       UPDATE platform_status SET first_signin_at = COALESCE(first_signin_at, now());
       COMMIT;`,
      {
        ...vars,
        other: OTHER_TENANT,
        hash: atlasCLI(["bootstrap", "hash-password"], password),
      },
    );
    const issued = atlasCLI([
      "oauth",
      "issue-client",
      `device-login-${randomUUID()}`,
      "--unbound",
    ]);
    clientID = /^client_id: (.+)$/m.exec(issued)?.[1] ?? "";
    expect(clientID).not.toBe("");
  });

  test.afterAll(() => {
    psql(
      `BEGIN;
       SELECT set_config('app.current_tenant', :'tenant', true);
       DELETE FROM user_roles WHERE tenant_id = :'tenant' AND user_id = :'uid';
       DELETE FROM users WHERE id = :'uid';
       COMMIT;`,
      vars,
    );
  });

  async function startDeviceFlow(request: APIRequestContext) {
    const started = await request.post(
      `${atlasURL}/oauth/device_authorization`,
      { form: { client_id: clientID } },
    );
    expect(started.status()).toBe(200);
    return (await started.json()) as {
      device_code: string;
      user_code: string;
    };
  }

  function redeem(request: APIRequestContext, device_code: string) {
    return request.post(`${atlasURL}/oauth/token`, {
      form: {
        grant_type: "urn:ietf:params:oauth:grant-type:device_code",
        client_id: clientID,
        device_code,
      },
    });
  }

  // Opens the CLI's link signed out, signs in and lands back on it.
  async function openSignedIn(page: Page, userCode: string) {
    await page.goto(`/oauth/device?user_code=${userCode}`);
    await expect(page).toHaveURL(/\/login\?from=/);

    await page.getByLabel("Tenant ID").fill(TENANT);
    await page.getByLabel("Email").fill(email);
    await page.getByLabel("Password", { exact: true }).fill(password);
    await page.getByRole("button", { name: "Sign in" }).first().click();

    await expect(page).toHaveURL(
      new RegExp(`/oauth/device\\?user_code=${userCode}$`),
    );
    await expect(page.getByLabel("Device code")).toHaveValue(userCode);
  }

  test("sign in, return with the code, approve", async ({ page, request }) => {
    const { device_code, user_code } = await startDeviceFlow(request);

    await openSignedIn(page, user_code);
    await expect(
      page.getByText("If you did not start this sign-in"),
    ).toBeVisible();
    await page.getByRole("button", { name: "Approve" }).click();
    await expect(page.getByText("Device approved.")).toBeVisible();

    expect((await redeem(request, device_code)).status()).toBe(200);

    // The code is spent: a second approval is refused in plain words.
    await page.reload();
    await page.getByRole("button", { name: "Approve" }).click();
    await expect(
      page.getByText("This code has already been used or denied."),
    ).toBeVisible();
    await expect(page.getByText("invalid_grant")).toHaveCount(0);
  });

  test("deny refuses the CLI", async ({ page, request }) => {
    const { device_code, user_code } = await startDeviceFlow(request);

    await openSignedIn(page, user_code);
    await page.getByRole("button", { name: "Deny" }).click();
    await expect(page.getByText("Device denied.")).toBeVisible();

    const redeemed = await redeem(request, device_code);
    expect(redeemed.status()).toBe(400);
    expect((await redeemed.json()).error).toBe("access_denied");
  });

  test("a session that ended offers to sign in again", async ({
    page,
    request,
  }) => {
    const { user_code } = await startDeviceFlow(request);

    await openSignedIn(page, user_code);
    await page.context().clearCookies();
    await page.getByRole("button", { name: "Approve" }).click();

    await expect(page.getByText("Your session has ended.")).toBeVisible();
    await expect(
      page.getByRole("link", { name: "Sign in again" }),
    ).toHaveAttribute(
      "href",
      `/login?from=${encodeURIComponent(
        `/oauth/device?user_code=${user_code}`,
      )}`,
    );
  });
});
