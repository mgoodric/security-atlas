// #3221 — said when a link or saved view names a framework that is not
// loaded, so a list showing every framework is not read as a filtered one.

import { Alert, AlertDescription } from "@/components/ui/alert";

export function UnknownFrameworkNotice({ value }: { value: string }) {
  return (
    <Alert className="mb-3" data-testid="unknown-framework-notice">
      <AlertDescription>
        No loaded framework matches &ldquo;{value}&rdquo;. Showing all
        frameworks.
      </AlertDescription>
    </Alert>
  );
}
