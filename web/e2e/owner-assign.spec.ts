// #3231 — an admin makes someone a control's owner; they are told, see it,
// attest it from the link, and it leaves their list. Nothing is mocked:
// the assignment, notification, list and attestation all go through the
// real platform.

import { gzipSync } from "node:zlib";

import { expect, test } from "./fixtures";
import { seedFromFixture } from "./seed";
import { signInToTenant } from "./tenant-session";

const TENANT = "00000000-0000-0000-0000-000000003231";
const OWNER = "00000000-0000-0000-0000-000000323101";

// tarGz builds a gzip-tar holding one regular file at the archive root:
// the bundle shape POST /v1/controls:upload-bundle reads.
function tarGz(name: string, content: string): Buffer {
  const body = Buffer.from(content, "utf8");
  const header = Buffer.alloc(512, 0);
  header.write(name, 0, 100, "utf8");
  header.write("0000644\0", 100, 8, "ascii");
  header.write("0000000\0", 108, 8, "ascii");
  header.write("0000000\0", 116, 8, "ascii");
  header.write(
    body.length.toString(8).padStart(11, "0") + "\0",
    124,
    12,
    "ascii",
  );
  header.write("00000000000\0", 136, 12, "ascii");
  header.write("        ", 148, 8, "ascii");
  header.write("0", 156, 1, "ascii");
  header.write("ustar\0", 257, 6, "ascii");
  header.write("00", 263, 2, "ascii");
  let sum = 0;
  for (const b of header) sum += b;
  header.write(sum.toString(8).padStart(6, "0") + "\0 ", 148, 8, "ascii");
  const pad = Buffer.alloc((512 - (body.length % 512)) % 512, 0);
  return gzipSync(Buffer.concat([header, body, pad, Buffer.alloc(1024, 0)]));
}

test.describe("control ownership (#3231)", () => {
  test.beforeAll(() => {
    seedFromFixture("owner-assign");
  });

  test("an assigned owner is told, attests from the link, and it leaves their list", async ({
    page,
  }) => {
    const run = Date.now().toString(36);
    const title = `Quarterly access review ${run}`;

    await signInToTenant(page, {
      tenantId: TENANT,
      roles: ["admin"],
      superAdmin: true,
    });
    // The owner_role is one the assignee does not hold: being the named
    // owner is what lets them attest.
    const uploaded = await page.request.post("/api/controls/upload-bundle", {
      multipart: {
        "bundle.tar.gz": {
          name: "bundle.tar.gz",
          mimeType: "application/gzip",
          buffer: tarGz(
            "control.yaml",
            `bundle_schema_version: "1"
bundle_id: e2e_owner_3231_${run}
title: "${title}"
anchor_fit: none
anchor_fit_note: "e2e fixture control for #3231; no SCF anchor"
implementation_type: manual_attested
owner_role: security-engineering
lifecycle_state: active
freshness_class: quarterly
`,
          ),
        },
      },
    });
    expect(uploaded.ok(), await uploaded.text()).toBe(true);
    const { control_id: controlId } = (await uploaded.json()) as {
      control_id: string;
    };

    const assigned = await page.request.post(
      "/api/controls/bulk-assign-owner",
      { data: { control_ids: [controlId], owner_user_id: OWNER } },
    );
    expect(assigned.ok(), await assigned.text()).toBe(true);

    await signInToTenant(page, {
      tenantId: TENANT,
      userId: OWNER,
      roles: ["control_owner"],
    });

    const attestPath = `/controls/${controlId}/attest`;
    await page.goto("/notifications");
    const note = page
      .getByTestId("notification-row")
      .filter({ hasText: title });
    await expect(note).toHaveCount(1, { timeout: 30_000 });

    await page.goto("/needs-attention");
    const row = page
      .getByTestId("needs-attention-row")
      .filter({ hasText: title });
    await expect(row).toHaveCount(1, { timeout: 30_000 });

    await page.goto("/notifications");
    await note.getByTestId("notification-mark-read").click();
    await expect(note.getByTestId("notification-mark-read")).toHaveCount(0, {
      timeout: 30_000,
    });
    await note.getByTestId("notification-link").first().click();
    await expect(page).toHaveURL(new RegExp(`${attestPath}$`), {
      timeout: 30_000,
    });
    await page.getByTestId("attest-result-pass").check();
    await page
      .getByTestId("attest-statement")
      .fill(`Reviewed the access list (run ${run}).`);
    await page.getByTestId("attest-submit").click();
    await expect(page).toHaveURL(new RegExp(`/controls/${controlId}(\\?|$)`), {
      timeout: 30_000,
    });

    // The ledger is read by the evaluation stage, so the row clears a
    // moment after the attestation is recorded.
    await expect(async () => {
      await page.goto("/needs-attention");
      await expect(page.getByTestId("needs-attention-page")).toBeVisible();
      await expect(page.getByTestId("needs-attention-empty")).toBeVisible();
    }).toPass({ timeout: 60_000 });
  });
});
