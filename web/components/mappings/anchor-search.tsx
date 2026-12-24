"use client";

// The SCF anchor picker of the remap review page (#1778, #3329): search one
// release by code or title and pick a result. The control cards and the
// mapping rows share it.

import { useQuery } from "@tanstack/react-query";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { searchAnchors } from "@/lib/api/remap";

export function AnchorSearch({
  release,
  chosen,
  onChoose,
}: {
  release: string;
  chosen: string;
  onChoose: (code: string) => void;
}) {
  const [q, setQ] = useState("");
  const [submittedQ, setSubmittedQ] = useState("");
  const searchQ = useQuery({
    queryKey: ["scf-anchor-search", release, submittedQ],
    queryFn: () => searchAnchors(release, submittedQ),
    enabled: submittedQ.length >= 2,
  });

  return (
    <div className="space-y-2">
      <form
        className="flex gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          setSubmittedQ(q.trim());
        }}
      >
        <Input
          value={q}
          onChange={(e) => setQ(e.target.value)}
          placeholder={`Search ${release} by code or title`}
          aria-label="Search anchors"
          data-testid="remap-anchor-search"
        />
        <Button type="submit" variant="outline" size="sm">
          Search
        </Button>
      </form>
      {searchQ.isError ? (
        <p className="text-xs text-destructive">
          {(searchQ.error as Error).message}
        </p>
      ) : null}
      {searchQ.data ? (
        <ul className="space-y-1" data-testid="remap-anchor-results">
          {searchQ.data.anchors.length === 0 ? (
            <li className="text-xs text-muted-foreground">No matches.</li>
          ) : (
            searchQ.data.anchors.map((a) => (
              <li key={a.scf_id}>
                <button
                  type="button"
                  className="text-left text-sm hover:underline"
                  data-testid="remap-anchor-result"
                  onClick={() => onChoose(a.scf_id)}
                >
                  <span className="font-mono text-xs font-semibold">
                    {a.scf_id}
                  </span>{" "}
                  {a.name}
                </button>
              </li>
            ))
          )}
        </ul>
      ) : null}
      <p className="text-sm" data-testid="remap-chosen">
        {chosen ? (
          <>
            Re-anchor on{" "}
            <span className="font-mono font-semibold">{chosen}</span>
          </>
        ) : (
          <span className="text-muted-foreground">No anchor chosen.</span>
        )}
      </p>
    </div>
  );
}
