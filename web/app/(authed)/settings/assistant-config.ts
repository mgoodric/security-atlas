// #3224 — the client configuration shown with a new assistant key.
//
// The key reaches atlas-mcp through a file or an environment variable, never
// a command-line argument, which any process on the machine can read.

export const MCP_BINARY = "/usr/local/bin/atlas-mcp";

const KEY_FILE = "~/.config/atlas/assistant-key";

/** Saves the key to a file only its owner can read. The key is pasted at a
 * silent prompt, so it stays out of shell history and the process list. */
export const SAVE_KEY_COMMAND = `(umask 077; mkdir -p ~/.config/atlas; touch ${KEY_FILE}; chmod 600 ${KEY_FILE}; read -rs KEY; printf '%s\\n' "$KEY" > ${KEY_FILE})`;

export function claudeCodeCommand(baseURL: string): string {
  return `claude mcp add --scope user security-atlas -- ${MCP_BINARY} --base-url ${baseURL} --api-key-file "$HOME/.config/atlas/assistant-key"`;
}

export function claudeDesktopConfig(baseURL: string, key: string): string {
  return JSON.stringify(
    {
      mcpServers: {
        "security-atlas": {
          command: MCP_BINARY,
          env: { ATLAS_BASE_URL: baseURL, ATLAS_API_KEY: key },
        },
      },
    },
    null,
    2,
  );
}
