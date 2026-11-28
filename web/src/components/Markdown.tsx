import type { ReactNode } from "react";
import { parseMarkdown, type Block, type Inline } from "../markdown";

// Renders the tree of markdown.ts as React elements. Only text nodes and fixed elements –
// never dangerouslySetInnerHTML –, so agent-written content cannot inject HTML or scripts.

function inline(nodes: Inline[]): ReactNode {
  return nodes.map((n, i) => {
    switch (n.type) {
      case "text":
        return n.value;
      case "code":
        return <code key={i}>{n.value}</code>;
      case "strong":
        return <strong key={i}>{inline(n.children)}</strong>;
      case "em":
        return <em key={i}>{inline(n.children)}</em>;
      case "link":
        return (
          <span key={i}>
            <a href={n.href} target="_blank" rel="noreferrer noopener">
              {inline(n.children)}
            </a>
            <span className="muted mono"> ({n.href})</span>
          </span>
        );
    }
  });
}

function list(b: Extract<Block, { type: "list" }>, key?: number): ReactNode {
  const items = b.items.map((it, i) => (
    <li key={i}>
      {inline(it.content)}
      {it.sub && list(it.sub)}
    </li>
  ));
  return b.ordered ? <ol key={key}>{items}</ol> : <ul key={key}>{items}</ul>;
}

function block(b: Block, i: number): ReactNode {
  switch (b.type) {
    case "heading": {
      // Level 1 starts at h3 so the page's own headings keep their rank.
      const Tag = `h${Math.min(6, b.level + 2)}` as "h3" | "h4" | "h5" | "h6";
      return <Tag key={i}>{inline(b.content)}</Tag>;
    }
    case "paragraph":
      return <p key={i}>{inline(b.content)}</p>;
    case "list":
      return list(b, i);
    case "code":
      return (
        <pre key={i} className="artifact">
          <code>{b.value}</code>
        </pre>
      );
    case "table":
      return (
        <div key={i} className="tablewrap">
          <table>
            <thead>
              <tr>
                {b.header.map((c, j) => (
                  <th key={j}>{inline(c)}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {b.rows.map((r, j) => (
                <tr key={j}>
                  {r.map((c, k) => (
                    <td key={k}>{inline(c)}</td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      );
    case "quote":
      return <blockquote key={i}>{inline(b.content)}</blockquote>;
    case "hr":
      return <hr key={i} />;
  }
}

/** Markdown from an untrusted source: no HTML, no images, links only http(s) and mailto. */
export function Markdown({ source }: { source: string }) {
  return <div className="markdown">{parseMarkdown(source).map(block)}</div>;
}
