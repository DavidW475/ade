import assert from "node:assert/strict";
import { test } from "node:test";
import { parseMarkdown, safeHref, type Block, type Inline } from "./markdown.ts";

/** All inline nodes of a tree, flattened. */
function inlines(blocks: Block[]): Inline[] {
  const out: Inline[] = [];
  const walk = (list: Inline[]) => {
    for (const n of list) {
      out.push(n);
      if ("children" in n) walk(n.children);
    }
  };
  const walkList = (b: Extract<Block, { type: "list" }>) => {
    for (const it of b.items) {
      walk(it.content);
      if (it.sub) walkList(it.sub);
    }
  };
  for (const b of blocks) {
    if (b.type === "paragraph" || b.type === "heading" || b.type === "quote") walk(b.content);
    else if (b.type === "list") walkList(b);
    else if (b.type === "table") {
      for (const c of b.header) walk(c);
      for (const r of b.rows) for (const c of r) walk(c);
    }
  }
  return out;
}

const kinds = (src: string) => new Set(inlines(parseMarkdown(src)).map((n) => n.type));
const text = (src: string) =>
  inlines(parseMarkdown(src))
    .filter((n) => n.type === "text")
    .map((n) => (n as { value: string }).value)
    .join("");

test("HTML stays literal text", () => {
  for (const src of ["<script>alert(1)</script>", "<img src=x onerror=alert(1)>", "<b>x</b>", "<a href=\"javascript:alert(1)\">x</a>"]) {
    assert.deepEqual([...kinds(src)], ["text"], src);
    assert.equal(text(src), src);
  }
});

test("images are never rendered", () => {
  const src = "![a](https://x/y.png)";
  assert.ok(!kinds(src).has("image" as never));
  assert.equal(text(src), src);
  assert.ok(!kinds(src).has("link"), "image source must not become a link either");
});

test("unsafe link targets are not links", () => {
  for (const u of ["javascript:alert(1)", "JavaScript:alert(1)", " javascript:alert(1)", "java\tscript:alert(1)", "data:text/html,<b>", "vbscript:x", "/relative", "//host/x", "file:///etc/passwd"]) {
    const k = kinds(`[x](${u})`);
    assert.ok(!k.has("link"), u);
  }
});

test("safe links keep their target", () => {
  const n = inlines(parseMarkdown("see [x](https://example.com/a?b=1) and [m](mailto:a@b.c)"));
  const links = n.filter((x) => x.type === "link");
  assert.deepEqual(links.map((l) => (l as { href: string }).href), ["https://example.com/a?b=1", "mailto:a@b.c"]);
  assert.equal(safeHref("HTTP://x"), "HTTP://x");
  assert.equal(safeHref("ftp://x"), null);
});

test("headings, emphasis, code", () => {
  const b = parseMarkdown("## Title\n\nSome **bold _and em_** and `a **b**` here.\n");
  assert.equal(b[0]?.type, "heading");
  assert.equal((b[0] as { level: number }).level, 2);
  const code = inlines(b).find((n) => n.type === "code") as { value: string };
  assert.equal(code.value, "a **b**");
  const strong = inlines(b).find((n) => n.type === "strong") as { children: Inline[] };
  assert.ok(strong.children.some((c) => c.type === "em"));
});

test("code fence content is raw", () => {
  const b = parseMarkdown("```go\nx := <b>**a**</b>\n\n```\nafter");
  assert.deepEqual(b[0], { type: "code", lang: "go", value: "x := <b>**a**</b>\n" });
  assert.equal(b[1]?.type, "paragraph");
  // Unclosed fence: the rest is code.
  assert.equal(parseMarkdown("```\nabc")[0]?.type, "code");
});

test("tables and lists", () => {
  const t = parseMarkdown("| a | b |\n|---|:-:|\n| 1 | **2** |\n| 3 |\n")[0];
  assert.equal(t?.type, "table");
  assert.equal((t as { header: unknown[] }).header.length, 2);
  assert.equal((t as { rows: unknown[][] }).rows.length, 2);
  const l = parseMarkdown("- one\n- two\n  - nested\n\n1. a\n2. b")[0];
  assert.equal(l?.type, "list");
  assert.equal((l as { items: unknown[] }).items.length, 2);
  assert.ok((l as { items: { sub?: unknown }[] }).items[1]?.sub);
  const o = parseMarkdown("1. a\n2. b")[0] as { ordered: boolean };
  assert.equal(o.ordered, true);
});

test("unclosed markers do not crash", () => {
  for (const src of ["**bold", "`code", "[a](b", "[a", "![", "_x", "*"]) {
    assert.ok(text(src).length > 0 || kinds(src).size > 0, src);
  }
  assert.equal(text("**bold"), "**bold");
});

test("hostile input parses fast", () => {
  for (const unit of ["*", "[", "[]", "`", "[a](", "**a ", "- ", "> ", "|"]) {
    const src = unit.repeat(Math.ceil(200_000 / unit.length));
    const t0 = performance.now();
    parseMarkdown(src);
    parseMarkdown(src.replaceAll(unit, unit + "\n"));
    assert.ok(performance.now() - t0 < 1500, `${JSON.stringify(unit)} took ${performance.now() - t0} ms`);
  }
});
