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
