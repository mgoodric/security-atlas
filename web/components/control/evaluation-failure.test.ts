// #3263 — render tests for what a failing evaluation shows. The vitest tier
// has no DOM (slice 069 P0-A3), so these render to static markup.

import { createElement as h } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";

import { NeedsAttentionList } from "@/components/needs-attention/needs-attention-list";

import {
  ControlEvaluationFailureNote,
  RowEvaluationFailureNote,
} from "./evaluation-failure";

const failure = {
  reason: "timeout",
  message: "The evaluation ran past its time limit.",
  failed_at: "2026-03-01T12:00:00Z",
  failing_since: "2026-03-01T11:00:00Z",
};

describe("evaluation failure", () => {
  it("says on the control page when, why and what the state is", () => {
    const html = renderToStaticMarkup(
      h(ControlEvaluationFailureNote, { failure, hasStates: true }),
    );
    expect(html).toContain('role="alert"');
    expect(html).toContain("The latest evaluation failed");
    expect(html).toContain('dateTime="2026-03-01T12:00:00');
    expect(html).toContain(failure.message);
    expect(html).toContain("The state shown is the last one");
  });

  it("claims no last state when there is none", () => {
    const html = renderToStaticMarkup(
      h(ControlEvaluationFailureNote, { failure, hasStates: false }),
    );
    expect(html).not.toContain("The state shown");
  });

  it("says after a timeout only that new evidence is waiting", () => {
    const waiting =
      "New evidence may not be evaluated until the next scheduled run or Evaluate now.";
    const note = (reason: string) =>
      renderToStaticMarkup(
        h(ControlEvaluationFailureNote, {
          failure: { ...failure, reason },
          hasStates: true,
        }),
      );
    expect(note("timeout")).toContain(waiting);
    expect(note("query_failed")).not.toContain("New evidence");
  });

  it("marks a row of the controls list", () => {
    const html = renderToStaticMarkup(h(RowEvaluationFailureNote, { failure }));
    expect(html).toContain("Evaluation failed");
    expect(html).toContain(`title="${failure.message}"`);
    expect(html).toContain('dateTime="2026-03-01T12:00:00');
  });

  it("labels the needs-attention band as critical", () => {
    const html = renderToStaticMarkup(
      h(NeedsAttentionList, {
        items: [
          {
            band: "evaluation_failed",
            type: "control",
            id: "c1",
            title: "Access reviews",
            action: "Fix evaluation",
            link: "/controls/c1",
          },
        ],
      }),
    );
    const at = html.indexOf('data-testid="needs-attention-band"');
    const badge = html.slice(html.lastIndexOf("<", at), html.indexOf("</", at));
    expect(badge).toContain("text-critical");
    expect(badge).toContain(">Evaluation failed");
  });
});
