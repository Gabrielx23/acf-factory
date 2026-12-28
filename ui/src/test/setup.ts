import "@testing-library/jest-dom/vitest";
import { vi } from "vitest";

vi.mock("@xterm/xterm", () => {
  class MockTerminal {
    cols = 80;
    rows = 24;
    private keyHandler: ((e: KeyboardEvent) => boolean) | null = null;
    open() {}
    loadAddon() {}
    attachCustomKeyEventHandler(fn: (e: KeyboardEvent) => boolean) {
      this.keyHandler = fn;
    }
    onData() {
      return { dispose: () => {} };
    }
    onResize() {
      return { dispose: () => {} };
    }
    write() {}
    focus() {}
    dispose() {}
    triggerKey(e: KeyboardEvent) {
      return this.keyHandler ? this.keyHandler(e) : true;
    }
  }
  return { Terminal: MockTerminal };
});

vi.mock("@xterm/addon-fit", () => {
  class MockFitAddon {
    fit() {}
  }
  return { FitAddon: MockFitAddon };
});

vi.mock("@xterm/addon-webgl", () => {
  class MockWebglAddon {
    onContextLoss() {}
    dispose() {}
  }
  return { WebglAddon: MockWebglAddon };
});

class MockWebSocket {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSING = 2;
  static readonly CLOSED = 3;

  readonly CONNECTING = 0;
  readonly OPEN = 1;
  readonly CLOSING = 2;
  readonly CLOSED = 3;

  readyState = MockWebSocket.CONNECTING;
  binaryType = "blob";
  url: string;

  constructor(url: string) {
    this.url = url;
  }

  addEventListener() {}
  removeEventListener() {}
  send() {}
  close() {
    this.readyState = MockWebSocket.CLOSED;
  }
}

if (typeof globalThis.WebSocket === "undefined" || !("mock" in globalThis.WebSocket)) {
  vi.stubGlobal("WebSocket", MockWebSocket);
}
