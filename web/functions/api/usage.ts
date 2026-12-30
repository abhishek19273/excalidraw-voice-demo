/** POST /api/usage: the brain's account of a session. Not for browsers. */
import { json, now } from "../_lib";
import type { Env } from "../_lib";

type Report = { session_id?: string; event?: string; seconds?: number };

function same(a: string, b: string): boolean {
  if (a.length !== b.length) return false;
  let diff = 0;
  for (let i = 0; i < a.length; i++) diff |= a.charCodeAt(i) ^ b.charCodeAt(i);
  return diff === 0;
}

export const onRequestPost: PagesFunction<Env> = async ({ request, env }) => {
  const sent = request.headers.get("Authorization") ?? "";
  if (!env.USAGE_SECRET || !same(sent, `Bearer ${env.USAGE_SECRET}`)) {
    return json({ error: { code: "unauthorized" } }, 401);
  }

  const { session_id, event, seconds } = (await request.json()) as Report;
  if (!session_id) return json({ error: { code: "bad_request" } }, 400);
  const t = now();

  // Each of these is safe to receive twice: the brain retries a report it is
  // not sure arrived.
  switch (event) {
    case "start":
      await env.DB.prepare(
        "UPDATE sessions SET started_at = COALESCE(started_at, ?) WHERE session_id = ?",
      )
        .bind(t, session_id)
        .run();
      break;
    case "diagram":
      await env.DB.prepare(
        `UPDATE sessions SET diagrams = MIN(diagrams + 1, diagrams_granted)
          WHERE session_id = ? AND ended_at IS NULL`,
      )
        .bind(session_id)
        .run();
      break;
    case "end":
      await env.DB.prepare(
        `UPDATE sessions
            SET ended_at = ?1, started_at = COALESCE(started_at, ?1),
                seconds = MIN(MAX(0, ?2), granted)
          WHERE session_id = ?3 AND ended_at IS NULL`,
      )
        .bind(t, Math.round(Number(seconds) || 0), session_id)
        .run();
      break;
    default:
      return json({ error: { code: "bad_event" } }, 400);
  }
  return json({ ok: true });
};
