/** The voice, as one floating widget: tap the orb, talk, watch the canvas. */
import { useCallback, useEffect, useRef, useState } from "react";
import { RTVIEvent } from "@pipecat-ai/client-js";
import {
  usePipecatClient,
  usePipecatClientTransportState,
  useRTVIClientEvent,
} from "@pipecat-ai/client-react";

import { Orb } from "./Orb";
import type { Who } from "./Orb";
import { useCaption } from "./caption";
import { clock, timeOfDay } from "./quota";
import { startSession } from "./voqalize";
import type { Standing } from "./voqalize";

export function VoiceWidget({
  standing,
  refresh,
}: {
  standing: Standing | null;
  refresh: () => Promise<void>;
}) {
  const client = usePipecatClient();
  const state = usePipecatClientTransportState();

  // Levels change many times a second, so they go to the orb past React.
  const userLevel = useRef(0);
  const botLevel = useRef(0);
  const level = useRef(0);
  const [userTalking, setUserTalking] = useState(false);
  const [botTalking, setBotTalking] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [starting, setStarting] = useState(false);
  // Seconds left on the call under way, counted down here for show. The brain
  // keeps the real clock and hangs up by itself.
  const [remaining, setRemaining] = useState<number | null>(null);

  useRTVIClientEvent(RTVIEvent.UserStartedSpeaking, useCallback(() => setUserTalking(true), []));
  useRTVIClientEvent(RTVIEvent.UserStoppedSpeaking, useCallback(() => setUserTalking(false), []));
  useRTVIClientEvent(RTVIEvent.BotStartedSpeaking, useCallback(() => setBotTalking(true), []));
  useRTVIClientEvent(
    RTVIEvent.BotStoppedSpeaking,
    useCallback(() => {
      setBotTalking(false);
      botLevel.current = 0;
    }, []),
  );

  const live = state === "connected" || state === "ready";
  const busy = starting || state === "connecting" || state === "authenticating";

  // Closing the connection alone leaves the session open for ten seconds in case
  // the page comes back, and those seconds come out of the visitor's allowance.
  const ending = useRef(false);
  const hangUp = useCallback(async () => {
    ending.current = true;
    client?.disconnectBot();
    await client?.disconnect();
  }, [client]);

  useEffect(() => {
    if (!live || remaining === null) return;
    if (remaining <= 0) {
      void hangUp();
      return;
    }
    // The brain hangs up on its own clock, which may be a little ahead of this.
    if (remaining <= 5) ending.current = true;
    const tick = setTimeout(() => setRemaining((r) => (r === null ? r : r - 1)), 1000);
    return () => clearTimeout(tick);
  }, [live, remaining, hangUp]);

  // Whenever a call ends, by either side, read the ledger again.
  const wasLive = useRef(false);
  useEffect(() => {
    if (wasLive.current && !live) {
      wasLive.current = false;
      if (!ending.current) setError("The call dropped. Tap the orb to start again.");
      setRemaining(null);
      // The brain reports the call a moment after it closes.
      const later = setTimeout(() => void refresh(), 1500);
      return () => clearTimeout(later);
    }
    wasLive.current = live;
  }, [live, refresh]);

  const spent =
    standing !== null &&
    !live &&
    (standing.seconds_left < 15 || standing.diagrams_left < 1 || standing.demo_resting);

  // The bot wins a tie: while it is speaking, the mic is still open for a
  // barge-in, and showing the user's own level then reads as an echo.
  const who: Who = busy ? "busy" : !live ? "off" : botTalking ? "bot" : userTalking ? "user" : "idle";
  const pick = useCallback(() => {
    level.current = who === "bot" ? botLevel.current : who === "user" ? userLevel.current : 0;
  }, [who]);
  useEffect(pick, [pick]);
  useRTVIClientEvent(
    RTVIEvent.LocalAudioLevel,
    useCallback((l: number) => { userLevel.current = l; pick(); }, [pick]),
  );
  useRTVIClientEvent(
    RTVIEvent.RemoteAudioLevel,
    useCallback((l: number) => { botLevel.current = l; pick(); }, [pick]),
  );

  // The agent's last line steps aside as soon as the user starts talking.
  const latest = useCaption();
  const caption = who === "user" && latest?.role === "assistant" ? null : latest;
  const status = {
    off: "Tap to talk",
    busy: starting ? "Waking up…" : "Connecting…",
    idle: "Go ahead",
    user: "Listening",
    bot: "Speaking",
  }[who];

  const start = async () => {
    setError(null);
    ending.current = false;
    try {
      setStarting(true);
      const { params, allowance } = await startSession();
      setRemaining(allowance.seconds);
      await client?.connect(params);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      void refresh();
    } finally {
      setStarting(false);
    }
  };

  const note = error
    ? error
    : standing?.demo_resting
      ? "The demo has had a busy day and is resting. Try again later."
      : spent && standing?.resets_at
        ? `That's today's allowance. More from ${timeOfDay(standing.resets_at)}.`
        : !live && !busy
          ? "Tap the orb and say “draw a big red circle”."
          : null;

  return (
    <aside className="voice" data-who={who} aria-label="Voice assistant">
      <div className="caption" aria-live="polite">
        {note ? (
          <p key="note" data-role={error ? "error" : "note"}>
            {note}
          </p>
        ) : (
          live &&
          caption && (
            <p key={caption.role} data-role={caption.role}>
              {caption.said}
              <span>{caption.coming}</span>
            </p>
          )
        )}
      </div>

      <button
        className="orb"
        onClick={start}
        disabled={live || busy || spent}
        aria-label={live ? status : "Start talking"}
      >
        <Orb who={who} level={level} />
      </button>

      <div className="pill">
        <span className="status">{status}</span>
        {standing && (
          <span
            className="quota"
            title={`${standing.diagrams_left} of ${standing.limits.diagrams} diagrams left today`}
          >
            {clock(live && remaining !== null ? remaining : standing.seconds_left)}
          </span>
        )}
        {live && (
          <button className="end" onClick={() => void hangUp()}>
            End
          </button>
        )}
      </div>
    </aside>
  );
}
