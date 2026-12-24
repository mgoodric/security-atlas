import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, statSync } from "node:fs";
import { chmodSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { describe, expect, test } from "vitest";

import {
  claudeCodeCommand,
  claudeDesktopConfig,
  SAVE_KEY_COMMAND,
} from "./assistant-config";

describe("assistant client configuration", () => {
  test("no command carries the key", () => {
    // Neither command takes the key as input, so it cannot appear in one.
    expect(claudeCodeCommand.length).toBe(1);
    const command = claudeCodeCommand("http://localhost:3000");
    expect(command).toContain("--api-key-file");
    expect(command).not.toContain("--env");
    expect(SAVE_KEY_COMMAND).toContain("read -rs KEY");
    expect(SAVE_KEY_COMMAND).toContain("umask 077");
  });

  test("saving over a readable key file leaves it readable by its owner only", () => {
    const home = mkdtempSync(join(tmpdir(), "assistant-key-"));
    try {
      const file = join(home, ".config/atlas/assistant-key");
      mkdirSync(join(home, ".config/atlas"), { recursive: true });
      writeFileSync(file, "old\n");
      chmodSync(file, 0o644);
      execFileSync("bash", ["-c", SAVE_KEY_COMMAND], {
        env: { ...process.env, HOME: home, BASH_ENV: "" },
        input: "new-key\n",
      });
      expect(statSync(file).mode & 0o777).toBe(0o600);
      expect(readFileSync(file, "utf8")).toBe("new-key\n");
    } finally {
      rmSync(home, { recursive: true, force: true });
    }
  });

  test("Claude Desktop gets the key in the environment, not in args", () => {
    const config = JSON.parse(
      claudeDesktopConfig("https://atlas.example.com", "the-key"),
    );
    const server = config.mcpServers["security-atlas"];
    expect(server.env).toEqual({
      ATLAS_BASE_URL: "https://atlas.example.com",
      ATLAS_API_KEY: "the-key",
    });
    expect(server.args).toBeUndefined();
  });
});
