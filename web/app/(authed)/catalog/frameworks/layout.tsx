// #3219 — page title for /catalog/frameworks; the page is a client component.

import type { Metadata } from "next";
import { pageTitle } from "@/lib/page-titles";

export const metadata: Metadata = {
  title: pageTitle("/catalog/frameworks"),
};

export default function FrameworksLayout({
  children,
}: {
  children: React.ReactNode;
}) {
  return children;
}
