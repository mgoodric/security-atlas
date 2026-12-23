// #3215 — document title for /controls/unmapped. `controls/layout.tsx` sets
// a plain string title, which stops the root template reaching this segment,
// so the suffix is spelled out here.

import type { Metadata } from "next";

import { pageTitle } from "@/lib/page-titles";

export const metadata: Metadata = {
  title: { absolute: `${pageTitle("/controls/unmapped")} · security-atlas` },
};

export default function UnmappedControlsLayout({
  children,
}: {
  children: React.ReactNode;
}) {
  return children;
}
