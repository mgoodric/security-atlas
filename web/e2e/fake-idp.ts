// A made-up identity provider for the SSO sign-in spec (#3335): discovery,
// JWKS, an authorize endpoint that signs the one user in at once, and a
// token endpoint that checks the PKCE verifier and returns an RS256 ID token.

import {
  createHash,
  createSign,
  generateKeyPairSync,
  randomUUID,
} from "node:crypto";
import { createServer } from "node:http";

export type FakeIdP = { issuer: string; close: () => void };

function b64(value: unknown): string {
  return Buffer.from(JSON.stringify(value)).toString("base64url");
}

export async function startFakeIdP(user: {
  sub: string;
  email: string;
  name: string;
}): Promise<FakeIdP> {
  const { publicKey, privateKey } = generateKeyPairSync("rsa", {
    modulusLength: 2048,
  });
  const jwk = {
    ...publicKey.export({ format: "jwk" }),
    kid: "e2e",
    alg: "RS256",
    use: "sig",
  };
  const codes = new Map<
    string,
    { nonce: string; challenge: string; clientId: string }
  >();
  let issuer = "";

  const server = createServer((req, res) => {
    const url = new URL(req.url ?? "/", issuer);
    const send = (body: unknown, status = 200) => {
      res.writeHead(status, { "Content-Type": "application/json" });
      res.end(JSON.stringify(body));
    };
    if (url.pathname === "/.well-known/openid-configuration") {
      return send({
        issuer,
        authorization_endpoint: `${issuer}/authorize`,
        token_endpoint: `${issuer}/token`,
        jwks_uri: `${issuer}/jwks`,
        response_types_supported: ["code"],
        subject_types_supported: ["public"],
        id_token_signing_alg_values_supported: ["RS256"],
      });
    }
    if (url.pathname === "/jwks") return send({ keys: [jwk] });
    if (url.pathname === "/authorize") {
      const q = url.searchParams;
      const code = randomUUID();
      codes.set(code, {
        nonce: q.get("nonce") ?? "",
        challenge: q.get("code_challenge") ?? "",
        clientId: q.get("client_id") ?? "",
      });
      const back = new URL(q.get("redirect_uri") ?? "");
      back.searchParams.set("code", code);
      back.searchParams.set("state", q.get("state") ?? "");
      res.writeHead(302, { Location: back.toString() });
      return res.end();
    }
    if (url.pathname === "/token" && req.method === "POST") {
      let raw = "";
      req.on("data", (chunk) => (raw += chunk));
      req.on("end", () => {
        const form = new URLSearchParams(raw);
        const grant = codes.get(form.get("code") ?? "");
        codes.delete(form.get("code") ?? "");
        const challenge = createHash("sha256")
          .update(form.get("code_verifier") ?? "")
          .digest("base64url");
        if (!grant || grant.challenge !== challenge) {
          return send({ error: "invalid_grant" }, 400);
        }
        const now = Math.floor(Date.now() / 1000);
        const unsigned = `${b64({
          alg: "RS256",
          kid: "e2e",
          typ: "JWT",
        })}.${b64({
          iss: issuer,
          aud: grant.clientId,
          sub: user.sub,
          email: user.email,
          email_verified: true,
          name: user.name,
          nonce: grant.nonce,
          iat: now,
          exp: now + 300,
        })}`;
        const signature = createSign("RSA-SHA256")
          .update(unsigned)
          .sign(privateKey, "base64url");
        send({
          access_token: "unused",
          token_type: "Bearer",
          id_token: `${unsigned}.${signature}`,
        });
      });
      return;
    }
    send({ error: "not_found" }, 404);
  });

  await new Promise<void>((resolve) =>
    server.listen(0, "127.0.0.1", () => resolve()),
  );
  const address = server.address();
  if (!address || typeof address === "string") throw new Error("no port");
  issuer = `http://127.0.0.1:${address.port}`;
  return { issuer, close: () => server.close() };
}
