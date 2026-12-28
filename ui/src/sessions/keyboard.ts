import type { LayoutMode } from "./types";

export interface KeyEventLike {
  key: string;
  metaKey: boolean;
  ctrlKey: boolean;
  altKey: boolean;
  shiftKey: boolean;
}

export type SessionCommand =
  | { type: "toggle_focus_mode" }
  | { type: "set_layout"; layout: LayoutMode }
  | { type: "next_pane" }
  | { type: "prev_pane" }
  | { type: "cancel" };

export function detectMacPlatform(nav?: { platform?: string; userAgent?: string }): boolean {
  const target = nav ?? (typeof navigator !== "undefined" ? navigator : undefined);
  const raw = `${target?.platform ?? ""} ${target?.userAgent ?? ""}`;
  return /mac/i.test(raw);
}

/**
 * Matches Cmd+K on macOS or Ctrl+K on non-macOS (Linux/Windows).
 * All other keys (Ctrl+C, Ctrl+D, Esc, etc.) return false so they pass to xterm.js.
 */
export function isCommandPrefix(e: KeyEventLike, isMac: boolean): boolean {
  if (e.key.toLowerCase() !== "k" || e.altKey || e.shiftKey) {
    return false;
  }
  if (isMac) {
    return e.metaKey && !e.ctrlKey;
  }
  return e.ctrlKey && !e.metaKey;
}

export function resolveCommandKey(key: string): SessionCommand | null {
  switch (key.toLowerCase()) {
    case "f":
      return { type: "toggle_focus_mode" };
    case "1":
      return { type: "set_layout", layout: 1 };
    case "2":
      return { type: "set_layout", layout: 2 };
    case "4":
      return { type: "set_layout", layout: 4 };
    case "]":
    case "n":
    case "arrowright":
      return { type: "next_pane" };
    case "[":
    case "p":
    case "arrowleft":
      return { type: "prev_pane" };
    case "escape":
      return { type: "cancel" };
    default:
      return null;
  }
}
