import type { Metadata } from "next";

import { pageTitle } from "@/lib/page-titles";

export const metadata: Metadata = {
  title: pageTitle("/controls/unmapped"),
};

export default function UnmappedControlsLayout({
  children,
}: {
  children: React.ReactNode;
}) {
  return children;
}
