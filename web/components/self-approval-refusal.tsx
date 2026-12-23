"use client";

// #3210 — the notice for an approval refused because the approver is the
// requester (ADR 0024). The platform marks that refusal with
// `code: "self_approval"`; this says a second person is needed, names the
// setting that lifts the rule, and links an admin to it.

import { useQuery } from "@tanstack/react-query";
import Link from "next/link";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { APIError } from "@/lib/api/base";
import { showTenantChrome, useTenancy } from "@/lib/tenancy";

export function isSelfApprovalRefusal(err: unknown): err is APIError {
  return err instanceof APIError && err.code === "self_approval";
}

// Who may change the setting: a tenant admin or a super admin, the gate of
// PATCH /v1/tenants/{id}. Fail-closed: a failed read shows no link.
async function fetchCanAdminister(): Promise<boolean> {
  const res = await fetch("/api/admin/me", { cache: "no-store" });
  if (!res.ok) return false;
  const body = (await res.json()) as {
    is_admin?: unknown;
    is_tenant_admin?: unknown;
  };
  return body.is_admin === true || body.is_tenant_admin === true;
}

export function SelfApprovalRefusal({ message }: { message: string }) {
  const canAdminister = useQuery({
    queryKey: ["can-administer-tenant"],
    queryFn: fetchCanAdminister,
  });
  const section = showTenantChrome(useTenancy()) ? "Tenant" : "Organisation";

  return (
    <Alert variant="destructive" data-testid="self-approval-refusal">
      <AlertTitle>A second person needs to approve this</AlertTitle>
      <AlertDescription>
        <p>{message}</p>
        <p>
          Ask another approver. A team of one can turn on{" "}
          <strong>Allow self-approval</strong> in Settings › {section}
          {canAdminister.data === true ? (
            <>
              {": "}
              <Link
                href="/settings#tenant"
                data-testid="self-approval-settings"
              >
                open the setting
              </Link>
              .
            </>
          ) : (
            "; an admin can change it."
          )}
        </p>
      </AlertDescription>
    </Alert>
  );
}
