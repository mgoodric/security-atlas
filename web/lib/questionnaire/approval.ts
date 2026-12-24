// Where an answer stands against the human-approval gate, for the editor.
// Only AI-assisted answers are approved; changing an approved one withdraws
// its approval.

export interface AnswerApprovalFields {
  ai_assisted?: boolean;
  human_approved?: boolean;
}

export type AnswerApproval = "approved" | "needed" | null;

export function answerApproval(
  answer: AnswerApprovalFields | null | undefined,
): AnswerApproval {
  if (!answer?.ai_assisted) return null;
  return answer.human_approved ? "approved" : "needed";
}
