import { describe, expect, it } from "vitest";
import { isCommandPrefix, resolveCommandKey } from "./keyboard";

describe("sessions keyboard prefix", () => {
  it("matches Cmd+K on macOS and Ctrl+K on Linux", () => {
    expect(
      isCommandPrefix({ key: "k", metaKey: true, ctrlKey: false, altKey: false, shiftKey: false }, true),
    ).toBe(true);
    expect(
      isCommandPrefix({ key: "k", metaKey: false, ctrlKey: true, altKey: false, shiftKey: false }, false),
    ).toBe(true);

    // Opposite platform modifiers should not trigger prefix.
    expect(
      isCommandPrefix({ key: "k", metaKey: false, ctrlKey: true, altKey: false, shiftKey: false }, true),
    ).toBe(false);
    expect(
      isCommandPrefix({ key: "k", metaKey: true, ctrlKey: false, altKey: false, shiftKey: false }, false),
    ).toBe(false);
  });

  it("passes Ctrl+C, Ctrl+D, and Esc through without intercepting", () => {
    for (const isMac of [true, false]) {
      expect(
        isCommandPrefix({ key: "c", metaKey: false, ctrlKey: true, altKey: false, shiftKey: false }, isMac),
      ).toBe(false);
      expect(
        isCommandPrefix({ key: "d", metaKey: false, ctrlKey: true, altKey: false, shiftKey: false }, isMac),
      ).toBe(false);
      expect(
        isCommandPrefix({ key: "Escape", metaKey: false, ctrlKey: false, altKey: false, shiftKey: false }, isMac),
      ).toBe(false);
    }
  });

  it("resolves command keys when prefix is active", () => {
    expect(resolveCommandKey("f")).toEqual({ type: "toggle_focus_mode" });
    expect(resolveCommandKey("1")).toEqual({ type: "set_layout", layout: 1 });
    expect(resolveCommandKey("2")).toEqual({ type: "set_layout", layout: 2 });
    expect(resolveCommandKey("4")).toEqual({ type: "set_layout", layout: 4 });
    expect(resolveCommandKey("]")).toEqual({ type: "next_pane" });
    expect(resolveCommandKey("[")).toEqual({ type: "prev_pane" });
    expect(resolveCommandKey("Escape")).toEqual({ type: "cancel" });
    expect(resolveCommandKey("x")).toBeNull();
  });
});
