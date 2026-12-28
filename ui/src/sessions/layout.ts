import type { Breakpoint, LayoutMode } from "./types";

export const MAX_SPLIT_PANES = 4;
export const DESKTOP_MIN_WIDTH = 1280;
export const TABLET_MIN_WIDTH = 768;

export function getBreakpoint(width: number): Breakpoint {
  if (width >= DESKTOP_MIN_WIDTH) {
    return "desktop";
  }
  if (width >= TABLET_MIN_WIDTH) {
    return "tablet";
  }
  return "mobile";
}

export function maxPanesForBreakpoint(bp: Breakpoint): LayoutMode {
  switch (bp) {
    case "desktop":
      return 4;
    case "tablet":
      return 2;
    case "mobile":
      return 1;
  }
}

export function clampLayoutMode(requested: LayoutMode, bp: Breakpoint): LayoutMode {
  const max = maxPanesForBreakpoint(bp);
  if (requested <= max) {
    return requested;
  }
  return max;
}

export function visiblePaneIds(
  paneIds: readonly string[],
  focusedId: string | null,
  layoutMode: LayoutMode,
  bp: Breakpoint,
  focusMode: boolean,
): string[] {
  if (paneIds.length === 0) {
    return [];
  }
  if (focusMode) {
    const target = focusedId && paneIds.includes(focusedId) ? focusedId : paneIds[0];
    return [target];
  }
  const limit = clampLayoutMode(layoutMode, bp);
  if (paneIds.length <= limit) {
    return [...paneIds];
  }
  const selected = paneIds.slice(0, limit);
  if (focusedId && paneIds.includes(focusedId) && !selected.includes(focusedId)) {
    selected[selected.length - 1] = focusedId;
  }
  return selected;
}

export function addPaneId(paneIds: readonly string[], sessionId: string, maxPanes: number = MAX_SPLIT_PANES): string[] {
  const cappedMax = Math.max(1, Math.min(MAX_SPLIT_PANES, maxPanes));
  if (paneIds.includes(sessionId)) {
    return [...paneIds];
  }
  if (paneIds.length < cappedMax) {
    return [...paneIds, sessionId];
  }
  return [...paneIds.slice(0, cappedMax - 1), sessionId];
}

export function removePaneId(paneIds: readonly string[], sessionId: string): string[] {
  return paneIds.filter((id) => id !== sessionId);
}

export function reorderPaneIds(paneIds: readonly string[], fromId: string, toId: string): string[] {
  if (fromId === toId) {
    return [...paneIds];
  }
  const fromIdx = paneIds.indexOf(fromId);
  const toIdx = paneIds.indexOf(toId);
  if (fromIdx < 0 || toIdx < 0) {
    return [...paneIds];
  }
  const next = [...paneIds];
  const [moved] = next.splice(fromIdx, 1);
  next.splice(toIdx, 0, moved);
  return next;
}

export function cycleFocusedPane(paneIds: readonly string[], currentId: string | null, delta: 1 | -1): string | null {
  if (paneIds.length === 0) {
    return null;
  }
  if (!currentId) {
    return paneIds[0];
  }
  const idx = paneIds.indexOf(currentId);
  if (idx < 0) {
    return paneIds[0];
  }
  const nextIdx = (idx + delta + paneIds.length) % paneIds.length;
  return paneIds[nextIdx];
}
