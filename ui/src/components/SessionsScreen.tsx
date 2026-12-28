import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { ClientRecord, StartSessionInput } from "../api/client";
import type { Breakpoint, LayoutMode, SessionInfo } from "../sessions/types";
import {
  MAX_SPLIT_PANES,
  addPaneId,
  clampLayoutMode,
  cycleFocusedPane,
  getBreakpoint,
  maxPanesForBreakpoint,
  removePaneId,
  reorderPaneIds,
  visiblePaneIds,
} from "../sessions/layout";
import { detectMacPlatform, isCommandPrefix, resolveCommandKey } from "../sessions/keyboard";
import { HelpTooltip } from "./HelpTooltip";
import { TerminalPane } from "./TerminalPane";

export interface SessionsScreenProps {
  sessions: readonly SessionInfo[];
  clients?: readonly ClientRecord[];
  onStartSession?: (input: StartSessionInput) => Promise<unknown>;
  onStopSession?: (sessionId: string) => Promise<void>;
  onRestartSession?: (sessionId: string) => Promise<unknown>;
  initialPaneIds?: readonly string[];
  initialLayout?: LayoutMode;
  viewportWidth?: number;
  isMacOverride?: boolean;
  jumpToSessionId?: string | null;
  onConsumeJump?: () => void;
}

const LAYOUT_OPTIONS: ReadonlyArray<{ mode: LayoutMode; label: string }> = [
  { mode: 1, label: "1 PANE" },
  { mode: 2, label: "2 PANES" },
  { mode: 4, label: "4 PANES" },
];

export function SessionsScreen({
  sessions,
  clients = [],
  onStartSession,
  onStopSession,
  onRestartSession,
  initialPaneIds,
  initialLayout = 4,
  viewportWidth,
  isMacOverride,
  jumpToSessionId,
  onConsumeJump,
}: SessionsScreenProps) {
  const [launchClientId, setLaunchClientId] = useState<string>("");
  const [sessionError, setSessionError] = useState<string | null>(null);
  const isMac = useMemo(
    () => (isMacOverride !== undefined ? isMacOverride : detectMacPlatform()),
    [isMacOverride],
  );

  const [measuredWidth, setMeasuredWidth] = useState<number>(() =>
    viewportWidth ?? (typeof window !== "undefined" ? window.innerWidth : 1440),
  );

  useEffect(() => {
    if (viewportWidth !== undefined) {
      setMeasuredWidth(viewportWidth);
      return;
    }
    const onResize = () => setMeasuredWidth(window.innerWidth);
    window.addEventListener("resize", onResize);
    return () => window.removeEventListener("resize", onResize);
  }, [viewportWidth]);

  const breakpoint: Breakpoint = getBreakpoint(measuredWidth);
  const maxAllowed = maxPanesForBreakpoint(breakpoint);

  const [layoutMode, setLayoutMode] = useState<LayoutMode>(initialLayout);
  const effectiveLayout = clampLayoutMode(layoutMode, breakpoint);

  const [paneIds, setPaneIds] = useState<string[]>(() => {
    if (initialPaneIds && initialPaneIds.length > 0) {
      return initialPaneIds.slice(0, MAX_SPLIT_PANES);
    }
    return sessions.slice(0, MAX_SPLIT_PANES).map((s) => s.id);
  });

  const [focusedId, setFocusedId] = useState<string | null>(() => paneIds[0] ?? null);
  const [focusMode, setFocusMode] = useState(false);
  const [prefixActive, setPrefixActive] = useState(false);
  const [draggedId, setDraggedId] = useState<string | null>(null);
  const prevSessionsLenRef = useRef(sessions.length);

  useEffect(() => {
    const prevLen = prevSessionsLenRef.current;
    prevSessionsLenRef.current = sessions.length;

    const liveIds = new Set(sessions.map((s) => s.id));
    setPaneIds((curr) => {
      const pruned = curr.filter((id) => liveIds.has(id));
      if (prevLen === 0 && sessions.length > 0 && pruned.length === 0) {
        return sessions.slice(0, MAX_SPLIT_PANES).map((s) => s.id);
      }
      return pruned.length === curr.length ? curr : pruned;
    });
  }, [sessions]);

  useEffect(() => {
    if (!jumpToSessionId) {
      return;
    }
    if (sessions.some((s) => s.id === jumpToSessionId)) {
      setPaneIds((curr) => addPaneId(curr, jumpToSessionId));
      setFocusedId(jumpToSessionId);
      setFocusMode(true);
      onConsumeJump?.();
    }
  }, [jumpToSessionId, sessions, onConsumeJump]);

  const sessionMap = useMemo(() => {
    const map = new Map<string, SessionInfo>();
    for (const s of sessions) {
      map.set(s.id, s);
    }
    return map;
  }, [sessions]);

  const activePaneIds = useMemo(
    () => paneIds.filter((id) => sessionMap.has(id)),
    [paneIds, sessionMap],
  );

  useEffect(() => {
    if (focusedId && !activePaneIds.includes(focusedId)) {
      setFocusedId(activePaneIds[0] ?? null);
    } else if (!focusedId && activePaneIds.length > 0) {
      setFocusedId(activePaneIds[0]);
    }
  }, [activePaneIds, focusedId]);

  useEffect(() => {
    if (focusMode && activePaneIds.length <= 1) {
      setFocusMode(false);
    }
  }, [focusMode, activePaneIds.length]);

  const shownPaneIds = useMemo(
    () => visiblePaneIds(activePaneIds, focusedId, effectiveLayout, breakpoint, focusMode),
    [activePaneIds, focusedId, effectiveLayout, breakpoint, focusMode],
  );

  const handleTriggerPrefix = useCallback(() => {
    setPrefixActive(true);
  }, []);

  const handleFocusPane = useCallback((id: string) => {
    setFocusedId(id);
  }, []);

  const handleToggleFocusMode = useCallback(
    (id: string) => {
      setFocusedId(id);
      setFocusMode((prev) => (focusedId === id ? !prev : true));
    },
    [focusedId],
  );

  const handleClosePane = useCallback(
    (id: string) => {
      const next = removePaneId(activePaneIds, id);
      setPaneIds(next);
      setFocusedId((curr) => (curr === id ? (next[0] ?? null) : curr));
      if (next.length <= 1) {
        setFocusMode(false);
      }
      const target = sessionMap.get(id);
      if (onStopSession && target && target.status !== "stopped") {
        setSessionError(null);
        void onStopSession(id).catch((err: unknown) => {
          const msg = err instanceof Error ? err.message : "request failed";
          setSessionError(`Failed to stop session: ${msg}`);
        });
      }
    },
    [activePaneIds, onStopSession, sessionMap],
  );

  const handleSelectTab = useCallback((id: string) => {
    setPaneIds((prev) => addPaneId(prev, id, MAX_SPLIT_PANES));
    setFocusedId(id);
  }, []);

  const handleDropPane = useCallback(
    (targetId: string) => {
      if (!draggedId) {
        return;
      }
      setPaneIds((prev) => reorderPaneIds(prev, draggedId, targetId));
      setDraggedId(null);
    },
    [draggedId],
  );

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (prefixActive) {
        if (e.key === "Shift" || e.key === "Control" || e.key === "Alt" || e.key === "Meta") {
          return;
        }
        e.preventDefault();
        e.stopPropagation();
        const cmd = resolveCommandKey(e.key);
        setPrefixActive(false);
        if (!cmd) {
          return;
        }
        switch (cmd.type) {
          case "toggle_focus_mode":
            if (focusedId || shownPaneIds[0]) {
              setFocusedId((curr) => curr ?? shownPaneIds[0] ?? null);
              setFocusMode((prev) => !prev);
            }
            break;
          case "set_layout":
            setFocusMode(false);
            setLayoutMode(cmd.layout);
            break;
          case "next_pane":
            setFocusedId((curr) => cycleFocusedPane(shownPaneIds, curr, 1));
            break;
          case "prev_pane":
            setFocusedId((curr) => cycleFocusedPane(shownPaneIds, curr, -1));
            break;
          case "cancel":
            break;
        }
        return;
      }

      if (isCommandPrefix(e, isMac)) {
        e.preventDefault();
        e.stopPropagation();
        setPrefixActive(true);
      }
    };

    window.addEventListener("keydown", onKeyDown, true);
    return () => window.removeEventListener("keydown", onKeyDown, true);
  }, [prefixActive, isMac, focusedId, shownPaneIds]);

  const gridColsClass =
    focusMode || effectiveLayout === 1 || shownPaneIds.length <= 1
      ? "acf-panes--cols-1"
      : "acf-panes--cols-2";

  return (
    <div data-testid="sessions-screen" data-breakpoint={breakpoint} style={{ display: "flex", flexDirection: "column", gap: "16px", flex: 1 }}>
      <header className="acf-header">
        <h1 className="acf-h1">
          Sessions <span className="acf-h1__mark">live</span>
        </h1>
        <div className="acf-toolbar">
          {onStartSession && clients.some((c) => !c.broken) ? (
            <>
              <span className="acf-inline-control">
                <select
                  className="acf-select"
                  aria-label="New session client"
                  value={launchClientId || clients.find((c) => !c.broken)?.profile.id || ""}
                  onChange={(e) => setLaunchClientId(e.target.value)}
                >
                  {clients.filter((c) => !c.broken).map((c) => (
                    <option key={c.profile.id} value={c.profile.id}>{c.profile.name}</option>
                  ))}
                </select>
                <HelpTooltip label="New session client" text="Choose which ready client profile to launch a new isolated terminal session for." />
              </span>
              <button
                type="button"
                className="acf-btn acf-btn--primary"
                onClick={() => {
                  const cid = launchClientId || clients.find((c) => !c.broken)?.profile.id || "";
                  if (cid) {
                    setSessionError(null);
                    void onStartSession({ client_id: cid }).catch((err: unknown) => {
                      const msg = err instanceof Error ? err.message : "request failed";
                      setSessionError(`Failed to start session: ${msg}`);
                    });
                  }
                }}
              >
                START SESSION
              </button>
            </>
          ) : null}
          <span className="acf-toolbar__label">LAYOUT</span>
          {LAYOUT_OPTIONS.map((opt) => {
            const disabled = opt.mode > maxAllowed;
            const active = !focusMode && effectiveLayout === opt.mode;
            return (
              <button
                key={opt.mode}
                type="button"
                className={`acf-btn${active ? " acf-btn--active" : ""}`}
                aria-pressed={active}
                disabled={disabled}
                onClick={() => {
                  setFocusMode(false);
                  setLayoutMode(opt.mode);
                }}
              >
                {opt.label}
              </button>
            );
          })}
          {focusMode ? (
            <button
              type="button"
              className="acf-btn acf-btn--active"
              onClick={() => setFocusMode(false)}
            >
              EXIT FOCUS
            </button>
          ) : null}
        </div>
      </header>

      {sessionError ? (
        <div className="acf-banner acf-banner--error" role="alert" data-testid="sessions-error-banner">
          <span>{sessionError}</span>
          <button type="button" className="acf-btn" onClick={() => setSessionError(null)}>
            DISMISS
          </button>
        </div>
      ) : null}

      {prefixActive ? (
        <div className="acf-prefix-banner" role="status" aria-live="polite" data-testid="prefix-banner">
          {isMac ? "CMD+K" : "CTRL+K"} COMMAND MODE: [F] FOCUS MODE · [1/2/4] LAYOUT · [[ / ]] CYCLE PANE · [ESC] CANCEL
        </div>
      ) : null}

      <div className="acf-tablist" role="tablist" aria-label="Open sessions">
        {sessions.map((s) => {
          const isSelected = focusedId === s.id;
          return (
            <div key={s.id} style={{ display: "inline-flex", alignItems: "center", gap: "4px" }}>
              <button
                type="button"
                role="tab"
                aria-selected={isSelected}
                className={`acf-tab${isSelected ? " acf-tab--active" : ""}`}
                onClick={() => handleSelectTab(s.id)}
              >
                <span
                  className="acf-swatch"
                  style={{ backgroundColor: s.clientColor }}
                  aria-hidden="true"
                />
                <span>
                  {s.clientName} · {s.ticket}
                </span>
              </button>
              {s.status === "lost" && onRestartSession ? (
                <button
                  type="button"
                  className="acf-btn acf-btn--primary"
                  aria-label={`Restart ${s.clientName} ${s.ticket}`}
                  onClick={() => void onRestartSession(s.id)}
                >
                  RESTART
                </button>
              ) : null}
            </div>
          );
        })}
      </div>

      {shownPaneIds.length === 0 ? (
        <div className="acf-empty" data-testid="sessions-empty">
          <strong>No active session panes</strong>
          <span>Start a client session from Projects and repos or select a tab above.</span>
        </div>
      ) : (
        <div className={`acf-panes ${gridColsClass}`} data-testid="panes-grid">
          {shownPaneIds.map((id) => {
            const session = sessionMap.get(id);
            if (!session) {
              return null;
            }
            return (
              <TerminalPane
                key={session.id}
                session={session}
                isFocused={focusedId === session.id}
                isFocusMode={focusMode}
                isMac={isMac}
                onFocusPane={handleFocusPane}
                onToggleFocusMode={handleToggleFocusMode}
                onClosePane={handleClosePane}
                onPrefixTrigger={handleTriggerPrefix}
                onDragStart={(dragId) => setDraggedId(dragId)}
                onDragEnd={() => setDraggedId(null)}
                onDropPane={handleDropPane}
              />
            );
          })}
        </div>
      )}
    </div>
  );
}
