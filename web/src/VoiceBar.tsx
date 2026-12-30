/** The talking indicator: who has the floor, and how loudly, at a glance. */
import { useCallback, useEffect, useRef, useState } from "react";
import { RTVIEvent } from "@pipecat-ai/client-js";
import {
  usePipecatClient,
  usePipecatClientTransportState,
  useRTVIClientEvent,
} from "@pipecat-ai/client-react";

import { clock, timeOfDay } from "./quota";
import { startSession } from "./voqalize";
import type { Standing } from "./voqalize";

const BARS = 7;
// Each bar reacts to a different slice of the level, so the row ripples from the
// centre outwards instead of moving as one block.
const WEIGHTS = [0.35, 0.6, 0.85, 1, 0.85, 0.6, 0.35];

export function VoiceBar({
  standing,
  refresh,
}: {
  standing: Standing | null;
  refresh: () => Promise<void>;
}) {
  const client = usePipecatClient();
  const state = usePipecatClientTransportState();

  const [userLevel, setUserLevel] = useState(0);
  const [botLevel, setBotLevel] = useState(0);
  const [userTalking, setUserTalking] = useState(false);
  const [botTalking, setBotTalking] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [starting, setStarting] = useState(false);
  // Seconds left on the call under way, counted down here for show. The brain
  // keeps the real clock and hangs up by itself.
  const [remaining, setRemaining] = useState<number | null>(null);

  useRTVIClientEvent(RTVIEvent.LocalAudioLevel, useCallback((l: number) => setUserLevel(l), []));
  useRTVIClientEvent(RTVIEvent.RemoteAudioLevel, useCallback((l: number) => setBotLevel(l), []));
  useRTVIClientEvent(RTVIEvent.UserStartedSpeaking, useCallback(() => setUserTalking(true), []));
  useRTVIClientEvent(RTVIEvent.UserStoppedSpeaking, useCallback(() => setUserTalking(false), []));
  useRTVIClientEvent(RTVIEvent.BotStartedSpeaking, useCallback(() => setBotTalking(true), []));
  useRTVIClientEvent(
    RTVIEvent.BotStoppedSpeaking,
    useCallback(() => {
      setBotTalking(false);
      setBotLevel(0);
    }, []),
  );

  const live = state === "connected" || state === "ready";
  const busy = starting || state === "connecting" || state === "authenticating";

  // Closing the connection alone leaves the session open for ten seconds in case
  // the page comes back, and those seconds come out of the visitor's allowance.
  const hangUp = useCallback(async () => {
    client?.disconnectBot();
    await client?.disconnect();
  }, [client]);

  useEffect(() => {
    if (!live || remaining === null) return;
    if (remaining <= 0) {
      void hangUp();
      return;
    }
    const tick = setTimeout(() => setRemaining((r) => (r === null ? r : r - 1)), 1000);
    return () => clearTimeout(tick);
  }, [live, remaining, hangUp]);

  // Whenever a call ends, by either side, read the ledger again.
  const wasLive = useRef(false);
  useEffect(() => {
    if (wasLive.current && !live) {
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
  const who = !live ? "off" : botTalking ? "bot" : userTalking ? "user" : "idle";
  const level = who === "bot" ? botLevel : who === "user" ? userLevel : 0;

  const status = !live
    ? busy
      ? starting
        ? "Waking the whiteboard…"
        : "Connecting…"
      : "Not connected"
    : who === "bot"
      ? "Agent speaking"
      : who === "user"
        ? "Listening…"
        : "Ready — say what to draw";

  const toggle = async () => {
    setError(null);
    try {
      if (live) {
        await hangUp();
        return;
      }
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

  return (
    <div className="voicebar" data-who={who}>
      <button className="talk" onClick={toggle} disabled={busy || spent} data-live={live}>
        <span className="dot" />
        {live ? "Stop" : busy ? "Connecting…" : "Start talking"}
      </button>

      <div className="meter" aria-hidden>
        {Array.from({ length: BARS }, (_, i) => (
          <span
            key={i}
            style={{
              // 12% is the resting height, so the row stays visible while silent.
              transform: `scaleY(${0.12 + Math.min(1, level * 2.2) * WEIGHTS[i] * 0.88})`,
            }}
          />
        ))}
      </div>

      <span className="status">{error ?? status}</span>

      {standing && (
        <span className="quota" data-spent={spent}>
          <b>{standing.diagrams_left}</b> of {standing.limits.diagrams} diagrams ·{" "}
          <b>{clock(live && remaining !== null ? remaining : standing.seconds_left)}</b> of talk
          time left today
          {standing.demo_resting
            ? " · the demo is resting, try later"
            : standing.resets_at !== null &&
              spent &&
              ` · more from ${timeOfDay(standing.resets_at)}`}
        </span>
      )}
    </div>
  );
}
