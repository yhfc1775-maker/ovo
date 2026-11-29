#!/usr/bin/env node
// check-doc-anchors.mjs — 文档站内锚点对账门（R8-L7-02 常设门）。
//
// VitePress 构建不校验锚点：链接里的 slug 写错时页面可达但落不到节，
// 只能靠对账发现。本脚本机械复算每篇文档的标题 id 集（slug 规则与
// 构建一致：非字母/数字/下划线/连字符的字符run折叠为单个「-」、去首尾、
// 小写、同名重复追加 -1/-2），再与全部站内链接的目标锚点逐条对账，
// 差集非空即失败。只读，不修改任何文件。
//
// 用法：node scripts/check-doc-anchors.mjs [docDir]
// 退出码：0 = 全部锚点命中；1 = 存在失效锚点或目标文件缺失。
import { readFileSync, readdirSync, existsSync } from "node:fs";
import { join, dirname, basename } from "node:path";

const docDir = process.argv[2] || new URL("../doc", import.meta.url).pathname;

const rControl = /[\u0000-\u001f]/g;
const rCombining = /[\u0300-\u036f]/g;
// AUD-10 (2.1.35 audit): byte-for-byte VitePress 1.6.4's slugify
// (vitepress/dist/node/chunk-*.js). NFKD folds full-width punctuation
// (：，。 （） …) to ASCII; rSpecial then folds it (plus ASCII
// punctuation, whitespace, and the CJK quotes “”‘’) to "-". U+3001 (、)
// and U+2192 (→) have no NFKD decomposition and are not in rSpecial,
// so they survive — exactly as the built site renders them. The old
// regex folded every non-letter/digit into "-", so it agreed with a
// wrongly written link and let the AUD-09 break slip through.
// Note: "_" is NOT stripped as emphasis here (unlike the old code):
// VitePress slugs the rendered heading text, where "_" inside a word
// (e.g. user_inbound) is literal and rSpecial folds it to "-".
const rSpecial = /[\s~`!@#$%^&*()\-_+=[\]{}|\\;:"'“”‘’<>,.?/]+/g;
function slugify(raw) {
  let s = raw
    .replace(/[`*~]/g, "")
    .replace(/\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/<[^>]+>/g, "")
    .trim()
    .normalize("NFKD")
    .replace(rCombining, "")
    .replace(rControl, "")
    .replace(rSpecial, "-")
    .replace(/-{2,}/g, "-")
    .replace(/^-+|-+$/g, "")
    .replace(/^(\d)/, "_$1")
    .toLowerCase();
  return s;
}

function headingsOf(file) {
  const lines = readFileSync(file, "utf8").split("\n");
  const ids = new Map();
  const used = new Map();
  let inFence = false;
  let inFront = false;
  lines.forEach((line, i) => {
    if (i === 0 && line.trim() === "---") inFront = true;
    else if (inFront && line.trim() === "---") inFront = false;
    else if (inFront) return;
    // AUD-10 follow-up: a fence opens on any ``` line (info string
    // allowed, e.g. ```bash) but closes only on a bare ``` line — a
    // ```bash line inside a fence is content, not a closer (CommonMark).
    // The old blind toggle let an inner ```bash (ai-skill.md embeds a
    // whole markdown file in a ```markdown fence) flip the state and
    // made the checker count code-block headings as real ones.
    if (/^\s*```/.test(line)) {
      if (inFence) {
        if (/^\s*```\s*$/.test(line)) inFence = false;
      } else {
        inFence = true;
      }
    }
    if (inFence) return;
    const m = line.match(/^(#{1,6})\s+(.*?)\s*#*\s*$/);
    if (m) {
      const base = slugify(m[2]);
      let id = base;
      if (used.has(base)) {
        const n = used.get(base) + 1;
        used.set(base, n);
        id = `${base}-${n}`;
      } else used.set(base, 0);
      ids.set(id, i + 1);
    }
  });
  return ids;
}

function mdFiles(dir) {
  const out = [];
  for (const e of readdirSync(dir, { withFileTypes: true })) {
    const p = join(dir, e.name);
    if (e.isDirectory()) out.push(...mdFiles(p));
    else if (e.name.endsWith(".md")) out.push(p);
  }
  return out;
}

const files = mdFiles(docDir).filter(
  (f) => !f.includes(".vitepress") && !f.includes("node_modules"),
);
const idSets = new Map(files.map((f) => [f, headingsOf(f)]));

let total = 0;
let bad = 0;
for (const f of files) {
  const text = readFileSync(f, "utf8");
  const linkRe = /\]\(([^)\s]+)\)/g;
  let m;
  while ((m = linkRe.exec(text)) !== null) {
    const target = m[1];
    if (/^(https?:|mailto:)/.test(target)) continue;
    const hashIdx = target.indexOf("#");
    // R18-A4-03：无锚链接也要验目标文件。旧实现 hashIdx < 0 时
    // 直接 continue，指向不存在文件的纯文件链接（如 [文
    // 档](nope.md)）从未被计数、从未被验，门禁对此失明。本函数
    // 先解目标文件并验存在，通过后再按有无锚点分流。
    const pathPart = hashIdx < 0 ? target : target.slice(0, hashIdx);
    let targetFile = f;
    if (pathPart) {
      const clean = pathPart.replace(/^\//, "").replace(/\.html$/, ".md");
      targetFile = clean.endsWith(".md")
        ? join(docDir, clean.replace(/^\.\//, ""))
        : join(dirname(f), clean);
      if (!existsSync(targetFile)) {
        // 相对当前文件的路径再试一次
        const alt = join(dirname(f), clean);
        if (existsSync(alt)) targetFile = alt;
      }
    }
    total++;
    if (!existsSync(targetFile)) {
      console.log(`FAIL: ${basename(f)} -> ${target}（目标文件不存在）`);
      bad++;
      continue;
    }
    if (hashIdx < 0) continue;
    const anchor = decodeURIComponent(target.slice(hashIdx + 1));
    if (!anchor) continue;
    const ids = idSets.get(targetFile) || headingsOf(targetFile);
    if (!ids.has(anchor)) {
      console.log(
        `FAIL: ${basename(f)} -> ${target}（${basename(targetFile)} 无此锚点）`,
      );
      bad++;
    }
  }
}
// 未闭合链接扫描（R6-A-01）：正文里出现 `](` 却没有 ASCII `)` 闭合时，
// 上面的 linkRe 根本不计数、门禁对此失明（install.md:21 全角括号死链
// 即此例）。逐行扫描（跳过围栏代码块）：任何不属于一次良构 `](...)`
// 匹配的 `](` 均判 FAIL 并点名行号。
let unclosed = 0;
for (const f of files) {
  const lines = readFileSync(f, "utf8").split("\n");
  let inFence = false;
  lines.forEach((line, i) => {
    if (/^\s*```/.test(line)) {
      if (inFence) {
        if (/^\s*```\s*$/.test(line)) inFence = false;
      } else {
        inFence = true;
      }
      return;
    }
    if (inFence) return;
    let idx = line.indexOf("](");
    while (idx >= 0) {
      if (!/^\]\(([^)\s]+)\)/.test(line.slice(idx))) {
        console.log(
          `FAIL: ${basename(f)}:${i + 1} 未闭合的链接（缺少 ASCII ) 闭合）：${line.slice(Math.max(0, idx - 40), idx + 60).trim()}`,
        );
        unclosed++;
      }
      idx = line.indexOf("](", idx + 2);
    }
  });
}
bad += unclosed;

console.log(`站内锚点对账：共 ${total} 条，失效 ${bad} 条`);
process.exit(bad ? 1 : 0);
