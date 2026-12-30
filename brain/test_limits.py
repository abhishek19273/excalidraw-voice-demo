"""Check the allowance without a model key, a microphone or a network.

A scripted stand-in plays DeepSeek (it calls a tool when the user says "draw"
or "clear") and another plays the gateway, so what is asserted here is the
brain's own bookkeeping: diagrams are counted per canvas, a fourth is refused,
the call ends when its seconds run out, and every one of those is reported.

    uv run python test_limits.py
"""

import asyncio
import json
import os

import uvicorn
from fastapi import FastAPI, Request
from fastapi.responses import StreamingResponse

fake = FastAPI()
reports: list[dict] = []


@fake.post("/api/usage")
async def usage(request: Request) -> dict:
    assert request.headers["authorization"] == "Bearer test-secret"
    reports.append(await request.json())
    return {"ok": True}


@fake.post("/chat/completions")
async def chat(request: Request) -> StreamingResponse:
    body = await request.json()
    last = body["messages"][-1]
    said = (last.get("content") or "").lower()
    if last["role"] == "tool":
        delta = {"content": "Nothing drawn, sorry." if "NOT DONE" in last["content"] else "There you go."}
    elif "draw" in said:
        delta = {"tool_calls": [{"index": 0, "id": "c1", "type": "function",
                                 "function": {"name": "draw_shape", "arguments": '{"shape":"ellipse"}'}}]}
    elif "clear" in said:
        delta = {"tool_calls": [{"index": 0, "id": "c2", "type": "function",
                                 "function": {"name": "clear_canvas", "arguments": "{}"}}]}
    else:
        delta = {"content": "Hello."}

    def chunk(**fields) -> str:
        return "data: " + json.dumps({"id": "x", "object": "chat.completion.chunk", "created": 0,
                                      "model": "stub", **fields}) + "\n\n"

    async def stream():
        yield chunk(choices=[{"index": 0, "delta": {"role": "assistant", **delta}, "finish_reason": None}])
        yield chunk(choices=[{"index": 0, "delta": {}, "finish_reason": "stop"}])
        yield chunk(choices=[], usage={"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2})
        yield "data: [DONE]\n\n"

    return StreamingResponse(stream(), media_type="text/event-stream")


async def session(server, keypair, sid: str, init: dict):
    from voqalize.conformance import DirectConnection, VoqalizeDriver, mint_voqalize_token

    token = mint_voqalize_token(private_key_pem=keypair.private_pem, session_id=sid, agent_id="agent_test")
    driver = VoqalizeDriver(DirectConnection(server.url, sid, token=token), session_id=sid, default_timeout=20.0)
    await driver.open()
    await driver.start_session(init=init)
    return driver


async def main() -> None:
    config = uvicorn.Config(fake, host="127.0.0.1", port=8799, log_level="warning")
    stub = uvicorn.Server(config)
    serving = asyncio.create_task(stub.serve())
    while not stub.started:
        await asyncio.sleep(0.05)

    os.environ.update(
        DEEPSEEK_API_KEY="stub",
        DEEPSEEK_BASE_URL="http://127.0.0.1:8799",
        GATEWAY_URL="http://127.0.0.1:8799",
        USAGE_SECRET="test-secret",
    )
    from voqalize.conformance import brain_server, generate_keypair

    from excalidraw_brain import ExcalidrawBrain

    keypair = generate_keypair()
    async with brain_server(ExcalidrawBrain, public_keys=keypair.public_pem) as server:
        # 1. Two diagrams allowed: draw, draw again on the same canvas, clear,
        #    draw (second diagram), clear, draw (refused).
        d = await session(server, keypair, "s1", {"seconds": 60, "diagrams": 2})
        spoken = []
        for text in ["draw a circle", "draw another", "clear it", "draw a circle", "clear it", "draw a circle"]:
            spoken.append((await d.user_says(text)).text.strip())
        cmds = [c["command"] for c in d.ui_commands]
        assert cmds.count("draw_shape") == 3, cmds
        assert cmds.count("quota") == 2, cmds
        quotas = [c["payload"]["diagrams_left"] for c in d.ui_commands if c["command"] == "quota"]
        assert quotas == [1, 0], quotas
        assert spoken[-1] == "Nothing drawn, sorry.", spoken
        await d.aclose()
        print("ok  diagrams are counted per canvas and the one past the allowance is refused")

        # 2. The call ends by itself when its seconds are spent.
        d = await session(server, keypair, "s2", {"seconds": 2, "diagrams": 3})
        await d.wait_closed(timeout=10)
        print("ok  the brain hangs up when the time allowance is spent")

        # 3. No allowance in init (a local run) falls back to the daily limit.
        d = await session(server, keypair, "s3", {})
        await d.user_says("hello")
        await d.aclose()

    await asyncio.sleep(1.0)
    by = lambda sid: [r["event"] for r in reports if r["session_id"] == sid]  # noqa: E731
    assert by("s1") == ["start", "diagram", "diagram", "end"], by("s1")
    assert by("s2") == ["start", "end"], by("s2")
    end = next(r for r in reports if r["session_id"] == "s2" and r["event"] == "end")
    assert end["seconds"] == 2, end
    print("ok  start, each diagram and the seconds used are reported to the gateway")

    stub.should_exit = True
    await serving


if __name__ == "__main__":
    asyncio.run(main())
