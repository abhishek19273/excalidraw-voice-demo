"""The brain: turns spoken drawing requests into Excalidraw elements.

Every tool below dispatches an Action of the same shape. The browser receives it
as an RTVI `ui-command` and hands the payload to Excalidraw's element skeleton
API, so the field names here are deliberately the ones Excalidraw already knows.
"""

import asyncio
from typing import Literal

from voqalize.sdk import Action
from voqalize.sdk.voice import needs_result_now

from deepseek import DeepSeekBrain
from limits import Allowance

# The visible canvas the model is told it is drawing on, in Excalidraw's own
# coordinates: origin top-left, y grows downward. The page scrolls to fit after
# every change, so being off by a little is harmless.
CANVAS_W, CANVAS_H = 1200, 700

SYSTEM = f"""You draw on an Excalidraw whiteboard for a user who is speaking to you.

The canvas is {CANVAS_W} wide and {CANVAS_H} tall. The origin is the top-left
corner and y grows downward, so the middle of the canvas is about
x={CANVAS_W // 2}, y={CANVAS_H // 2}. The x and y you pass are the TOP-LEFT of
the shape, not its centre, so subtract half the width and half the height to
centre something.

Draw first, talk after. When a request is clear enough to draw, call the tools
and then say one short sentence about what you drew. Never read coordinates or
hex codes out loud, and never ask which shade of red they meant.

Place things so they do not overlap unless the user asked them to. Keep a rough
memory of where you have already put things and leave about 60 units of space
between them. For a flow or a diagram, lay the boxes out left to right and join
them with arrows.

Colors may be plain CSS names like "red" or "cornflowerblue". Use
background_color to fill a shape; the default is no fill at all. A label is
drawn in black inside the shape, so when a shape has a label, fill it with a
pale color like "lightblue" and put the strong color on the stroke instead.

This is a public demo with a daily allowance: a few diagrams and a few minutes
of talking per visitor. A diagram is one canvas, from the first thing drawn on
it until it is cleared. Say only what a tool result says happened. When a
result starts with NOT DONE, nothing was drawn: tell the user in one sentence
that today's diagrams are used up and that the allowance resets within a day,
and do not try again.

You are a whiteboard, not a chatbot. If the user just chats, reply in one line."""

DONE = "Done."
NO_DIAGRAMS = (
    "NOT DONE: today's diagram allowance is used up, so nothing was drawn. "
    "It resets within 24 hours."
)


class DrawShape(Action):
    """A closed shape on the canvas."""

    shape: Literal["rectangle", "ellipse", "diamond"] = "rectangle"
    x: int = 100
    y: int = 100
    width: int = 200
    height: int = 120
    stroke_color: str = "#1e1e1e"
    background_color: str = "transparent"
    label: str = ""


class DrawArrow(Action):
    """A straight arrow or line between two points."""

    x1: int = 100
    y1: int = 100
    x2: int = 300
    y2: int = 100
    stroke_color: str = "#1e1e1e"
    label: str = ""
    arrowhead: bool = True


class DrawText(Action):
    """A standalone line of text."""

    text: str
    x: int = 100
    y: int = 100
    font_size: int = 20
    stroke_color: str = "#1e1e1e"


class ClearCanvas(Action):
    """Wipe the canvas."""


class UndoLast(Action):
    """Remove the most recently drawn element."""


class Quota(Action):
    """What the visitor has left, for the page to show."""

    diagrams_left: int


class ExcalidrawBrain(DeepSeekBrain):
    def __init__(self) -> None:
        super().__init__(system_instruction=SYSTEM)
        self.allowance: Allowance | None = None
        # Whether the canvas holds a diagram already paid for. The first element
        # on a blank canvas starts a diagram; clearing it ends that diagram.
        self.canvas_in_use = False
        self._deadline: asyncio.Task[None] | None = None

    # ─── The allowance ──────────────────────────────────────────────────

    async def on_session_start(self, session) -> None:
        self.allowance = Allowance(session.id, session.init or {})
        self.allowance.report("start")
        self._deadline = asyncio.create_task(self._hang_up_on_time(session))

    async def _hang_up_on_time(self, session) -> None:
        assert self.allowance is not None
        await asyncio.sleep(self.allowance.seconds)
        session.end("allowance_spent")

    async def on_session_end(self, session) -> None:
        if self._deadline is not None:
            self._deadline.cancel()
        if self.allowance is not None:
            # Awaited, not fired: the process may be idle the moment this returns.
            await self.allowance.send("end", seconds=self.allowance.elapsed())

    def _may_draw(self) -> bool:
        """True when the element about to be drawn has a diagram to belong to."""
        if self.canvas_in_use:
            return True
        assert self.allowance is not None
        if not self.allowance.start_diagram():
            return False
        self.canvas_in_use = True
        self.session.dispatch(Quota(diagrams_left=self.allowance.diagrams_left))
        return True

    # ─── The opening line ───────────────────────────────────────────────

    async def greet(self, session) -> str:
        if self.allowance is not None and self.allowance.diagrams_left == 0:
            return "Today's diagrams are used up. They come back within a day."
        return "Whiteboard's ready. What should I draw?"

    # ─── Tools ──────────────────────────────────────────────────────────

    # Every tool is marked needs_result_now: the model draws first and speaks
    # once it has read the result, so it never announces a shape that the
    # allowance refused.

    @property
    def tools(self):
        return [self.draw_shape, self.draw_arrow, self.draw_text, self.clear_canvas, self.undo_last]

    @needs_result_now
    async def draw_shape(self, args: DrawShape) -> str:
        """Draw a rectangle, ellipse or diamond, optionally with a label inside it."""
        if not self._may_draw():
            return NO_DIAGRAMS
        self.session.dispatch(args)
        return DONE

    @needs_result_now
    async def draw_arrow(self, args: DrawArrow) -> str:
        """Draw an arrow or plain line from one point to another."""
        if not self._may_draw():
            return NO_DIAGRAMS
        self.session.dispatch(args)
        return DONE

    @needs_result_now
    async def draw_text(self, args: DrawText) -> str:
        """Write a line of text on the canvas, on its own rather than inside a shape."""
        if not self._may_draw():
            return NO_DIAGRAMS
        self.session.dispatch(args)
        return DONE

    @needs_result_now
    async def clear_canvas(self) -> str:
        """Erase everything on the canvas. Only when the user clearly asks for a blank slate."""
        self.session.dispatch(ClearCanvas())
        self.canvas_in_use = False
        left = self.allowance.diagrams_left if self.allowance else 0
        if left == 0:
            return "Done. The canvas is clear, but no diagrams are left today, so nothing more can be drawn."
        return DONE

    @needs_result_now
    async def undo_last(self) -> str:
        """Remove the single most recent element, for 'undo that' or 'take that back'."""
        self.session.dispatch(UndoLast())
        return DONE
