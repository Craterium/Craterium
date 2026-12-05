// The chat tab: in-game chat parsed from the console on the panel
// (internal/chat), streamed over GET /servers/{id}/chat (a WebSocket), and
// sent with POST /servers/{id}/chat.

export type ChatKind = 'chat' | 'say' | 'me' | 'join' | 'leave' | 'death' | 'advancement' | 'panel';

export interface ChatMessage {
  kind: ChatKind;
  /** the player, [Server], or the panel user for kind panel */
  name: string;
  text: string;
  /** "HH:MM:SS" from the server's log, if the line had one */
  time?: string;
  /** logged as [Not Secure] */
  unsigned?: boolean;
}

/** what the chat socket sends */
export type ChatEvent =
  | { type: 'history'; messages: ChatMessage[]; state: string; can_send: boolean; can_command: boolean; max_length: number }
  | { type: 'message'; message: ChatMessage }
  | { type: 'state'; state: string; can_command: boolean };

/** most messages kept in the tab */
export const MAX_MESSAGES = 1000;

/** rows shown as a quiet line instead of a message */
export const isSystem = (m: ChatMessage) => m.kind === 'join' || m.kind === 'leave' || m.kind === 'death' || m.kind === 'advancement';

/** adds m and drops the oldest beyond max */
export function append(list: ChatMessage[], m: ChatMessage, max = MAX_MESSAGES): ChatMessage[] {
  const out = [...list, m];
  return out.length > max ? out.slice(out.length - max) : out;
}

/** a proxy (Velocity) has no game chat and no tellraw */
export const hasChat = (server: { kind: string }) => server.kind !== 'proxy';
