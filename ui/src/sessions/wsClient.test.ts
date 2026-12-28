import { afterEach, describe, expect, it, vi } from "vitest";
import { buildTerminalWSUrl, connectTerminalSocket } from "./wsClient";

class FakeWebSocket {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSING = 2;
  static readonly CLOSED = 3;

  readonly CONNECTING = 0;
  readonly OPEN = 1;
  readonly CLOSING = 2;
  readonly CLOSED = 3;

  readyState = FakeWebSocket.CONNECTING;
  binaryType = "blob";
  url: string;
  sent: string[] = [];
  closed = false;
  private listeners = new Map<string, Array<(event: unknown) => void>>();

  constructor(url: string) {
    this.url = url;
    FakeWebSocket.instances.push(this);
  }

  static instances: FakeWebSocket[] = [];

  addEventListener(type: string, fn: (event: unknown) => void) {
    const list = this.listeners.get(type) ?? [];
    list.push(fn);
    this.listeners.set(type, list);
  }

  send(data: string) {
    this.sent.push(data);
  }

  close() {
    this.closed = true;
    this.readyState = FakeWebSocket.CLOSED;
    this.emit("close", {});
  }

  emit(type: string, event: unknown) {
    if (type === "open") {
      this.readyState = FakeWebSocket.OPEN;
    }
    for (const fn of this.listeners.get(type) ?? []) {
      fn(event);
    }
  }
}

describe("wsClient", () => {
  afterEach(() => {
    FakeWebSocket.instances = [];
    vi.unstubAllGlobals();
  });

  it("builds ws and wss terminal URLs with encoded session id", () => {
    expect(
      buildTerminalWSUrl("sess/1", { protocol: "http:", host: "127.0.0.1:3000" }),
    ).toBe("ws://127.0.0.1:3000/api/terminals/sess%2F1/ws");

    expect(
      buildTerminalWSUrl("s2", { protocol: "https:", host: "localhost:8443" }),
    ).toBe("wss://localhost:8443/api/terminals/s2/ws");
  });

  it("does not send unsolicited focus on open and frames focus/resize/input messages", () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);

    const received: Array<Uint8Array | string> = [];
    const statuses: boolean[] = [];
    let openedCount = 0;

    const client = connectTerminalSocket("s1", {
      onData: (chunk) => received.push(chunk),
      onStatusChange: (connected) => statuses.push(connected),
      onOpen: () => {
        openedCount += 1;
      },
    });

    const ws = FakeWebSocket.instances[0];
    expect(ws).toBeDefined();
    expect(ws.url).toContain("/api/terminals/s1/ws");
    expect(ws.binaryType).toBe("arraybuffer");

    // Calls while CONNECTING must be ignored.
    client.sendFocus();
    expect(ws.sent).toEqual([]);

    // Opening socket must NOT send unsolicited focus.
    ws.emit("open", {});
    expect(openedCount).toBe(1);
    expect(statuses).toEqual([true]);
    expect(ws.sent).toEqual([]);

    // Explicit framing once OPEN.
    client.sendFocus();
    client.sendResize(120, 40);
    client.sendInput("ls -la\r");
    expect(ws.sent).toEqual([
      JSON.stringify({ type: "focus" }),
      JSON.stringify({ type: "resize", cols: 120, rows: 40 }),
      JSON.stringify({ type: "input", data: "ls -la\r" }),
    ]);

    const bytes = new Uint8Array([65, 66]).buffer;
    ws.emit("message", { data: bytes });
    ws.emit("message", { data: "hello" });
    expect(received).toHaveLength(2);
    expect(received[0]).toBeInstanceOf(Uint8Array);
    expect(received[1]).toBe("hello");

    client.close();
    expect(ws.closed).toBe(true);
    expect(statuses).toEqual([true, false]);
  });
});
