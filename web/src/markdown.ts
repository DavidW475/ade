// Small, safe Markdown parser for artifacts written by agents (untrusted input).
//
// Pure function without React or DOM. The result is a tree of plain data that
// components/Markdown.tsx turns into React elements (text nodes only, never HTML):
//   - HTML is never interpreted; `<script>` stays literal text.
//   - Images are never produced; `![alt](url)` stays literal text.
//   - Links only for http://, https:// and mailto: (checked on the normalized URL).
//   - Input is cut at maxSource, and every scan is bounded or memoized, so parsing
//     is linear-ish even for hostile input.

export type Inline =
  | { type: "text"; value: string }
  | { type: "code"; value: string }
  | { type: "strong"; children: Inline[] }
  | { type: "em"; children: Inline[] }
  | { type: "link"; href: string; children: Inline[] };

export interface ListItem {
  content: Inline[];
  sub?: Extract<Block, { type: "list" }>;
}

export type Block =
  | { type: "heading"; level: number; content: Inline[] }
  | { type: "paragraph"; content: Inline[] }
  | { type: "list"; ordered: boolean; items: ListItem[] }
  | { type: "code"; lang: string; value: string }
  | { type: "table"; header: Inline[][]; rows: Inline[][][] }
  | { type: "quote"; content: Inline[] }
  | { type: "hr" };

/** Longest input that is parsed (longer input is cut). */
export const maxSource = 256 * 1024;
const maxInlineDepth = 4;
const maxListDepth = 5;
const maxUrl = 2000;

/** Returns the safe form of a link target or null (only http, https, mailto). */
export function safeHref(raw: string): string | null {
  // Browsers ignore control characters and whitespace inside the scheme ("java\tscript:").
  // eslint-disable-next-line no-control-regex
  const url = raw.replace(/[\u0000-\u0020\u007f-\u009f\u200b-\u200f\u2028\u2029\ufeff]/g, "");
  const l = url.toLowerCase();
  if (l.startsWith("http://") || l.startsWith("https://") || l.startsWith("mailto:")) return url;
  return null;
}

/** Finds the next occurrence of a token; remembers the last result so scans stay linear. */
function finder(src: string) {
  const memo = new Map<string, number>();
  return (token: string, from: number): number => {
    const m = memo.get(token);
    if (m !== undefined && (m === -1 || m >= from)) {
      // m is the nearest occurrence at or after an earlier start; still valid if m >= from
      // (and for -1: there is none after that earlier start, so none after this one).
      return m;
    }
    const i = src.indexOf(token, from);
    memo.set(token, i);
    return i;
  };
}

function pushText(out: Inline[], value: string) {
  if (value === "") return;
  const last = out[out.length - 1];
  if (last?.type === "text") last.value += value;
  else out.push({ type: "text", value });
}

/** Parses inline elements of a text. */
export function parseInline(src: string, depth = 0, allowLinks = true): Inline[] {
  const out: Inline[] = [];
  const find = finder(src);
  let i = 0;
  while (i < src.length) {
    const c = src[i] as string;
    if (c === "\\" && i + 1 < src.length && "\\`*_[]()#+-.!|>~".includes(src[i + 1] as string)) {
      pushText(out, src[i + 1] as string);
      i += 2;
      continue;
    }
    if (c === "`") {
      let n = 1;
      while (src[i + n] === "`") n++;
      const fence = "`".repeat(n);
      const end = find(fence, i + n);
      if (end > 0) {
        out.push({ type: "code", value: src.slice(i + n, end).replace(/^ (.*) $/s, "$1") });
        i = end + n;
        continue;
      }
      pushText(out, fence);
      i += n;
      continue;
    }
    if ((c === "*" || c === "_") && depth < maxInlineDepth) {
      const double = src[i + 1] === c;
      const tok = double ? c + c : c;
      const start = i + tok.length;
      const end = find(tok, start);
      // Intraword underscores (snake_case) are no emphasis; empty or space-led content neither.
      const prev = i > 0 ? (src[i - 1] as string) : " ";
      const intraword = c === "_" && /[A-Za-z0-9]/.test(prev);
      if (end > start && !intraword && !/\s/.test(src[start] as string)) {
        const children = parseInline(src.slice(start, end), depth + 1, allowLinks);
        out.push({ type: double ? "strong" : "em", children });
        i = end + tok.length;
        continue;
      }
      pushText(out, tok);
      i += tok.length;
      continue;
    }
    if (c === "!" && src[i + 1] === "[") {
      // Never an image: the source stays visible as text.
      pushText(out, "![");
      i += 2;
      continue;
    }
    if (c === "[" && allowLinks && depth < maxInlineDepth) {
      const close = find("](", i + 1);
      if (close > 0) {
        const text = src.slice(i + 1, close);
        // Destination up to the matching ")" (balanced, bounded).
        let j = close + 2;
        let level = 1;
        const limit = Math.min(src.length, j + maxUrl);
        while (j < limit) {
          const d = src[j];
          if (d === "(") level++;
          else if (d === ")" && --level === 0) break;
          j++;
        }
        if (level === 0 && !text.includes("[")) {
          const dest = src.slice(close + 2, j).trim();
          const href = safeHref(dest.split(/\s/, 1)[0] ?? "");
          if (href !== null && text !== "") {
            out.push({ type: "link", href, children: parseInline(text, depth + 1, false) });
            i = j + 1;
            continue;
          }
        }
      }
    }
    // Plain text up to the next special character.
    let k = i + 1;
    while (k < src.length && !"\\`*_[!".includes(src[k] as string)) k++;
    pushText(out, src.slice(i, k));
    i = k;
  }
  return out;
}

const fenceRE = /^ {0,3}(`{3,}|~{3,})\s*([^`\s]*)[^`]*$/;
const headingRE = /^ {0,3}(#{1,6})[ \t]+(.*)$/;
const listRE = /^( *)([-*+]|\d{1,9}[.)])[ \t]+(.*)$/;

function isHr(line: string): boolean {
  const t = line.replace(/[ \t]/g, "");
  return t.length >= 3 && line.trim() !== "" && (/^-+$/.test(t) || /^\*+$/.test(t) || /^_+$/.test(t));
}

function splitRow(line: string): string[] {
  let t = line.trim();
  if (t.startsWith("|")) t = t.slice(1);
  if (t.endsWith("|") && !t.endsWith("\\|")) t = t.slice(0, -1);
  const cells: string[] = [];
  let cur = "";
  for (let i = 0; i < t.length; i++) {
    const c = t[i] as string;
    if (c === "\\" && t[i + 1] === "|") {
      cur += "|";
      i++;
    } else if (c === "|") {
      cells.push(cur.trim());
      cur = "";
    } else cur += c;
  }
  cells.push(cur.trim());
  return cells;
}

function isSeparator(line: string): boolean {
  if (!line.includes("-")) return false;
  const cells = splitRow(line);
  return cells.length > 0 && cells.every((c) => /^:?-+:?$/.test(c));
}

function startsTable(lines: string[], i: number): boolean {
  const next = lines[i + 1];
  return (lines[i] as string).includes("|") && next !== undefined && isSeparator(next) && splitRow(lines[i] as string).length === splitRow(next).length;
}

function startsBlock(lines: string[], i: number): boolean {
  const l = lines[i] as string;
  return fenceRE.test(l) || headingRE.test(l) || listRE.test(l) || l.trimStart().startsWith(">") || isHr(l) || startsTable(lines, i);
}

function parseList(lines: string[], start: number, depth: number): { block: Extract<Block, { type: "list" }>; next: number } {
  const first = listRE.exec(lines[start] as string) as RegExpExecArray;
  const base = (first[1] as string).length;
  const ordered = /^\d/.test(first[2] as string);
  const items: ListItem[] = [];
  let i = start;
  while (i < lines.length) {
    const m = listRE.exec(lines[i] as string);
    if (!m || (m[1] as string).length !== base || /^\d/.test(m[2] as string) !== ordered) break;
    let text = m[3] as string;
    i++;
    const subLines: string[] = [];
    // Continuation lines and nested lists: indented deeper than the marker, up to a blank line.
    while (i < lines.length) {
      const l = lines[i] as string;
      if (l.trim() === "") break;
      const indent = l.length - l.trimStart().length;
      if (indent <= base) break;
      if (listRE.test(l)) subLines.push(l);
      else if (subLines.length === 0) text += " " + l.trim();
      else subLines[subLines.length - 1] += " " + l.trim();
      i++;
    }
    const item: ListItem = { content: parseInline(text.trim()) };
    if (subLines.length > 0) {
      if (depth < maxListDepth) item.sub = parseList(subLines, 0, depth + 1).block;
      else item.content.push(...parseInline(" " + subLines.map((s) => s.trim()).join(" ")));
    }
    items.push(item);
  }
  return { block: { type: "list", ordered, items }, next: i };
}

/** Parses Markdown into blocks. */
export function parseMarkdown(source: string): Block[] {
  const lines = source.slice(0, maxSource).replace(/\r\n?/g, "\n").split("\n");
  const blocks: Block[] = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i] as string;
    if (line.trim() === "") {
      i++;
      continue;
    }
    const fence = fenceRE.exec(line);
    if (fence) {
      const mark = fence[1] as string;
      const body: string[] = [];
      i++;
      while (i < lines.length) {
        const t = (lines[i] as string).trim();
        if (t.startsWith(mark[0] as string) && t.length >= mark.length && t.replaceAll(mark[0] as string, "") === "") break;
        body.push(lines[i] as string);
        i++;
      }
      i++; // closing fence (or end of input)
      blocks.push({ type: "code", lang: fence[2] ?? "", value: body.join("\n") });
      continue;
    }
    const h = headingRE.exec(line);
    if (h) {
      blocks.push({ type: "heading", level: (h[1] as string).length, content: parseInline((h[2] as string).replace(/[ \t]+#+[ \t]*$/, "").trim()) });
      i++;
      continue;
    }
    if (isHr(line)) {
      blocks.push({ type: "hr" });
      i++;
      continue;
    }
    if (startsTable(lines, i)) {
      const header = splitRow(line).map((c) => parseInline(c));
      i += 2;
      const rows: Inline[][][] = [];
      while (i < lines.length && (lines[i] as string).trim() !== "" && (lines[i] as string).includes("|")) {
        const cells = splitRow(lines[i] as string).map((c) => parseInline(c));
        while (cells.length < header.length) cells.push([]);
        rows.push(cells.slice(0, header.length));
        i++;
      }
      blocks.push({ type: "table", header, rows });
      continue;
    }
    if (line.trimStart().startsWith(">")) {
      const body: string[] = [];
      while (i < lines.length && (lines[i] as string).trimStart().startsWith(">")) {
        body.push((lines[i] as string).trimStart().replace(/^> ?/, ""));
        i++;
      }
      blocks.push({ type: "quote", content: parseInline(body.join(" ").trim()) });
      continue;
    }
    if (listRE.test(line)) {
      const { block, next } = parseList(lines, i, 0);
      blocks.push(block);
      i = next;
      continue;
    }
    const para: string[] = [line.trim()];
    i++;
    while (i < lines.length && (lines[i] as string).trim() !== "" && !startsBlock(lines, i)) {
      para.push((lines[i] as string).trim());
      i++;
    }
    blocks.push({ type: "paragraph", content: parseInline(para.join(" ")) });
  }
  return blocks;
}
