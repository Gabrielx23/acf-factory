import { describe, expect, it } from "vitest";
import {
  MAX_SPLIT_PANES,
  addPaneId,
  clampLayoutMode,
  cycleFocusedPane,
  getBreakpoint,
  maxPanesForBreakpoint,
  reorderPaneIds,
  visiblePaneIds,
} from "./layout";

describe("sessions layout", () => {
  it("resolves responsive breakpoints at 1280px and 768px", () => {
    expect(getBreakpoint(1440)).toBe("desktop");
    expect(getBreakpoint(1280)).toBe("desktop");
    expect(getBreakpoint(1279)).toBe("tablet");
    expect(getBreakpoint(768)).toBe("tablet");
    expect(getBreakpoint(767)).toBe("mobile");
    expect(getBreakpoint(375)).toBe("mobile");
  });

  it("clamps layout mode to breakpoint maximums", () => {
    expect(maxPanesForBreakpoint("desktop")).toBe(4);
    expect(maxPanesForBreakpoint("tablet")).toBe(2);
    expect(maxPanesForBreakpoint("mobile")).toBe(1);

    expect(clampLayoutMode(4, "desktop")).toBe(4);
    expect(clampLayoutMode(4, "tablet")).toBe(2);
    expect(clampLayoutMode(2, "tablet")).toBe(2);
    expect(clampLayoutMode(4, "mobile")).toBe(1);
    expect(clampLayoutMode(2, "mobile")).toBe(1);
  });

  it("enforces max 4 split panes when adding panes", () => {
    let panes: string[] = [];
    for (const id of ["s1", "s2", "s3", "s4", "s5"]) {
      panes = addPaneId(panes, id, MAX_SPLIT_PANES);
    }
    expect(panes).toHaveLength(4);
    expect(panes).toEqual(["s1", "s2", "s3", "s5"]);
  });

  it("reorders panes on drag and drop", () => {
    expect(reorderPaneIds(["s1", "s2", "s3", "s4"], "s1", "s3")).toEqual(["s2", "s3", "s1", "s4"]);
    expect(reorderPaneIds(["s1", "s2"], "s1", "s1")).toEqual(["s1", "s2"]);
    expect(reorderPaneIds(["s1", "s2"], "s1", "missing")).toEqual(["s1", "s2"]);
  });

  it("shows only focused pane in focus mode and keeps focused pane visible when clamped", () => {
    const panes = ["s1", "s2", "s3", "s4"];
    expect(visiblePaneIds(panes, "s3", 4, "desktop", true)).toEqual(["s3"]);
    expect(visiblePaneIds(panes, "s3", 4, "tablet", false)).toEqual(["s1", "s3"]);
    expect(visiblePaneIds(panes, "s3", 4, "mobile", false)).toEqual(["s3"]);
  });

  it("cycles focused pane forward and backward", () => {
    const panes = ["s1", "s2", "s3"];
    expect(cycleFocusedPane(panes, "s1", 1)).toBe("s2");
    expect(cycleFocusedPane(panes, "s3", 1)).toBe("s1");
    expect(cycleFocusedPane(panes, "s1", -1)).toBe("s3");
    expect(cycleFocusedPane([], null, 1)).toBeNull();
  });
});
