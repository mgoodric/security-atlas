"use client";

// The one OSCAL export action, used by each frozen row of the audit-periods
// list and by the period page. It fetches the bundle and saves it; on a
// refusal it saves nothing and says why, inline and in a toast.

import { useMutation } from "@tanstack/react-query";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { useToast } from "@/components/ui/toast";
import { fetchOscalBundle, type AuditPeriod } from "@/lib/api/audit-periods";

import {
  OSCAL_EXPORT_DOWNLOAD_LABEL,
  oscalExportDownloadFilename,
  oscalExportErrorMessage,
} from "./oscal-export";

export function OscalExportButton({
  period,
  size,
  testId,
  describedBy,
}: {
  period: AuditPeriod;
  size?: "sm";
  /** The button's test id; the failure text is `<testId>-unavailable`. */
  testId: string;
  /** Id of the text that says which period, where the page has many. */
  describedBy?: string;
}) {
  const { toast } = useToast();
  const [failure, setFailure] = useState<string | null>(null);
  const exportQ = useMutation({
    mutationFn: () => fetchOscalBundle(period.id),
    onSuccess: (blob) => {
      setFailure(null);
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = oscalExportDownloadFilename(period.id, period.frozen_at);
      document.body.appendChild(a);
      a.click();
      a.remove();
      // Let the click's download start before the URL goes away.
      setTimeout(() => URL.revokeObjectURL(url), 0);
    },
    onError: (err) => {
      const msg = oscalExportErrorMessage(err);
      setFailure(msg);
      toast(msg);
    },
  });
  return (
    <div className="flex flex-col items-start gap-2">
      <Button
        type="button"
        variant="outline"
        size={size}
        onClick={() => exportQ.mutate()}
        disabled={exportQ.isPending}
        // Stays focusable while exporting, so keyboard focus isn't lost.
        focusableWhenDisabled
        className="aria-disabled:opacity-50"
        aria-describedby={describedBy}
        data-testid={testId}
      >
        {exportQ.isPending ? "Exporting…" : OSCAL_EXPORT_DOWNLOAD_LABEL}
      </Button>
      {failure ? (
        // whitespace-normal: a table cell is nowrap.
        <p
          className="max-w-xs whitespace-normal text-sm text-muted-foreground"
          data-testid={`${testId}-unavailable`}
        >
          {failure}
        </p>
      ) : null}
    </div>
  );
}
