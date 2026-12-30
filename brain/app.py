"""The brain as a web service: one WebSocket route that Voqalize dials.

    uvicorn app:app --host 0.0.0.0 --port 8080

`/healthz` is what the host's health check and the gateway's wake-up call hit;
on a host that sleeps when idle, the gateway waits for it before it starts a
session, so the brain is awake by the time Voqalize dials `/voice`.
"""

import contextlib
import os

from dotenv import load_dotenv
from fastapi import FastAPI, WebSocket
from starlette.websockets import WebSocketDisconnect
from voqalize.sdk import SessionRejected, configure_logging, run_session

load_dotenv()

from excalidraw_brain import ExcalidrawBrain  # noqa: E402

configure_logging()
app = FastAPI(docs_url=None, redoc_url=None, openapi_url=None)


class _WsChannel:
    """Adapts a FastAPI WebSocket to the SDK's send/recv channel."""

    def __init__(self, ws: WebSocket) -> None:
        self._ws = ws

    async def send(self, data: bytes) -> None:
        await self._ws.send_bytes(data)

    async def recv(self) -> bytes:
        return await self._ws.receive_bytes()


@app.get("/healthz")
@app.head("/healthz")
async def healthz() -> dict[str, bool]:
    return {"ok": True}


@app.websocket("/voice")
async def voice(ws: WebSocket, session_id: str) -> None:
    await ws.accept()
    try:
        await run_session(
            _WsChannel(ws),
            brain=ExcalidrawBrain,
            session_id=session_id,
            token=ws.headers.get("authorization"),
            expect_agent=os.environ["VOQALIZE_AGENT_ID"],
        )
    except SessionRejected:
        await ws.close(code=4000)
    except WebSocketDisconnect:
        pass
    except Exception:
        with contextlib.suppress(Exception):
            await ws.close(code=1011)
