import type { Metadata } from "next";

import { pageTitle } from "@/lib/page-titles";

// `board-packs/layout.tsx` sets a plain string title, which stops the root
// template reaching this segment, so the suffix is spelled out here.
export const metadata: Metadata = {
  title: {
    absolute: `${pageTitle("/board-packs/narrative")} · security-atlas`,
  },
};

export default function BoardNarrativeLayout({
  children,
}: {
  children: React.ReactNode;
}) {
  return children;
}
