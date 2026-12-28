export interface TerminalSocket {
  sendFocus(): void;
  sendResize(cols: number, rows: number): void;
  sendInput(data: string): void;
  close(): void;
}

export interface TerminalSocketCallbacks {
  onData: (chunk: Uint8Array | string) => void;
  onOpen?: (socket: TerminalSocket) => void;
  onStatusChange?: (connected: boolean, detail?: string) => void;
}

export function buildTerminalWSUrl(sessionId: string, loc?: Pick<Location, "protocol" | "host">): string {
  const target = loc ?? window.location;
  const wsProto = target.protocol === "https:" ? "wss:" : "ws:";
  return `${wsProto}//${target.host}/api/terminals/${encodeURIComponent(sessionId)}/ws`;
}

export function connectTerminalSocket(
  sessionId: string,
  callbacks: TerminalSocketCallbacks,
): TerminalSocket {
  if (typeof WebSocket === "undefined") {
    return {
      sendFocus: () => {},
      sendResize: () => {},
      sendInput: () => {},
      close: () => {},
    };
  }

  const ws = new WebSocket(buildTerminalWSUrl(sessionId));
  ws.binaryType = "arraybuffer";

  const sendJSON = (payload: unknown) => {
    if (ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify(payload));
    }
  };

  const socket: TerminalSocket = {
    sendFocus: () => sendJSON({ type: "focus" }),
    sendResize: (cols, rows) => sendJSON({ type: "resize", cols, rows }),
    sendInput: (data) => sendJSON({ type: "input", data }),
    close: () => ws.close(),
  };

  ws.addEventListener("open", () => {
    callbacks.onStatusChange?.(true, "connected");
    callbacks.onOpen?.(socket);
  });

  ws.addEventListener("close", (ev) => {
    const detail = ev.code ? `closed (${ev.code})` : "disconnected";
    callbacks.onStatusChange?.(false, detail);
  });

  ws.addEventListener("error", () => {
    callbacks.onStatusChange?.(false, "connection error");
  });

  ws.addEventListener("message", (event) => {
    if (event.data instanceof ArrayBuffer) {
      callbacks.onData(new Uint8Array(event.data));
    } else if (typeof event.data === "string") {
      callbacks.onData(event.data);
    }
  });

  return socket;
}
