import type { NextConfig } from "next";

// /v1/*, /health, /metrics and /oauth/token are forwarded to atlas by
// web/proxy.ts, not by `rewrites()` here: a rewrite destination is fixed
// when the image is built (#2024).

const nextConfig: NextConfig = {
  // `next dev` writes a web/AGENTS.md when it detects an AI agent. The
  // repo-root AGENTS.md is the canonical agent context; a second copy
  // here would drift and dirty the tree (#3130).
  agentRules: false,
  // Slice 037: emit a self-contained `.next/standalone` server bundle so
  // web.Dockerfile's runtime stage ships only the traced production
  // dependencies (a few MB) instead of the full node_modules tree. The
  // docker-compose self-host bundle runs `node server.js` from that
  // output.
  output: "standalone",

  // #2143 — module help files (`web/help/modules/*.md`) import as their
  // text, so the help is bundled at build time from the same file the
  // docs site publishes. See `lib/help/modules.ts`.
  turbopack: {
    rules: {
      "*.md": { type: "raw" },
    },
  },
};

export default nextConfig;
