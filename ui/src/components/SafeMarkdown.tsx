import type { ReactNode } from "react";

export interface SafeMarkdownProps {
  content: string;
  onWikilinkClick?: (target: string) => void;
}

function isSafeHref(raw: string): boolean {
  const trimmed = raw.trim().toLowerCase();
  return trimmed.startsWith("https://") || trimmed.startsWith("http://") || trimmed.startsWith("mailto:");
}

function stripFrontmatter(md: string): string {
  const norm = md.replace(/\r\n/g, "\n");
  if (!norm.startsWith("---\n")) return norm;
  const end = norm.indexOf("\n---\n", 4);
  if (end < 0) return norm;
  return norm.slice(end + 5);
}

function renderInline(text: string, onWikilinkClick?: (target: string) => void): ReactNode[] {
  const nodes: ReactNode[] = [];
  const pattern = /(\[\[[^\]]+\]\]|`[^`]+`|\*\*[^*]+\*\*|\[[^\]]+\]\([^)]+\))/g;
  let lastIndex = 0;
  let match: RegExpExecArray | null;
  let key = 0;

  while ((match = pattern.exec(text)) !== null) {
    if (match.index > lastIndex) {
      nodes.push(text.slice(lastIndex, match.index));
    }
    const token = match[0];
    if (token.startsWith("[[") && token.endsWith("]]")) {
      const inner = token.slice(2, -2);
      const [ref, label] = inner.split("|");
      const target = ref.split("#")[0].trim();
      nodes.push(
        onWikilinkClick ? (
          <button
            key={key++}
            type="button"
            className="acf-btn"
            style={{ minHeight: "44px", padding: "4px 8px", fontSize: "12px", display: "inline-flex" }}
            onClick={() => onWikilinkClick(target)}
          >
            {label ?? target}
          </button>
        ) : (
          <span key={key++} className="acf-mono">
            [[{label ?? target}]]
          </span>
        ),
      );
    } else if (token.startsWith("`") && token.endsWith("`")) {
      nodes.push(
        <code key={key++} className="acf-mono" style={{ background: "var(--acf-paper-2)", padding: "1px 4px" }}>
          {token.slice(1, -1)}
        </code>,
      );
    } else if (token.startsWith("**") && token.endsWith("**")) {
      nodes.push(<strong key={key++}>{token.slice(2, -2)}</strong>);
    } else if (token.startsWith("[")) {
      const sep = token.indexOf("](");
      const label = token.slice(1, sep);
      const href = token.slice(sep + 2, -1);
      if (isSafeHref(href)) {
        nodes.push(
          <a key={key++} href={href} target="_blank" rel="noopener noreferrer">
            {label}
          </a>,
        );
      } else {
        // Blocked unsafe schemes (javascript:, data:, vbscript:, etc.) rendered safely as literal text (S-24).
        nodes.push(<span key={key++}>{label} ({href})</span>);
      }
    }
    lastIndex = pattern.lastIndex;
  }
  if (lastIndex < text.length) {
    nodes.push(text.slice(lastIndex));
  }
  return nodes;
}

/**
 * SafeMarkdown renders Markdown notes strictly as React text nodes without raw HTML injection.
 * Any raw HTML, <script>, event handlers, or unsafe link schemes are rendered
 * harmlessly as literal text (S-24).
 */
export function SafeMarkdown({ content, onWikilinkClick }: SafeMarkdownProps) {
  const lines = stripFrontmatter(content).split("\n");
  const blocks: ReactNode[] = [];
  let inCode = false;
  let codeLang = "";
  let codeBuf: string[] = [];
  let key = 0;

  const flushCode = () => {
    blocks.push(
      <div key={key++} style={{ border: "1px solid var(--acf-ink)", background: "var(--acf-paper-2)", padding: "10px", marginBottom: "10px" }}>
        {codeLang ? <div className="acf-mono acf-muted" style={{ fontSize: "11px", marginBottom: "4px" }}>{codeLang.toUpperCase()}</div> : null}
        <pre className="acf-mono" style={{ margin: 0, whiteSpace: "pre-wrap", fontSize: "12px" }}>{codeBuf.join("\n")}</pre>
      </div>,
    );
    codeBuf = [];
    codeLang = "";
  };

  for (const line of lines) {
    const trimmed = line.trim();
    if (trimmed.startsWith("```")) {
      if (inCode) {
        flushCode();
        inCode = false;
      } else {
        inCode = true;
        codeLang = trimmed.slice(3).trim();
      }
      continue;
    }
    if (inCode) {
      codeBuf.push(line);
      continue;
    }
    if (!trimmed) continue;
    if (line.startsWith("# ")) {
      blocks.push(<h2 key={key++} className="acf-h2" style={{ fontSize: "18px", marginBottom: "8px" }}>{renderInline(line.slice(2), onWikilinkClick)}</h2>);
    } else if (line.startsWith("## ")) {
      blocks.push(<h3 key={key++} className="acf-h2" style={{ fontSize: "14px", marginTop: "12px", marginBottom: "6px" }}>{renderInline(line.slice(3), onWikilinkClick)}</h3>);
    } else if (line.startsWith("### ")) {
      blocks.push(<h4 key={key++} style={{ fontSize: "13px", fontWeight: 700, marginTop: "10px", marginBottom: "4px" }}>{renderInline(line.slice(4), onWikilinkClick)}</h4>);
    } else if (trimmed.startsWith("- ") || trimmed.startsWith("* ")) {
      blocks.push(
        <div key={key++} style={{ paddingLeft: "14px", marginBottom: "4px" }}>
          • {renderInline(trimmed.slice(2), onWikilinkClick)}
        </div>,
      );
    } else if (trimmed.startsWith("> ")) {
      blocks.push(
        <blockquote key={key++} style={{ margin: "6px 0", paddingLeft: "10px", borderLeft: "3px solid var(--acf-yellow)", color: "var(--acf-muted)" }}>
          {renderInline(trimmed.slice(2), onWikilinkClick)}
        </blockquote>,
      );
    } else {
      blocks.push(<p key={key++} style={{ margin: "0 0 8px 0", lineHeight: 1.5 }}>{renderInline(line, onWikilinkClick)}</p>);
    }
  }
  if (inCode && codeBuf.length > 0) flushCode();

  return <div data-testid="safe-markdown">{blocks}</div>;
}
