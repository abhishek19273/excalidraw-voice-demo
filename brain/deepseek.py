"""A DeepSeek-backed Brain: the SDK's voice core over DeepSeek's chat completions.

DeepSeek speaks the OpenAI chat-completions dialect, not the Responses API the
SDK's own ``OpenAIBrain`` uses, so this is the thin layer in between: the
context as chat messages, tools as JSON schema, and the streamed deltas read
back. Everything else — speech first, the tool loop, history cut to what was
heard — is the voice core's.
"""

from __future__ import annotations

import os
from collections.abc import AsyncIterator
from typing import Any

from openai import AsyncOpenAI
from voqalize.sdk._portable import PortableBrain, Request, Turn
from voqalize.sdk.voice import ModelChunk, ModelPart, ModelUsage

DEEPSEEK_BASE_URL = "https://api.deepseek.com"


class DeepSeekBrain(PortableBrain):
    provider = "deepseek"

    def __init__(
        self,
        *,
        system_instruction: str,
        model: str | None = None,
        client: AsyncOpenAI | None = None,
        temperature: float = 0.3,
        max_tokens: int = 700,
    ) -> None:
        super().__init__(
            model=model or os.environ.get("DEEPSEEK_MODEL", "deepseek-chat"),
            system_instruction=system_instruction,
        )
        self._client = client or AsyncOpenAI(
            api_key=os.environ["DEEPSEEK_API_KEY"],
            base_url=os.environ.get("DEEPSEEK_BASE_URL", DEEPSEEK_BASE_URL),
        )
        self._temperature = temperature
        self._max_tokens = max_tokens

    def _arguments(self, contents: list[Turn], request: Request) -> dict[str, Any]:
        kwargs: dict[str, Any] = {
            "model": self._model,
            "messages": _messages(self._system_instruction, contents),
            "stream": True,
            "stream_options": {"include_usage": True},
            "temperature": self._temperature,
            # A ceiling on every reply: a voice turn has no use for an essay, and
            # this is the last line of defence on what one turn can cost.
            "max_tokens": self._max_tokens,
        }
        if request.tools:
            kwargs["tools"] = [
                {
                    "type": "function",
                    "function": {
                        "name": t.name,
                        "description": t.description,
                        "parameters": t.parameters,
                    },
                }
                for t in request.tools
            ]
            if request.choice.mode == "none":
                kwargs["tool_choice"] = "none"
            elif request.choice.mode == "only":
                kwargs["tool_choice"] = {
                    "type": "function",
                    "function": {"name": request.choice.name},
                }
            else:
                kwargs["tool_choice"] = "auto"
        return kwargs

    async def _model_stream(
        self, contents: list[Turn], request: Request
    ) -> AsyncIterator[ModelChunk]:
        stream = await self._client.chat.completions.create(**self._arguments(contents, request))
        # Tool calls arrive in pieces, by index: an id and a name, then the
        # arguments a few characters at a time. They are whole once the stream ends.
        calls: dict[int, dict[str, str]] = {}
        usage: ModelUsage | None = None
        async for chunk in stream:
            if chunk.usage is not None:
                details = chunk.usage.prompt_tokens_details
                usage = ModelUsage(
                    input=chunk.usage.prompt_tokens,
                    cached_input=getattr(details, "cached_tokens", None),
                    output=chunk.usage.completion_tokens,
                )
            for choice in chunk.choices or []:
                delta = choice.delta
                if delta is None:
                    continue
                if delta.content:
                    part = {"type": "text", "text": delta.content}
                    yield ModelChunk([ModelPart("text", part, text=delta.content)])
                for tc in delta.tool_calls or []:
                    slot = calls.setdefault(tc.index or 0, {"id": "", "name": "", "arguments": ""})
                    slot["id"] = tc.id or slot["id"]
                    if tc.function is not None:
                        slot["name"] = tc.function.name or slot["name"]
                        slot["arguments"] += tc.function.arguments or ""
        parts: list[ModelPart] = []
        for index in sorted(calls):
            slot = calls[index]
            call = {
                "type": "function_call",
                "call_id": slot["id"] or f"call_{index}",
                "name": slot["name"],
                "arguments": slot["arguments"] or "{}",
            }
            parts.append(ModelPart("call", call, call=call))
        if parts:
            yield ModelChunk(parts)
        yield ModelChunk(finished=True, usage=usage)


def _messages(system: str, contents: list[Turn]) -> list[dict[str, Any]]:
    """The context as chat messages: one assistant message per model turn, its
    words and its calls together, and one tool message per result."""
    messages: list[dict[str, Any]] = [{"role": "system", "content": system}] if system else []
    for turn in contents:
        if turn.role == "user":
            messages.append({"role": "user", "content": turn.text})
        elif turn.role == "results":
            messages.extend(
                {"role": "tool", "tool_call_id": p["call_id"], "content": p["output"]}
                for p in turn.parts
            )
        else:
            calls = [
                {
                    "id": p["call_id"],
                    "type": "function",
                    "function": {"name": p["name"], "arguments": p["arguments"]},
                }
                for p in turn.parts
                if p.get("type") == "function_call"
            ]
            message: dict[str, Any] = {"role": "assistant", "content": turn.text or None}
            if calls:
                message["tool_calls"] = calls
            if turn.text or calls:
                messages.append(message)
    return messages
