/** The page's two calls to its own gateway, then stock pipecat.
 *
 * There is no Voqalize key in the page. The gateway (../functions) holds the
 * secret one, decides whether this visitor may start a session, and hands back
 * the connect params with the allowance the session will run under.
 */

export type Standing = {
  limits: { diagrams: number; seconds: number };
  diagrams_left: number;
  seconds_left: number;
  resets_at: number | null;
  in_session: boolean;
  demo_resting: boolean;
};

export type Allowance = { seconds: number; diagrams: number };

export async function fetchStanding(): Promise<Standing> {
  const res = await fetch("/api/status");
  if (!res.ok) throw new Error(`status ${res.status}`);
  return res.json();
}

export async function startSession() {
  const res = await fetch("/api/session", { method: "POST" });
  const body = await res.json().catch(() => null);
  if (!res.ok) {
    throw new Error(body?.error?.message ?? `Could not start a session (${res.status}).`);
  }
  const { params, allowance } = body as {
    params: { webrtc_request_params: { headers: Record<string, string> } };
    allowance: Allowance;
  };
  return {
    allowance,
    params: {
      ...params,
      webrtc_request_params: {
        ...params.webrtc_request_params,
        // Pipecat builds its offer with `Object.fromEntries(headers.entries())`,
        // so it needs a real Headers, not the plain object JSON gave us.
        headers: new Headers(params.webrtc_request_params.headers),
      },
    },
  };
}
