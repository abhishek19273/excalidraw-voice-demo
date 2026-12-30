# Excalidraw, out loud

A small demo: you talk, a Voqalize voice agent draws on an Excalidraw canvas.

```
you ──speech──▶ Voqalize (WebRTC, STT, TTS)
                      │ text
                      ▼
                brain/  ── DeepSeek, five tools
                      │ actions
                      ▼
                web/    ── Excalidraw element skeletons
```

Nothing here implements audio, turn-taking or interruption — Voqalize does all of
it. The brain is a few short Python files and the page is one React component.

## What it can do

Five tools, each dispatching an action of the same shape:

| Tool | Say something like |
| --- | --- |
| `draw_shape` | "a big red circle in the middle" |
| `draw_arrow` | "connect them with an arrow" |
| `draw_text` | "write 'sprint 4' at the top" |
| `clear_canvas` | "wipe it and start again" |
| `undo_last` | "actually, undo that" |

## How it is hosted

```
browser ──▶ Cloudflare Pages   web/dist           the page
        ──▶ Pages Functions    web/functions      /api/status, /api/session, /api/usage
                 │   └─ D1     web/migrations     one row per session
                 ▼
            Voqalize ──wss──▶  Fly.io             brain/app.py, /voice
                                   └──▶ DeepSeek
```

- **The page holds no key.** `POST /api/session` is the only way to start a
  session; the function holds the agent's secret key and calls
  `sessions.connect` itself.
- **The brain is an inbound route** (`brain/app.py`), verified against Voqalize's
  keys and this agent's id. Its Fly machine stops when idle, so the gateway wakes
  it when the page loads and waits for `/healthz` before it starts a session.

## The daily allowance

Each visitor gets **20 diagrams and 5 minutes of talking per 24 hours**, and all
visitors together get 60 minutes, which caps what a day can cost. The numbers
are `[vars]` in `web/wrangler.toml`.

- **A visitor is their network**, not their browser: a keyed hash of the IPv4
  address or the IPv6 /64, computed in the function. Refreshing, a private
  window or clearing cookies and storage changes nothing, because nothing the
  browser holds is part of it. A different network (a VPN, mobile data) is a
  different visitor, and people behind one office address share an allowance.
- **A diagram is one canvas**: the first element drawn on a blank canvas starts
  one, and it lasts until the canvas is cleared.
- **Usage is a log, not a counter.** The gateway sums the sessions of the last
  24 hours, so each session's share comes back 24 hours after it started.
- **Two layers enforce it.** The gateway refuses to start a session with nothing
  left, allows one open session per visitor, and passes what is left to the
  brain as `session.init`. The brain refuses a diagram past the allowance, hangs
  up when the seconds run out, and reports start, each diagram and the seconds
  used to `/api/usage` with a shared secret. A session whose end is never
  reported is charged for its full time.

## Running it locally

```bash
# 1. the brain (needs brain/.env, see brain/.env.example)
cd brain && uv run uvicorn app:app --port 8080

# 2. the gateway and the page
cd web && npm run build && npm run gateway     # http://localhost:8788
```

`web/.dev.vars` holds the gateway's secrets for a local run: `VOQALIZE_SK`,
`VOQALIZE_AGENT_ID`, `USAGE_SECRET`, `VISITOR_SALT` and `BRAIN_URL`. Voqalize has
to reach the brain, so either put a tunnel in front of port 8080 and set the
agent's `brain_url` to it, or use a second agent in cortex mode with
`uv run python run_cortex.py`, which dials out and needs no tunnel.

## Deploying

```bash
# the page, the functions and the database
cd web
npx wrangler d1 create excalidraw-out-loud          # put the id in wrangler.toml
npx wrangler d1 migrations apply excalidraw-out-loud --remote
npx wrangler pages project create excalidraw-out-loud --production-branch main
for s in VOQALIZE_SK VOQALIZE_AGENT_ID USAGE_SECRET VISITOR_SALT; do
  npx wrangler pages secret put $s --project-name excalidraw-out-loud
done
npm run deploy
```

The brain deploys from `brain/fly.toml`. `USAGE_SECRET` is the same value as the
gateway's:

```bash
cd brain
fly apps create excalidraw-out-loud-brain
fly secrets set DEEPSEEK_API_KEY=... USAGE_SECRET=... --stage
fly deploy --ha=false
```

Then set the agent's `brain_url` to `wss://<app>.fly.dev/voice`.

## Testing without a microphone

```bash
cd brain
uv run python test_limits.py    # the allowance, with a scripted model: no key needed
uv run python smoke_test.py     # real DeepSeek, typed turns, prints each action
```

## Layout

```
brain/
  excalidraw_brain.py   actions, tools, the system prompt and the allowance checks
  deepseek.py           DeepSeek's chat completions under the SDK's voice core
  limits.py             one session's allowance and its reports to the gateway
  app.py                the /voice route Voqalize dials, and /healthz
  run_cortex.py         the dial-out entrypoint, for a laptop
  test_limits.py        the allowance, checked against a scripted model
  smoke_test.py         text-mode end-to-end check against the real model
  fly.toml              the brain as a Fly.io app
web/
  src/App.tsx           the Excalidraw canvas and what each action does to it
  src/VoiceWidget.tsx   the floating voice widget: start, end, captions, time left
  src/Orb.tsx           the orb, a WebGL sphere driven by the voice levels
  src/drawing.ts        action payload → Excalidraw element skeleton
  src/voqalize.ts       the page's two calls to its gateway
  src/quota.ts          what is left today, for the voice bar
  functions/            the gateway: _lib.ts is the ledger, api/ the three routes
  migrations/           the D1 schema
```

## Adding a command

Three edits, all mechanical:

1. An `Action` subclass in `excalidraw_brain.py` — the fields are the payload.
2. An `async def` tool that dispatches it, listed in `tools`. Its docstring is
   the description the model reads, so write it for the model.
3. A `useUICommandHandler("your_action", …)` in `App.tsx`. The command name is
   the class name in snake_case.

## Known rough edges

- **Placement is dead reckoning.** The brain never reads the canvas back; it
  remembers roughly where it put things from the conversation. Ask for fifteen
  shapes and some will overlap.
- **Undo is scene snapshots**, so "undo" only rewinds the agent's own drawing —
  it does not know about edits you made by hand.
- **The allowance follows the network.** A VPN gets a fresh one, and a shared
  office address shares one. The daily ceiling for all visitors is what bounds
  the cost either way.
- **The first session after a quiet spell starts a little slower**, while the
  brain's machine wakes.
