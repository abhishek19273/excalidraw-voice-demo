/**
 * POST /api/session: start a voice session, if this visitor has any left.
 *
 * This is the only place the agent's secret key exists, and so the only way to
 * start a session at all: there is no publishable key in the page to call
 * Voqalize with directly, and the allowance travels to the brain as `init`,
 * which the browser never sees or sets.
 */
import { MIN_SESSION, PICKUP, WINDOW, json, now, standing, visitorOf, wake } from "../_lib";
import type { Env } from "../_lib";

const CONNECT = "https://signal.voqalize.com/api/v1/sessions.connect";

const refuse = (code: string, message: string, extra: object = {}) =>
  json({ error: { code, message }, ...extra }, code === "brain_asleep" ? 503 : 429);

export const onRequestPost: PagesFunction<Env> = async ({ request, env }) => {
  // A page on another site cannot spend a visitor's allowance for them.
  const origin = request.headers.get("Origin");
  if (origin && new URL(origin).host !== new URL(request.url).host) {
    return json({ error: { code: "forbidden", message: "Wrong origin." } }, 403);
  }

  const visitor = await visitorOf(request, env);
  const state = await standing(env, visitor);

  if (state.in_session) {
    return refuse("in_session", "You already have a session open. Close it, or wait a minute.", state);
  }
  if (state.seconds_left < MIN_SESSION) {
    return refuse("no_time", "Today's talking time is used up.", state);
  }
  if (state.diagrams_left < 1) {
    // A new session opens on a blank canvas, and there is nothing to draw it with.
    return refuse("no_diagrams", "Today's diagrams are used up.", state);
  }
  if (state.demo_resting) {
    return refuse("demo_resting", "The demo has had a busy day and is resting. Try again later.", state);
  }

  // Take the visitor's one slot before anything slow happens, in a single
  // statement, so two tabs pressing Start together cannot both get one.
  const id = crypto.randomUUID();
  const t = now();
  const took = await env.DB.prepare(
    `INSERT INTO sessions (id, visitor, created_at, granted, diagrams_granted)
     SELECT ?1, ?2, ?3, ?4, ?5
      WHERE NOT EXISTS (
        SELECT 1 FROM sessions
         WHERE visitor = ?2 AND ended_at IS NULL AND created_at > ?3 - ?7
           AND ((started_at IS NULL AND ?3 - created_at < ?6)
             OR (started_at IS NOT NULL AND ?3 - started_at < granted + 10)))`,
  )
    .bind(id, visitor, t, state.seconds_left, state.diagrams_left, PICKUP, WINDOW)
    .run();
  if (took.meta.changes !== 1) {
    return refuse("in_session", "You already have a session open. Close it, or wait a minute.", state);
  }
  const release = () => env.DB.prepare("DELETE FROM sessions WHERE id = ?").bind(id).run();

  // Voqalize gives a brain ten seconds to answer, and a sleeping host needs
  // longer than that to start, so make sure it is up before asking.
  if (!(await wake(env, 75_000))) {
    await release();
    return refuse("brain_asleep", "The whiteboard is still waking up. Try again in a moment.", state);
  }

  const r = await fetch(env.VOQALIZE_CONNECT_URL ?? CONNECT, {
    method: "POST",
    headers: { Authorization: `Bearer ${env.VOQALIZE_SK}`, "Content-Type": "application/json" },
    body: JSON.stringify({
      agent_id: env.VOQALIZE_AGENT_ID,
      config: { record: false },
      init: { seconds: state.seconds_left, diagrams: state.diagrams_left },
    }),
  });
  if (!r.ok) {
    await release();
    console.error("sessions.connect", r.status, await r.text());
    return json({ error: { code: "connect_failed", message: "Could not start a session." } }, 502);
  }

  const params = (await r.json()) as { session_id: string };
  // Restart the pickup clock: waking the host may have used most of it.
  await env.DB.prepare("UPDATE sessions SET session_id = ?, created_at = ? WHERE id = ?")
    .bind(params.session_id, now(), id)
    .run();
  await env.DB.prepare("DELETE FROM sessions WHERE created_at < ?").bind(t - 7 * WINDOW).run();

  return json({
    params,
    allowance: { seconds: state.seconds_left, diagrams: state.diagrams_left },
  });
};
