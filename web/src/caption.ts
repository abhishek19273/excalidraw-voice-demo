/** The line being spoken right now, by either side. */
import { usePipecatConversation } from "@pipecat-ai/client-react";
import type { BotOutputText } from "@pipecat-ai/client-react";

export type Caption = { role: "user" | "assistant"; said: string; coming: string };

export function useCaption(): Caption | null {
  const { messages } = usePipecatConversation();
  for (let i = messages.length - 1; i >= 0; i--) {
    const m = messages[i];
    if (m.role !== "user" && m.role !== "assistant") continue;
    // A part's text is a string for user turns and, for the bot's, an object
    // that splits what has been said from what is still to come.
    let said = "";
    let coming = "";
    for (const p of m.parts) {
      const t = p.text as Partial<BotOutputText> | string | null;
      if (typeof t === "string") said += ` ${t}`;
      else if (t?.spoken || t?.unspoken) {
        // Only the sentence in progress: earlier ones have been heard.
        said = t.spoken ?? "";
        coming = t.unspoken ?? "";
      }
    }
    if ((said + coming).trim()) return { role: m.role, said: said.trimStart(), coming };
  }
  return null;
}
