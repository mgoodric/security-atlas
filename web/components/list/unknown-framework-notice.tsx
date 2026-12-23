// #3221 — said when a link or saved view names a framework that is not
// loaded, so a list showing every framework is not read as a filtered one.

import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";

export function UnknownFrameworkNotice({
  value,
  onClear,
}: {
  value: string;
  onClear: () => void;
}) {
  return (
    <Alert className="mb-3" data-testid="unknown-framework-notice">
      <AlertDescription>
        No loaded framework matches &ldquo;{value}&rdquo;. Showing all
        frameworks.{" "}
        <Button
          variant="link"
          size="sm"
          className="h-auto p-0"
          onClick={onClear}
        >
          Clear the framework filter
        </Button>
      </AlertDescription>
    </Alert>
  );
}
