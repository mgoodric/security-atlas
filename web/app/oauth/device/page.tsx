// /oauth/device — slice 191 device approval UI.
//
// The CLI's `atlas login` command prints a URL pointing at this
// page along with a short user_code (e.g., ABCD-2345). The user
// opens the URL in a browser, authenticates via the OIDC RP, and
// arrives here with an authenticated session. The page renders
// the user_code (pre-filled from `?user_code=` when present) plus
// Approve/Deny buttons.
//
// Approve and Deny POST to `/api/oauth/device/{approve,deny}`, which
// forward the session to the platform (#3232). The Go handlers
// (internal/api/oauth/device_approve.go) write the approving user's
// identity snapshot onto the `oauth_device_codes` row, and the CLI's
// next poll succeeds.
//
// AUTHENTICATION: web/proxy.ts sends a visitor with no session to
// /login and back. A stale cookie passes the proxy, so a 401 from
// Approve/Deny shows a sign-in link that keeps the code.
//
// SECURITY NOTES:
//   - The user_code is short (8 chars, alphabet ABCDEFGHJKLMNPQRSTUVWXYZ23456789);
//     brute-force is bounded by the 15-minute TTL + per-client_id
//     rate limit on the underlying /oauth/device_authorization
//     endpoint, plus the per-device_code poll throttle on
//     /oauth/token.
//   - The page does NOT echo any device_code; the long secret
//     never leaves the CLI.

"use client";

import { Suspense, useState } from "react";
import { useSearchParams } from "next/navigation";

import {
  decisionErrorMessage,
  deviceSignInURL,
  isDecisionRecorded,
} from "@/lib/auth/device-decision";

interface ApprovalState {
  status:
    | "idle"
    | "submitting"
    | "approved"
    | "denied"
    | "signed-out"
    | "error";
  message: string;
}

// Next.js 16 build step bails any client component that calls
// useSearchParams() outside a <Suspense> boundary (the
// missing-suspense-with-csr-bailout error). The page export wraps
// the real UI in <Suspense> so the prerender pass can stub the
// search-param read; the inner component is what actually reads
// the URL at runtime.
export default function DeviceApprovalPage() {
  return (
    <Suspense fallback={null}>
      <DeviceApprovalForm />
    </Suspense>
  );
}

function DeviceApprovalForm() {
  // Pre-fill from `?user_code=` via useSearchParams — the
  // verification_uri_complete shortcut sends the user here with
  // the code already in the URL. Computing the initial state from
  // the URL avoids the cascading-render anti-pattern of writing
  // setState inside useEffect (react-hooks/set-state-in-effect).
  const searchParams = useSearchParams();
  const initialUserCode = (searchParams?.get("user_code") || "").toUpperCase();
  const [userCode, setUserCode] = useState(initialUserCode);
  const [state, setState] = useState<ApprovalState>({
    status: "idle",
    message: "",
  });

  async function post(action: "approve" | "deny") {
    if (!userCode) {
      setState({
        status: "error",
        message: "Enter the code from your terminal.",
      });
      return;
    }
    setState({ status: "submitting", message: "" });
    try {
      const resp = await fetch(`/api/oauth/device/${action}`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        credentials: "include",
        body: JSON.stringify({ user_code: userCode }),
      });
      if (resp.status === 401) {
        setState({ status: "signed-out", message: "Your session has ended." });
        return;
      }
      if (!resp.ok) {
        setState({
          status: "error",
          message: decisionErrorMessage(
            resp.status,
            await resp.json().catch(() => null),
          ),
        });
        return;
      }
      if (!isDecisionRecorded(action, await resp.json().catch(() => null))) {
        setState({
          status: "error",
          message: "The server did not confirm the decision. Try again.",
        });
        return;
      }
      setState({
        status: action === "approve" ? "approved" : "denied",
        message:
          action === "approve"
            ? "Device approved. Return to your terminal — `atlas login` will complete shortly."
            : "Device denied. You can close this tab.",
      });
    } catch (err) {
      setState({
        status: "error",
        message: `Network error: ${
          err instanceof Error ? err.message : String(err)
        }`,
      });
    }
  }

  const disabled =
    state.status === "submitting" ||
    state.status === "approved" ||
    state.status === "denied";
  const failed = state.status === "error" || state.status === "signed-out";

  return (
    <main
      style={{
        maxWidth: "32rem",
        margin: "4rem auto",
        padding: "2rem",
        fontFamily: "system-ui, sans-serif",
      }}
    >
      <h1 style={{ fontSize: "1.5rem", marginBottom: "1rem" }}>
        Approve device sign-in
      </h1>
      <p style={{ color: "#555", marginBottom: "1.5rem" }}>
        A command-line tool is requesting permission to act on your behalf.
        Confirm the code below matches the one shown in your terminal, then
        click <strong>Approve</strong>. If you did not start this sign-in
        yourself, click <strong>Deny</strong>, even if someone sent you this
        link.
      </p>

      <label
        htmlFor="user-code-input"
        style={{ display: "block", marginBottom: "0.5rem", fontWeight: 600 }}
      >
        Device code
      </label>
      <input
        id="user-code-input"
        type="text"
        value={userCode}
        onChange={(e) => setUserCode(e.target.value.toUpperCase())}
        placeholder="ABCD-2345"
        disabled={disabled}
        style={{
          width: "100%",
          padding: "0.75rem",
          fontSize: "1.25rem",
          fontFamily: "monospace",
          letterSpacing: "0.1em",
          border: "1px solid #ccc",
          borderRadius: "0.375rem",
          marginBottom: "1.5rem",
        }}
      />

      <div style={{ display: "flex", gap: "0.75rem" }}>
        <button
          type="button"
          onClick={() => post("approve")}
          disabled={disabled || !userCode}
          style={{
            flex: 1,
            padding: "0.75rem",
            fontSize: "1rem",
            fontWeight: 600,
            background: disabled ? "#ccc" : "#0d9488",
            color: "white",
            border: 0,
            borderRadius: "0.375rem",
            cursor: disabled ? "not-allowed" : "pointer",
          }}
        >
          Approve
        </button>
        <button
          type="button"
          onClick={() => post("deny")}
          disabled={disabled || !userCode}
          style={{
            flex: 1,
            padding: "0.75rem",
            fontSize: "1rem",
            fontWeight: 600,
            background: "transparent",
            color: "#dc2626",
            border: "1px solid #dc2626",
            borderRadius: "0.375rem",
            cursor: disabled ? "not-allowed" : "pointer",
          }}
        >
          Deny
        </button>
      </div>

      {state.message ? (
        <p
          style={{
            marginTop: "1.5rem",
            padding: "0.75rem",
            background: failed ? "#fef2f2" : "#f0fdf4",
            border: `1px solid ${failed ? "#fecaca" : "#bbf7d0"}`,
            borderRadius: "0.375rem",
            color: failed ? "#991b1b" : "#166534",
          }}
        >
          {state.message}
          {state.status === "signed-out" ? (
            <>
              {" "}
              <a
                href={deviceSignInURL(userCode)}
                style={{ textDecoration: "underline" }}
              >
                Sign in again
              </a>
            </>
          ) : null}
        </p>
      ) : null}
    </main>
  );
}
