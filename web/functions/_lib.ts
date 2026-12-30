/** The ledger: who a visitor is, what they have used, what they have left. */

export interface Env {
  DB: D1Database;
  VOQALIZE_SK: string;
  VOQALIZE_AGENT_ID: string;
  BRAIN_URL: string; // https base of the brain service
  USAGE_SECRET: string; // shared with the brain
  VISITOR_SALT: string;
  VOQALIZE_CONNECT_URL?: string; // tests only
  LIMIT_DIAGRAMS?: string;
  LIMIT_SECONDS?: string;
  LIMIT_GLOBAL_SECONDS?: string;
}

export const WINDOW = 24 * 60 * 60;
/** A session nobody picked up holds the visitor's slot for this long. */
export const PICKUP = 45;
/** Below this, a session is not worth starting. */
export const MIN_SESSION = 15;

export function limits(env: Env) {
  return {
    diagrams: Number(env.LIMIT_DIAGRAMS ?? 20),
    seconds: Number(env.LIMIT_SECONDS ?? 300),
    // Every visitor together, per 24 hours: the ceiling on what a day can cost.
    globalSeconds: Number(env.LIMIT_GLOBAL_SECONDS ?? 3600),
  };
}

export const now = () => Math.floor(Date.now() / 1000);

export const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json", "Cache-Control": "no-store" },
  });

/**
 * The network a request came from. An IPv6 customer is handed a whole /64 and
 * can change address inside it at will, so that prefix is the visitor; an IPv4
 * address is taken whole.
 */
export function network(ip: string): string {
  if (!ip.includes(":")) return ip;
  const [head, tail = ""] = ip.toLowerCase().split("::");
  const left = head ? head.split(":") : [];
  const right = tail ? tail.split(":") : [];
  const groups = ip.includes("::")
    ? [...left, ...Array(Math.max(0, 8 - left.length - right.length)).fill("0"), ...right]
    : left;
  return groups
    .slice(0, 4)
    .map((g) => g.replace(/^0+(?=.)/, ""))
    .join(":");
}

/**
 * The visitor, as a keyed hash of their network. Nothing the browser holds goes
 * into it, so a refresh, a private window or cleared cookies changes nothing.
 * Only the hash is stored.
 */
export async function visitorOf(request: Request, env: Env): Promise<string> {
  const ip = request.headers.get("CF-Connecting-IP") ?? "unknown";
  const key = await crypto.subtle.importKey(
    "raw",
    new TextEncoder().encode(env.VISITOR_SALT),
    { name: "HMAC", hash: "SHA-256" },
    false,
    ["sign"],
  );
  const mac = await crypto.subtle.sign("HMAC", key, new TextEncoder().encode(network(ip)));
  return [...new Uint8Array(mac).slice(0, 16)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

type Row = {
  created_at: number;
  granted: number;
  started_at: number | null;
  ended_at: number | null;
  seconds: number;
  diagrams: number;
};

/** Seconds one session has cost so far. One still running costs what has elapsed. */
const spent = (r: Row, t: number) =>
  r.ended_at !== null
    ? r.seconds
    : r.started_at !== null
      ? Math.min(Math.max(0, t - r.started_at), r.granted)
      : 0;

/** Whether a session is still holding its visitor's one slot. */
const open = (r: Row, t: number) =>
  r.ended_at === null &&
  (r.started_at !== null ? t - r.started_at < r.granted + 10 : t - r.created_at < PICKUP);

export async function standing(env: Env, visitor: string) {
  const t = now();
  const lim = limits(env);
  const { results } = await env.DB.prepare(
    `SELECT created_at, granted, started_at, ended_at, seconds, diagrams
       FROM sessions WHERE visitor = ? AND created_at > ? ORDER BY created_at`,
  )
    .bind(visitor, t - WINDOW)
    .all<Row>();

  const seconds = results.reduce((n, r) => n + spent(r, t), 0);
  const diagrams = results.reduce((n, r) => n + r.diagrams, 0);
  const all = await env.DB.prepare(
    `SELECT COALESCE(SUM(CASE
              WHEN ended_at IS NOT NULL THEN seconds
              WHEN started_at IS NOT NULL THEN MIN(MAX(0, ?1 - started_at), granted)
              ELSE 0 END), 0) AS seconds
       FROM sessions WHERE created_at > ?2`,
  )
    .bind(t, t - WINDOW)
    .first<{ seconds: number }>();

  return {
    limits: { diagrams: lim.diagrams, seconds: lim.seconds },
    diagrams_left: Math.max(0, lim.diagrams - diagrams),
    seconds_left: Math.max(0, lim.seconds - seconds),
    // When the oldest session of the window ages out and its share comes back.
    resets_at: results.length ? results[0].created_at + WINDOW : null,
    in_session: results.some((r) => open(r, t)),
    demo_resting: (all?.seconds ?? 0) >= lim.globalSeconds,
  };
}

/** Wake the brain's host if it is asleep, and say whether it answered in time. */
export async function wake(env: Env, budgetMs: number): Promise<boolean> {
  const until = Date.now() + budgetMs;
  const url = `${env.BRAIN_URL.replace(/\/$/, "")}/healthz`;
  while (Date.now() < until) {
    try {
      const r = await fetch(url, { signal: AbortSignal.timeout(Math.min(10_000, budgetMs)) });
      if (r.ok) return true;
    } catch {
      // Still starting: ask again.
    }
    await new Promise((done) => setTimeout(done, 1500));
  }
  return false;
}
