import { useCallback, useRef, useState } from "react";
import { Excalidraw, convertToExcalidrawElements } from "@excalidraw/excalidraw";
import type { ExcalidrawImperativeAPI } from "@excalidraw/excalidraw/types";
import { PipecatClient } from "@pipecat-ai/client-js";
import { SmallWebRTCTransport } from "@pipecat-ai/small-webrtc-transport";
import {
  PipecatClientAudio,
  PipecatClientProvider,
  useUICommandHandler,
} from "@pipecat-ai/client-react";

import { VoiceWidget } from "./VoiceWidget";
import { arrowSkeleton, shapeSkeleton, textSkeleton } from "./drawing";
import type { DrawArrow, DrawShape, DrawText } from "./drawing";
import { useStanding } from "./quota";
import "@excalidraw/excalidraw/index.css";
import "./App.css";

type Skeleton = NonNullable<Parameters<typeof convertToExcalidrawElements>[0]>[number];
type Scene = ReturnType<ExcalidrawImperativeAPI["getSceneElements"]>;

function Board({ onQuota }: { onQuota: (diagramsLeft: number) => void }) {
  const [api, setApi] = useState<ExcalidrawImperativeAPI | null>(null);
  // Undo is a stack of whole scenes. A labelled rectangle is two elements, an
  // arrow with a label is two more, and snapshots get that right for free.
  const history = useRef<Scene[]>([]);

  const add = useCallback(
    (skeleton: Skeleton) => {
      if (!api) return;
      const current = api.getSceneElements();
      history.current.push(current);
      api.updateScene({
        elements: [...current, ...convertToExcalidrawElements([skeleton])],
      });
      api.scrollToContent(undefined, { fitToContent: true, animate: true });
    },
    [api],
  );

  useUICommandHandler<DrawShape>("draw_shape", (p) => add(shapeSkeleton(p)));
  useUICommandHandler<DrawArrow>("draw_arrow", (p) => add(arrowSkeleton(p)));
  useUICommandHandler<DrawText>("draw_text", (p) => add(textSkeleton(p)));

  // The brain says so each time a blank canvas becomes a diagram.
  useUICommandHandler<{ diagrams_left: number }>("quota", (p) => onQuota(p.diagrams_left));

  useUICommandHandler("clear_canvas", () => {
    if (!api) return;
    history.current.push(api.getSceneElements());
    api.updateScene({ elements: [] });
  });

  useUICommandHandler("undo_last", () => {
    const previous = history.current.pop();
    if (!api || !previous) return;
    api.updateScene({ elements: previous });
  });

  return (
    <div className="board">
      <Excalidraw excalidrawAPI={setApi} />
    </div>
  );
}

export default function App() {
  const [client] = useState(
    () => new PipecatClient({ transport: new SmallWebRTCTransport(), enableMic: true }),
  );
  const { standing, setStanding, refresh } = useStanding();
  const onQuota = useCallback(
    (diagramsLeft: number) =>
      setStanding((s) => (s ? { ...s, diagrams_left: diagramsLeft } : s)),
    [setStanding],
  );

  return (
    <PipecatClientProvider client={client}>
      <h1>Excalidraw, out loud</h1>
      <Board onQuota={onQuota} />
      <VoiceWidget standing={standing} refresh={refresh} />
      <PipecatClientAudio />
    </PipecatClientProvider>
  );
}
