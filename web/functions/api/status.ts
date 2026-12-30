/** GET /api/status: what this visitor has left today. Also wakes the brain. */
import { json, standing, visitorOf, wake } from "../_lib";
import type { Env } from "../_lib";

export const onRequestGet: PagesFunction<Env> = async ({ request, env, waitUntil }) => {
  // Loading the page is the cue that someone may be about to talk, so the
  // brain's host starts waking now and not when they press the button.
  waitUntil(wake(env, 60_000));
  return json(await standing(env, await visitorOf(request, env)));
};
