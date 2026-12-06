import "@tanstack/react-start/server-only";
import { createHash } from "node:crypto";
import { betterAuth } from "better-auth";
import { genericOAuth } from "better-auth/plugins/generic-oauth";
import { decodeJwt } from "jose";
import { Pool } from "pg";
import { config } from "./config.server";
import { hasRole, maxSessionSeconds, sessionDeadline } from "./policy";

const providerId = "unique";
type Provider = NonNullable<ReturnType<typeof config>["provider"]>;

async function authorizedProfile(
  provider: Provider,
  idToken?: string,
  accessToken?: string,
) {
  if (!idToken) return null;
  try {
    // Better Auth 1.7 verifies the discovery JWKS, audience and callback nonce
    // before invoking getUserInfo. Require the configured issuer and an ID token.
    const claims = decodeJwt(idToken);
    const sub = claims.sub;
    if (claims.iss !== provider.issuer || !sub || sub.length > 255) return null;

    let profile: Record<string, unknown> = claims;
    if (provider.roleSource === "userinfo") {
      if (!accessToken) return null;
      const response = await fetch(provider.userInfoUrl, {
        method: "GET",
        headers: {
          Authorization: `Bearer ${accessToken}`,
          Accept: "application/json",
        },
        signal: AbortSignal.timeout(8000),
        redirect: "error",
        cache: "no-store",
      });
      if (!response.ok) return null;
      const data: unknown = await response.json();
      if (
        typeof data !== "object" ||
        data === null ||
        !("sub" in data) ||
        data.sub !== sub
      )
        return null;
      profile = data as Record<string, unknown>;
    }

    // UniQUE publishes role custom IDs in a string array.
    if (provider.rolePointer === "/roles" && !Array.isArray(profile.roles))
      return null;
    if (!hasRole(profile, provider.rolePointer, provider.requiredRole))
      return null;

    const label =
      typeof profile.name === "string" ? profile.name.slice(0, 160) : sub;
    const localID = createHash("sha256")
      .update(provider.issuer)
      .update("\0")
      .update(sub)
      .digest("hex");
    return {
      id: sub,
      sub,
      name: label,
      email: `${localID}@oidc.invalid`,
      emailVerified: false,
    };
  } catch {
    return null;
  }
}

function buildAuth() {
  const env = config();
  const db = new Pool({
    connectionString: env.databaseURL,
    max: 6,
    connectionTimeoutMillis: 5000,
    query_timeout: 5000,
  });
  db.on("error", () => console.error("Idle Web database connection failed"));
  const provider = env.provider;
  const auth = betterAuth({
    appName: "Proxmox Quota",
    telemetry: { enabled: false },
    baseURL: env.publicOrigin,
    secret: env.authSecret,
    database: db,
    trustedOrigins: [env.publicOrigin],
    advanced: {
      cookiePrefix: "proxmox-quota",
      useSecureCookies: env.publicOrigin.startsWith("https:"),
    },
    emailAndPassword: { enabled: false },
    session: {
      expiresIn: maxSessionSeconds,
      disableSessionRefresh: true,
      cookieCache: { enabled: false },
      additionalFields: {
        oidcIssuer: { type: "string", required: false, input: false },
      },
    },
    databaseHooks: {
      session: {
        create: {
          before: async (session) =>
            provider
              ? { data: { ...session, oidcIssuer: provider.issuer } }
              : false,
        },
      },
    },
    account: { accountLinking: { enabled: false }, encryptOAuthTokens: true },
    plugins: provider
      ? [
          genericOAuth({
            config: [
              {
                providerId,
                clientId: provider.clientId,
                clientSecret: provider.clientSecret,
                tokenEndpointAuth: { method: provider.tokenMethod },
                discoveryUrl: provider.discoveryUrl,
                requireIdTokenVerification: true,
                scopes: provider.scopes,
                pkce: true,
                prompt: "login",
                overrideUserInfo: true,
                getUserInfo: (tokens) =>
                  authorizedProfile(
                    provider,
                    tokens.idToken,
                    tokens.accessToken,
                  ),
              },
            ],
          }),
        ]
      : [],
    onAPIError: { errorURL: env.publicOrigin + "/?loginError=true" },
  });
  return { auth, db };
}

let instance: ReturnType<typeof buildAuth> | undefined;
export function authRuntime() {
  return (instance ??= buildAuth());
}

export async function administrator(headers: Headers) {
  const { provider } = config();
  if (!provider) return null;

  const { auth, db } = authRuntime();
  const session = await auth.api.getSession({
    headers,
    query: { disableCookieCache: true },
  });
  if (!session || session.session.oidcIssuer !== provider.issuer) return null;
  const deadline = sessionDeadline(
    session.session.createdAt,
    session.session.expiresAt,
    Date.now(),
  );
  if (!deadline) return null;

  const account = await db.query<{ subject: string }>(
    'SELECT "accountId" AS subject FROM "account" WHERE "userId"=$1 AND "providerId"=$2 LIMIT 2',
    [session.user.id, providerId],
  );
  const subject = account.rows[0]?.subject;
  if (account.rowCount !== 1 || !subject || Date.now() >= deadline) return null;

  return {
    name: session.user.name,
    issuer: provider.issuer,
    subject,
    sessionId: session.session.id,
    deadline,
  };
}

export async function handleAuth(request: Request, route: string) {
  const env = config();
  const { auth } = authRuntime();
  if (request.method === "GET" && route === "callback/unique" && env.provider) {
    return auth.handler(request);
  }
  if (
    request.method !== "POST" ||
    request.headers.get("origin") !== env.publicOrigin
  ) {
    return new Response(null, { status: 404 });
  }
  if (route === "sign-out") return auth.handler(request);
  if (route !== "sign-in/social" || !env.provider) {
    return Response.json(
      { error: "UniQUE OIDC の接続情報を設定してください" },
      { status: 503 },
    );
  }
  const headers = new Headers(request.headers);
  headers.set("content-type", "application/json");
  headers.delete("content-length");
  const body = JSON.stringify({
    provider: providerId,
    callbackURL: env.publicOrigin + "/",
    errorCallbackURL: env.publicOrigin + "/?loginError=true",
    disableRedirect: true,
  });
  // Construct the entire sign-in input on the server, including the provider and callback.
  return auth.handler(
    new Request(request.url, { method: "POST", headers, body }),
  );
}
