// An approval names the content on screen: the page sends its hash back,
// keeps Approve off while edits are unsaved, and shows the stored content
// after a refusal. Route-mocked; the platform side of the contract is proven
// by the Go integration tier.

import type { Page, Route } from "@playwright/test";

import { expect, test } from "./fixtures";

const PACK_ID = "00000000-0000-4000-8000-00000000a001";
const Q_ID = "00000000-0000-4000-8000-00000000b001";
const QUESTION_ID = "00000000-0000-4000-8000-00000000b002";
const POLICY_ID = "33333333-3333-3333-3333-333333333333";

const json = (route: Route, status: number, body: unknown) =>
  route.fulfill({
    status,
    contentType: "application/json",
    body: JSON.stringify(body),
  });

const REFUSED = { error: "the content changed since it was loaded" };

async function mockPack(page: Page) {
  const state = { text: "Invented ask.", approved: false, version: 1 };
  const sent: string[] = [];
  const pack = () => ({
    id: PACK_ID,
    period_end: "2026-03-31",
    status: "draft",
    content: {
      period_end: "2026-03-31",
      generated_at: "2026-04-01T00:00:00Z",
      status: "draft",
      sections: {
        asks: {
          key: "asks",
          title: "Asks",
          templated_text: "",
          override_text: state.text,
          approved: state.approved,
          data: {},
        },
      },
    },
    narrative_md: "",
    section_hashes: { asks: `h${state.version}` },
    created_at: "2026-04-01T00:00:00Z",
    updated_at: "2026-04-01T00:00:00Z",
  });
  // The page offers Approve to a tenant admin only (#3329).
  await page.route("**/api/me", (route) =>
    json(route, 200, { is_tenant_admin: true, roles: [] }),
  );
  await page.route(`**/api/board-packs/${PACK_ID}**`, async (route, req) => {
    const url = new URL(req.url()).pathname;
    if (url.endsWith("/approve")) {
      const body = JSON.parse(req.postData() ?? "{}") as {
        content_hash: string;
      };
      sent.push(body.content_hash);
      if (sent.length === 1) {
        // Someone else edited the section after this page loaded it.
        state.text = "Invented ask, edited elsewhere.";
        state.version++;
        return json(route, 409, REFUSED);
      }
      state.approved = true;
    } else if (url.includes("/sections/")) {
      const body = JSON.parse(req.postData() ?? "{}") as {
        override_text: string;
      };
      state.text = body.override_text;
      state.approved = false;
      state.version++;
    }
    return json(route, 200, pack());
  });
  return sent;
}

test("board pack section: load, edit, approve", async ({
  authedPage: page,
}) => {
  const sent = await mockPack(page);
  await page.goto(`/board-packs/${PACK_ID}`);
  const text = page.getByTestId("section-narrative-asks");
  const approve = page.getByTestId("approve-section-asks");
  await expect(text).toHaveValue("Invented ask.", { timeout: 30_000 });

  await approve.click();
  await expect(text).toHaveValue("Invented ask, edited elsewhere.");
  await text.fill("Invented final ask.");
  await expect(approve).toBeDisabled();
  await page.getByTestId("save-section-asks").click();
  await expect(approve).toBeEnabled();
  await approve.click();
  await expect(approve).toHaveText("Approved");
  expect(sent).toEqual(["h1", "h3"]);

  await text.fill("Invented change after approval.");
  await page.getByTestId("save-section-asks").click();
  await expect(page.getByTestId("section-reapproval-asks")).toContainText(
    "New approval needed",
  );
});

async function mockQuestionnaire(page: Page) {
  const answer = {
    id: "00000000-0000-4000-8000-00000000b003",
    answer_value: "",
    narrative: `Invented draft (policy ${POLICY_ID}).`,
    citations: [{ kind: "policy", id: POLICY_ID }],
    ai_assisted: true,
    human_approved: false,
    content_hash: "h1",
  };
  const sent: { content_hash: string; narrative: string }[] = [];
  await page.route(`**/api/questionnaires/${Q_ID}`, (route) =>
    json(route, 200, {
      questionnaire: {
        id: Q_ID,
        name: "Invented review",
        source_label: "CAIQ",
        source_filename: "invented.xlsx",
        status: "draft",
        created_at: "2026-04-01T00:00:00Z",
        updated_at: "2026-04-01T00:00:00Z",
      },
      questions: [
        {
          id: QUESTION_ID,
          code: "IAM-01",
          text: "Invented question?",
          domain: "IAM",
          answer_type: "yes_no",
          scf_anchor_id: "IAC-37",
          sort_order: 1,
          needs_mapping: false,
          answer,
        },
      ],
    }),
  );
  await page.route(`**/api/questionnaires/${Q_ID}/answers/**`, (route, req) => {
    const url = new URL(req.url()).pathname;
    const body = JSON.parse(req.postData() ?? "{}") as {
      content_hash: string;
      narrative: string;
      answer_value: string;
    };
    if (url.endsWith("/ai-suggest")) {
      return json(route, 200, {
        answer_id: answer.id,
        content_hash: answer.content_hash,
        draft: answer.narrative,
        citations: answer.citations,
      });
    }
    if (url.endsWith("/ai-approve")) {
      sent.push(body);
      if (sent.length === 1) {
        answer.narrative = `Invented redraft (policy ${POLICY_ID}).`;
        answer.content_hash = "h2";
        return json(route, 409, REFUSED);
      }
      answer.human_approved = true;
      answer.content_hash = "h3";
      return json(route, 200, { human_approved: true, content_hash: "h3" });
    }
    if (url.endsWith(`/answers/${QUESTION_ID}`)) {
      answer.answer_value = body.answer_value;
      answer.content_hash = "h9";
      return json(route, 200, answer);
    }
    return json(route, 200, { suggestions: [] });
  });
  return sent;
}

test("review queue: a refused approval shows the stored draft", async ({
  authedPage: page,
}) => {
  const sent = await mockQuestionnaire(page);
  await page.goto(`/questionnaires/${Q_ID}?view=review`);
  const text = page.getByTestId("review-draft-text");
  await expect(text).toHaveValue(/Invented draft/, { timeout: 30_000 });

  await page.getByTestId("review-approve").click();
  await expect(text).toHaveValue(/Invented redraft/);
  await expect(page.getByTestId("review-error")).toBeVisible();
  await page.getByTestId("review-approve").click();
  await expect(page.getByTestId("review-position")).toHaveCount(0);
  expect(sent.map((s) => s.content_hash)).toEqual(["h1", "h2"]);
});

test("answer editor: an edit replaces the draft offered for approval", async ({
  authedPage: page,
}) => {
  const sent = await mockQuestionnaire(page);
  await page.goto(`/questionnaires/${Q_ID}`);
  await expect(page.getByTestId("answer-editor-needs-approval")).toContainText(
    "Needs approval",
    { timeout: 30_000 },
  );
  await page.getByTestId("ai-suggest-button").click();
  await expect(page.getByTestId("ai-suggest-approve")).toBeEnabled();

  await page.getByTestId("answer-value-yes").click();
  await expect(page.getByTestId("ai-suggest-approve")).toBeDisabled();
  await expect(page.getByTestId("ai-suggest-replaced")).toBeVisible();
  await expect(page.getByTestId("ai-suggest-approve")).toHaveCount(0);
  expect(sent).toEqual([]);
});

test("answer editor: approve, approve again, then edit", async ({
  authedPage: page,
}) => {
  const sent = await mockQuestionnaire(page);
  await page.goto(`/questionnaires/${Q_ID}`);
  await page.getByTestId("ai-suggest-button").click({ timeout: 30_000 });
  const approve = page.getByTestId("ai-suggest-approve");

  await approve.click();
  await expect(page.getByTestId("ai-suggest-approve-error")).toBeVisible();
  await page.getByTestId("ai-suggest-button").click();
  await approve.click();
  await expect(page.getByTestId("answer-editor-approved")).toBeVisible();
  await approve.click();
  await expect.poll(() => sent.map((s) => s.content_hash).length).toBe(3);
  expect(sent.map((s) => s.content_hash)).toEqual(["h1", "h2", "h3"]);

  await page.getByTestId("answer-value-yes").click();
  await expect(page.getByTestId("ai-suggest-replaced")).toBeVisible();
});
