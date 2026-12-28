import { useEffect, useRef, useState } from "react";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import { WebglAddon } from "@xterm/addon-webgl";
import "@xterm/xterm/css/xterm.css";

import type { SessionInfo } from "../sessions/types";
import { isCommandPrefix } from "../sessions/keyboard";
import { connectTerminalSocket, type TerminalSocket } from "../sessions/wsClient";
import { IdentityFrame } from "./IdentityFrame";

export interface TerminalPaneProps {
  session: SessionInfo;
  isFocused: boolean;
  isFocusMode: boolean;
  isMac: boolean;
  onFocusPane: (sessionId: string) => void;
  onToggleFocusMode: (sessionId: string) => void;
  onClosePane: (sessionId: string) => void;
  onPrefixTrigger: () => void;
  onDragStart: (sessionId: string) => void;
  onDragEnd?: () => void;
  onDropPane: (targetSessionId: string) => void;
}

export function TerminalPane({
  session,
  isFocused,
  isFocusMode,
  isMac,
  onFocusPane,
  onToggleFocusMode,
  onClosePane,
  onPrefixTrigger,
  onDragStart,
  onDragEnd,
  onDropPane,
}: TerminalPaneProps) {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const termRef = useRef<Terminal | null>(null);
  const socketRef = useRef<TerminalSocket | null>(null);
  const isFocusedRef = useRef(isFocused);
  isFocusedRef.current = isFocused;
  const prefixRef = useRef(onPrefixTrigger);
  prefixRef.current = onPrefixTrigger;
  const [connState, setConnState] = useState<"connecting" | "connected" | "disconnected">("connecting");
  const [connDetail, setConnDetail] = useState<string>("");
  const [reconnectSeq, setReconnectSeq] = useState<number>(0);

  useEffect(() => {
    const container = hostRef.current;
    if (!container) {
      return;
    }

    setConnState("connecting");
    setConnDetail("");

    const term = new Terminal({
      cursorBlink: true,
      fontFamily: '"JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, monospace',
      fontSize: 13,
      lineHeight: 1.4,
      scrollback: 10000,
      theme: {
        background: "#111111",
        foreground: "#F5F3EA",
        cursor: "#FFD600",
        selectionBackground: "#7A6300",
      },
    });
    const fitAddon = new FitAddon();
    term.loadAddon(fitAddon);

    try {
      term.open(container);
      try {
        const webgl = new WebglAddon();
        webgl.onContextLoss(() => {
          webgl.dispose();
        });
        term.loadAddon(webgl);
      } catch {
        // Canvas/DOM renderer fallback when WebGL is unavailable.
      }
    } catch {
      // Headless/jsdom test environments without canvas context.
    }

    term.attachCustomKeyEventHandler((e) => {
      if (e.type === "keydown" && isCommandPrefix(e, isMac)) {
        prefixRef.current();
        return false;
      }
      return true;
    });

    const socket = connectTerminalSocket(session.id, {
      onData: (chunk) => {
        term.write(chunk);
      },
      onStatusChange: (connected, detail) => {
        setConnState(connected ? "connected" : "disconnected");
        setConnDetail(detail ?? "");
      },
      onOpen: (openedSocket) => {
        try {
          fitAddon.fit();
        } catch {
          // Headless/jsdom test environments without canvas context.
        }
        if (isFocusedRef.current) {
          openedSocket.sendFocus();
          openedSocket.sendResize(term.cols, term.rows);
          term.focus();
        }
      },
    });

    const dataSub = term.onData((data) => {
      socket.sendInput(data);
    });

    const resizeSub = term.onResize(({ cols, rows }) => {
      socket.sendResize(cols, rows);
    });

    try {
      fitAddon.fit();
    } catch {
      // Headless/jsdom test environments without canvas context.
    }

    let observer: ResizeObserver | null = null;
    if (typeof ResizeObserver !== "undefined") {
      observer = new ResizeObserver(() => {
        try {
          fitAddon.fit();
        } catch {
          // Ignore fit errors when container is detached.
        }
      });
      observer.observe(container);
    }

    termRef.current = term;
    socketRef.current = socket;

    return () => {
      observer?.disconnect();
      dataSub.dispose();
      resizeSub.dispose();
      socket.close();
      term.dispose();
      termRef.current = null;
      socketRef.current = null;
    };
  }, [session.id, isMac, reconnectSeq]);

  useEffect(() => {
    isFocusedRef.current = isFocused;
    if (isFocused) {
      socketRef.current?.sendFocus();
      if (termRef.current) {
        socketRef.current?.sendResize(termRef.current.cols, termRef.current.rows);
        termRef.current.focus();
      }
    }
  }, [isFocused]);

  const paneClasses = [
    "acf-pane",
    isFocused ? "acf-pane--focused" : "",
    isFocusMode ? "acf-pane--focus-mode" : "",
  ]
    .filter(Boolean)
    .join(" ");

  return (
    <section
      className={paneClasses}
      aria-label={`${session.clientName} session, ${session.harness} · ${session.ticket} · ${session.repoName}`}
      data-focused={isFocused ? "true" : "false"}
      data-testid={`terminal-pane-${session.id}`}
      onMouseDown={() => onFocusPane(session.id)}
      onDragOver={(e) => e.preventDefault()}
      onDrop={(e) => {
        e.preventDefault();
        onDropPane(session.id);
      }}
    >
      <IdentityFrame
        session={session}
        isFocused={isFocused}
        isFocusMode={isFocusMode}
        onFocusPane={onFocusPane}
        onToggleFocusMode={onToggleFocusMode}
        onClosePane={onClosePane}
        onDragStart={onDragStart}
        onDragEnd={onDragEnd}
      />
      <div
        ref={hostRef}
        className="acf-pane__terminal"
        data-testid={`xterm-host-${session.id}`}
        onMouseDown={() => {
          onFocusPane(session.id);
          socketRef.current?.sendFocus();
          termRef.current?.focus();
        }}
      />
      <div className="acf-pane__footer">
        <span>container</span>
        {session.memoryLabel ? <span>{session.memoryLabel}</span> : null}
        {session.networkLabel ? <span>{session.networkLabel}</span> : null}
        <span
          className={`acf-pane__ws acf-pane__ws--${connState}`}
          data-testid={`ws-status-${session.id}`}
        >
          {connState === "connecting"
            ? "WS: CONNECTING"
            : connState === "connected"
              ? "WS: CONNECTED"
              : `WS: DISCONNECTED${connDetail ? ` (${connDetail})` : ""}`}
        </span>
        {connState === "disconnected" ? (
          <button
            type="button"
            className="acf-pane__reconnect"
            onMouseDown={(e) => e.stopPropagation()}
            onClick={() => setReconnectSeq((n) => n + 1)}
          >
            RECONNECT
          </button>
        ) : null}
      </div>
    </section>
  );
}
