"""The allowance one session runs under, and the reports that keep the ledger.

The gateway (web/functions) decides what a visitor has left today and passes it
to the brain as `session.init`, which only a holder of the agent's secret key
can set. The brain enforces it for the length of the call and reports what was
spent back to the gateway, which is the only place usage is stored.
"""

from __future__ import annotations

import asyncio
import os
import time
from typing import Any

import httpx
from loguru import logger

# What a session gets when nobody set an allowance: a local run, or the console
# Playground. The same as a visitor's whole day, so no path is more generous.
DEFAULT_SECONDS = int(os.environ.get("LIMIT_SECONDS", "300"))
DEFAULT_DIAGRAMS = int(os.environ.get("LIMIT_DIAGRAMS", "20"))


def _whole(value: Any, default: int) -> int:
    try:
        return max(0, int(value))
    except (TypeError, ValueError):
        return default


class Allowance:
    """One session's budget: seconds on the line and diagrams started."""

    def __init__(self, session_id: str, init: dict[str, Any]) -> None:
        self.session_id = session_id
        self.seconds = _whole(init.get("seconds"), DEFAULT_SECONDS)
        self.diagrams = _whole(init.get("diagrams"), DEFAULT_DIAGRAMS)
        self.diagrams_used = 0
        self.started = time.monotonic()
        self._tasks: set[asyncio.Task[None]] = set()

    @property
    def diagrams_left(self) -> int:
        return max(0, self.diagrams - self.diagrams_used)

    def elapsed(self) -> int:
        return min(self.seconds, round(time.monotonic() - self.started))

    def start_diagram(self) -> bool:
        """Spend one diagram. False, and nothing spent, when none are left."""
        if self.diagrams_left == 0:
            return False
        self.diagrams_used += 1
        self.report("diagram")
        return True

    def report(self, event: str, **fields: Any) -> None:
        """Tell the gateway, without making anyone wait for it."""
        task = asyncio.create_task(self.send(event, **fields))
        self._tasks.add(task)
        task.add_done_callback(self._tasks.discard)

    async def send(self, event: str, **fields: Any) -> None:
        url = os.environ.get("GATEWAY_URL")
        if not url:
            return
        body = {"session_id": self.session_id, "event": event, **fields}
        headers = {"Authorization": f"Bearer {os.environ.get('USAGE_SECRET', '')}"}
        for attempt in range(3):
            try:
                async with httpx.AsyncClient(timeout=8) as http:
                    r = await http.post(f"{url.rstrip('/')}/api/usage", json=body, headers=headers)
                r.raise_for_status()
                return
            except Exception as exc:
                logger.warning("usage report {} failed (try {}): {}", event, attempt + 1, exc)
                await asyncio.sleep(1 + attempt)
