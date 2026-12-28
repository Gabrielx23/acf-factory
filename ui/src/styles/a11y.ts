export const ACF_TOKENS = {
  yellow: "#FFD600",
  ink: "#111111",
  olive: "#7A6300",
  oliveDark: "#6B5600",
  paper: "#FFFFFF",
  paper2: "#F5F3EA",
  muted: "#6B6A63",
  navMuted: "#B8B7AE",
  badgeIdle: "#DCDBD3",
  danger: "#B42318",
} as const;

export const MIN_HIT_TARGET_PX = 44;
export const MIN_CONTRAST_AA = 4.5;

function parseHexColor(hex: string): [number, number, number] {
  const clean = hex.trim().replace(/^#/, "");
  if (clean.length !== 6) {
    throw new Error(`Expected 6-digit hex color, got "${hex}"`);
  }
  const r = Number.parseInt(clean.slice(0, 2), 16);
  const g = Number.parseInt(clean.slice(2, 4), 16);
  const b = Number.parseInt(clean.slice(4, 6), 16);
  if ([r, g, b].some((v) => Number.isNaN(v))) {
    throw new Error(`Invalid hex color "${hex}"`);
  }
  return [r, g, b];
}

function relativeLuminance(hex: string): number {
  const [r, g, b] = parseHexColor(hex).map((channel) => {
    const c = channel / 255;
    return c <= 0.03928 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4);
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

export function contrastRatio(foregroundHex: string, backgroundHex: string): number {
  const l1 = relativeLuminance(foregroundHex);
  const l2 = relativeLuminance(backgroundHex);
  const lighter = Math.max(l1, l2);
  const darker = Math.min(l1, l2);
  return (lighter + 0.05) / (darker + 0.05);
}

export function meetsWCAGAA(foregroundHex: string, backgroundHex: string): boolean {
  return contrastRatio(foregroundHex, backgroundHex) >= MIN_CONTRAST_AA;
}

export function meetsMinHitTarget(widthPx: number, heightPx: number): boolean {
  return widthPx >= MIN_HIT_TARGET_PX && heightPx >= MIN_HIT_TARGET_PX;
}
