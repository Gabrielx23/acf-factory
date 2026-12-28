import type { SessionInfo, SessionStatus } from "../sessions/types";

const STATUS_LABELS: Record<SessionStatus, string> = {
  running: "RUNNING",
  needs_input: "NEEDS INPUT",
  idle: "IDLE",
  stopped: "STOPPED",
  lost: "LOST",
  error: "ERROR",
};

export interface IdentityFrameProps {
  session: SessionInfo;
  isFocused: boolean;
  isFocusMode: boolean;
  onFocusPane: (sessionId: string) => void;
  onToggleFocusMode: (sessionId: string) => void;
  onClosePane: (sessionId: string) => void;
  onDragStart: (sessionId: string) => void;
  onDragEnd?: () => void;
}

export function IdentityFrame({
  session,
  isFocused,
  isFocusMode,
  onFocusPane,
  onToggleFocusMode,
  onClosePane,
  onDragStart,
  onDragEnd,
}: IdentityFrameProps) {
  const statusLabel = STATUS_LABELS[session.status] ?? session.status.toUpperCase();
  const metaText = `${session.harness} · ${session.ticket} · ${session.repoName}`;

  return (
    <div
      className="acf-pane__header"
      draggable
      onDragStart={(e) => {
        e.dataTransfer?.setData("text/plain", session.id);
        onDragStart(session.id);
      }}
      onDragEnd={() => onDragEnd?.()}
      onClick={() => onFocusPane(session.id)}
      data-testid={`identity-frame-${session.id}`}
    >
      <span
        className="acf-swatch"
        style={{ backgroundColor: session.clientColor }}
        aria-hidden="true"
        data-testid={`client-color-${session.id}`}
      />
      <span className="acf-pane__client">{session.clientName}</span>
      <span className="acf-pane__meta" title={metaText}>
        {metaText}
      </span>
      <span
        className={`acf-status-badge acf-status-badge--${session.status}`}
        data-testid={`status-badge-${session.id}`}
      >
        {statusLabel}
      </span>
      <button
        type="button"
        className={`acf-btn${isFocused && isFocusMode ? " acf-btn--active" : ""}`}
        aria-pressed={isFocused && isFocusMode}
        aria-label={`${isFocused && isFocusMode ? "Exit focus" : "Focus"} ${session.clientName} ${metaText}`}
        onMouseDown={(e) => e.stopPropagation()}
        onClick={(e) => {
          e.stopPropagation();
          onToggleFocusMode(session.id);
        }}
      >
        {isFocused && isFocusMode ? "UNFOCUS" : "FOCUS"}
      </button>
      <button
        type="button"
        className="acf-btn"
        aria-label={`Close ${session.clientName} ${metaText}`}
        onMouseDown={(e) => e.stopPropagation()}
        onClick={(e) => {
          e.stopPropagation();
          onClosePane(session.id);
        }}
      >
        CLOSE
      </button>
    </div>
  );
}
