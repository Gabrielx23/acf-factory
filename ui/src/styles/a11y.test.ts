import { describe, expect, it } from "vitest";
import { ACF_TOKENS, contrastRatio, meetsMinHitTarget, meetsWCAGAA } from "./a11y";

describe("ACF accessibility tokens", () => {
  it("meets >= 4.5:1 WCAG AA contrast across all foreground/background pairs", () => {
    const pairs: Array<[string, string, string]> = [
      ["ink on paper", ACF_TOKENS.ink, ACF_TOKENS.paper],
      ["ink on paper2", ACF_TOKENS.ink, ACF_TOKENS.paper2],
      ["ink on yellow", ACF_TOKENS.ink, ACF_TOKENS.yellow],
      ["yellow on ink", ACF_TOKENS.yellow, ACF_TOKENS.ink],
      ["paper on oliveDark", ACF_TOKENS.paper, ACF_TOKENS.oliveDark],
      ["paper on danger", ACF_TOKENS.paper, ACF_TOKENS.danger],
      ["muted on paper", ACF_TOKENS.muted, ACF_TOKENS.paper],
      ["muted on paper2", ACF_TOKENS.muted, ACF_TOKENS.paper2],
      ["navMuted on ink", ACF_TOKENS.navMuted, ACF_TOKENS.ink],
    ];

    for (const [label, fg, bg] of pairs) {
      expect(contrastRatio(fg, bg), `${label} contrast`).toBeGreaterThanOrEqual(4.5);
      expect(meetsWCAGAA(fg, bg), `${label} WCAG AA`).toBe(true);
    }
  });

  it("enforces >= 44px minimum hit targets", () => {
    expect(meetsMinHitTarget(44, 44)).toBe(true);
    expect(meetsMinHitTarget(120, 44)).toBe(true);
    expect(meetsMinHitTarget(43, 44)).toBe(false);
    expect(meetsMinHitTarget(44, 40)).toBe(false);
  });
});
