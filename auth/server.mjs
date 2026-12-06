import { AsyncLocalStorage } from "node:async_hooks";
import { createHash, timingSafeEqual } from "node:crypto";
import { createServer } from "node:http";
import { betterAuth } from "better-auth";
import { toNodeHandler } from "better-auth/node";
import { genericOAuth } from "better-auth/plugins/generic-oauth";
import { decodeJwt } from "jose";
import { Pool } from "pg";
import { profileRole } from "./roles.mjs";

function required(name) {
  const value = process.env[name]?.trim();
  if (!value) throw new Error(name + " is required");
  return value;
}

function endpoint(value) {
  const url = new URL(value);
  const local = ["localhost", "127.0.0.1", "[::1]"].includes(url.hostname);
  if ((url.protocol !== "https:" && !(url.protocol === "http:" && local)) ||
    url.username || url.password || url.hash) {
    throw new Error("OIDC and public URLs must use HTTPS or loopback HTTP");
  }
  return url;
}

const providerId = "unique";
const publicOrigin = endpoint(required("WEB_PUBLIC_ORIGIN")).origin;
const issuer = required("UNIQUE_OIDC_ISSUER");
endpoint(issuer);
const discoveryUrl = endpoint(process.env.UNIQUE_OIDC_DISCOVERY_URL ||
  issuer.replace(/\/$/, "") + "/.well-known/openid-configuration").href;
const clientId = required("UNIQUE_OIDC_CLIENT_ID");
const clientSecret = required("UNIQUE_OIDC_CLIENT_SECRET");
const adminRole = required("UNIQUE_OIDC_ADMIN_ROLE");
const userRole = required("UNIQUE_OIDC_USER_ROLE");
const tokenMethod = process.env.UNIQUE_OIDC_TOKEN_AUTH || "client_secret_basic";
const scopes = [...new Set(["openid", ...(process.env.UNIQUE_OIDC_EXTRA_SCOPES || "").split(/\s+/).filter(Boolean)])];
const authSecret = required("BETTER_AUTH_SECRET");
const internalKey = required("INTERNAL_API_KEY");
const rawSessionSeconds = process.env.AUTH_SESSION_SECONDS ?? "28800";
const sessionSeconds = Number(rawSessionSeconds);
if (!/^\d+$/.test(rawSessionSeconds) || !Number.isSafeInteger(sessionSeconds) || sessionSeconds <= 0) {
  throw new Error("AUTH_SESSION_SECONDS must be a positive safe integer");
}
if (adminRole === userRole) throw new Error("Configure distinct UniQUE role IDs");
if (!["client_secret_basic", "client_secret_post"].includes(tokenMethod)) {
  throw new Error("UNIQUE_OIDC_TOKEN_AUTH is invalid");
}
if (authSecret.length < 32 || internalKey.length < 32 || authSecret === internalKey) {
  throw new Error("Configure two independent secrets of at least 32 characters");
}

let settledUserInfoURL;
async function userInfoURL(signal) {
  if (settledUserInfoURL) return settledUserInfoURL;
  const response = await fetch(discoveryUrl, {
    signal, redirect: "error", cache: "no-store",
  });
  if (!response.ok) throw new Error("OIDC discovery unavailable");
  const meta = await response.json();
  if (meta.issuer !== issuer) throw new Error("OIDC issuer mismatch");
  settledUserInfoURL = endpoint(process.env.UNIQUE_OIDC_USERINFO_URL ||
    meta.userinfo_endpoint || issuer.replace(/\/$/, "") + "/userinfo").href;
  return settledUserInfoURL;
}

async function verifiedProfile(accessToken, subject, signal = AbortSignal.timeout(6000)) {
  if (!accessToken) return null;
  const response = await fetch(await userInfoURL(signal), {
    headers: { authorization: "Bearer " + accessToken, accept: "application/json" },
    signal, redirect: "error", cache: "no-store",
  });
  if (response.status === 401 || response.status === 403) return null;
  if (!response.ok) throw new Error("UserInfo unavailable");
  const profile = await response.json();
  const role = profileRole(profile, subject, adminRole, userRole);
  if (!role) return null;
  const label = [profile.name, profile.preferred_username, subject].find(
    value => typeof value === "string" && value.trim(),
  );
  return { role, name: label.replace(/[\u0000-\u001f\u007f]/g, "").slice(0, 160) || subject };
}

const db = new Pool({
  connectionString: required("AUTH_DATABASE_URL"),
  max: 12, connectionTimeoutMillis: 2500, query_timeout: 3000,
});
db.on("error", () => console.error("Auth database connection failed"));

const callbackDiagnostics = new Set([
  "State not found",
  "OAuth issuer mismatch",
  "Failed to validate authorization code",
  'Provider "unique": id_token failed verification against the discovery JWKS or expected nonce',
  "Unable to get user info",
]);

const accountKey = sub => JSON.stringify([issuer, sub]);
// Better Auth 1.7 does not forward the access-token request signal to its OAuth
// fetch. Scope the deadline to those fetches so it also covers reading the body.
const oauthDeadline = new AsyncLocalStorage();
const fetchHTTP = globalThis.fetch;
globalThis.fetch = (input, options) => {
  const deadline = oauthDeadline.getStore();
  if (!deadline) return fetchHTTP(input, options);
  const signal = options?.signal ?? (input instanceof Request ? input.signal : null);
  return fetchHTTP(input, { ...options, signal: signal ? AbortSignal.any([deadline, signal]) : deadline });
};

function withOAuthDeadline(action) {
  const signal = AbortSignal.timeout(4000);
  return oauthDeadline.run(signal, () => action(signal));
}

const auth = withOAuthDeadline(() => betterAuth({
  appName: "仮想基盤ポータル",
  baseURL: publicOrigin,
  secret: authSecret,
  database: db,
  trustedOrigins: [publicOrigin],
  telemetry: { enabled: false },
  logger: {
    level: "error",
    log: (_level, message) => {
      // Log known failure stages without the library's attached request data.
      console.error(callbackDiagnostics.has(message) ? `Better Auth: ${message}` : "Better Auth request failed");
    },
  },
  advanced: { cookiePrefix: "proxmox-webui", useSecureCookies: publicOrigin.startsWith("https:") },
  emailAndPassword: { enabled: false },
  user: { modelName: "portal_auth_user" },
  session: {
    modelName: "portal_auth_session",
    expiresIn: sessionSeconds,
    disableSessionRefresh: true,
    cookieCache: { enabled: false },
  },
  verification: { modelName: "portal_auth_verification" },
  account: {
    modelName: "portal_auth_account",
    accountLinking: { enabled: false },
    encryptOAuthTokens: true,
    storeAccountCookie: false,
  },
  plugins: [genericOAuth({
    config: [{
      providerId, discoveryUrl, clientId, clientSecret,
      requireIdTokenVerification: true,
      tokenEndpointAuth: { method: tokenMethod },
      scopes, pkce: true, overrideUserInfo: true, disableProviderLogout: true,
      accountSubject: ({ profile }) => accountKey(profile.sub),
      async getUserInfo(tokens) {
        if (!tokens.idToken) return null;
        try {
          // Generic OAuth verifies the signature, issuer, audience, expiry and callback
          // nonce before invoking getUserInfo. Require our configured issuer as well.
          const { iss, sub } = decodeJwt(tokens.idToken);
          if (iss !== issuer || typeof sub !== "string" || !sub.trim() ||
            sub.length > 255 || /[\u0000-\u001f\u007f]/.test(sub)) return null;
          const profile = await verifiedProfile(tokens.accessToken, sub);
          if (!profile) {
            console.warn("UniQUE sign-in: UserInfo did not confirm the subject and an allowed role");
            return null;
          }
          const digest = createHash("sha256").update(accountKey(sub)).digest("hex");
          return { id: sub, sub, name: profile.name, email: digest + "@oidc.invalid", emailVerified: false };
        } catch {
          console.warn("UniQUE sign-in: ID token claims or UserInfo could not be read");
          return null;
        }
      },
    }]
  })],
  onAPIError: { errorURL: publicOrigin + "/?loginError=true" },
}));

const authHandler = toNodeHandler(auth);
const secureCompare = (left, right) =>
  timingSafeEqual(createHash("sha256").update(left).digest(), createHash("sha256").update(right).digest());

function json(res, status, data) {
  res.writeHead(status, { "content-type": "application/json", "cache-control": "no-store" });
  res.end(JSON.stringify(data));
}

const tokenRequests = new Map();
let discoveryRecovery;
let nextDiscoveryAttempt = 0;

function recoverProvider(context) {
  if (discoveryRecovery || Date.now() < nextDiscoveryAttempt) return;
  const plugin = auth.options.plugins.find(plugin => plugin.id === "generic-oauth");
  discoveryRecovery = withOAuthDeadline(() => plugin.init(context)).then(({ context: discovered }) => {
    const provider = discovered.socialProviders.find(provider => provider.id === providerId);
    if (provider && !context.socialProviders.some(provider => provider.id === providerId)) {
      context.socialProviders.unshift(provider);
      context.genericOAuthPendingDiscovery?.delete(providerId);
    }
  }).catch(() => {
    console.warn("UniQUE discovery retry failed");
  }).finally(() => {
    nextDiscoveryAttempt = Date.now() + 1000;
    discoveryRecovery = undefined;
  });
}

async function accessToken(headers, accountID) {
  const context = await auth.$context;
  if (!context.socialProviders.some(provider => provider.id === providerId)) {
    recoverProvider(context);
    throw new Error("UniQUE provider discovery pending");
  }
  if (tokenRequests.has(accountID)) return tokenRequests.get(accountID);
  const call = withOAuthDeadline(async signal => {
    try {
      return await auth.api.getAccessToken({ headers, body: { accountId: accountID } });
    } catch (error) {
      // The account route wraps refresh errors as a 400.
      if (signal.aborted) throw signal.reason;
      throw error;
    }
  });
  tokenRequests.set(accountID, call);
  try {
    return await call;
  } finally {
    tokenRequests.delete(accountID);
  }
}

async function introspect(req, res) {
  if (!secureCompare(req.headers.authorization || "", "Bearer " + internalKey)) {
    return json(res, 404, {});
  }
  const signal = AbortSignal.timeout(6000);
  let abort;
  const deadline = new Promise((_, reject) => {
    abort = () => reject(signal.reason);
    signal.addEventListener("abort", abort, { once: true });
  });
  try {
    const [status, data] = await Promise.race([sessionProfile(req, signal), deadline]);
    return json(res, status, data);
  } finally {
    signal.removeEventListener("abort", abort);
  }
}

async function sessionProfile(req, signal) {
  const headers = new Headers({ cookie: req.headers.cookie || "" });
  const session = await auth.api.getSession({ headers, query: { disableCookieCache: true } });
  signal.throwIfAborted();
  if (!session || new Date(session.session.expiresAt) <= new Date()) return [401, {}];
  const accounts = await db.query(`SELECT id, "accountId" FROM portal_auth_account
    WHERE "userId" = $1 AND "providerId" = $2 LIMIT 2`, [session.user.id, providerId]);
  signal.throwIfAborted();
  if (accounts.rows.length !== 1) return [403, {}];
  const account = accounts.rows[0];
  const [accountIssuer, subject] = JSON.parse(account.accountId);
  if (accountIssuer !== issuer || typeof subject !== "string" || !subject) return [403, {}];
  let token;
  try {
    token = await accessToken(headers, account.id);
  } catch (error) {
    if (error.statusCode === 400 || error.statusCode === 401 || error.statusCode === 403) {
      return [403, {}];
    }
    throw error;
  }
  signal.throwIfAborted();
  const profile = await verifiedProfile(token?.accessToken, subject, signal);
  if (!profile) return [403, {}];
  return [200, {
    issuer, subject, ...profile, sessionId: session.session.id, expiresAt: session.session.expiresAt,
  }];
}

const server = createServer(async (req, res) => {
  const path = req.url?.split("?", 1)[0];
  try {
    if (req.method === "GET" && path === "/healthz") {
      await db.query("SELECT 1 FROM portal_auth_user LIMIT 1");
      return json(res, 200, { ok: true });
    }
    if (req.method === "GET" && path === "/internal/session") return await introspect(req, res);
    if (req.method === "GET" && path === "/api/auth/callback/unique") {
      return await authHandler(req, res);
    }
    if (req.method === "POST" && req.headers.origin === publicOrigin &&
      ["/api/auth/sign-in/social", "/api/auth/sign-out"].includes(path)) {
      return await authHandler(req, res);
    }
    return json(res, 404, {});
  } catch {
    if (!res.headersSent) return json(res, 503, {});
    res.destroy();
  }
});
server.requestTimeout = 12_000;
server.headersTimeout = 8_000;
server.listen(Number(process.env.AUTH_PORT || 3001), process.env.AUTH_HOST || "127.0.0.1",
  () => console.info("Auth service listening"));
