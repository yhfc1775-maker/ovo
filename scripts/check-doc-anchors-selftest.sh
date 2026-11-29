#!/usr/bin/env bash
# check-doc-anchors-selftest.sh — 文档锚点对账门禁的变体自检（A4-02）。
#
# 背景：本门此前无变异自测。本自检用一组最小合成文档（不依赖真实
# doc 树）：基线链接全部命中必须 PASS；把目标标题改名使锚点失效、
# 以及链接指向不存在的文件，两种变体都必须 FAIL 并点名。
# NEW-5（2.1.35 re-audit）：基线另含顿号（、）与箭头（→）标题的正确
# 链接；变体 5/6 把链接里的 、/→ 折成 -（AUD-09 的写错形状），必须
# FAIL 并点名——若 slugify 回退到旧正则（全折 -），基线本身即 FAIL，
# 回归网才算有效。
#
# 用法：check-doc-anchors-selftest.sh（无参数）。
# 退出码：0 = 基线 PASS 且变体均被抓；1 = 任一断言不成立。
set -u

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
GATE="$ROOT/scripts/check-doc-anchors.mjs"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
DOC="$TMP/doc"
mkdir -p "$DOC"

cat > "$DOC/a.md" <<'EOF'
# 页面 A

见 [配置一节](b.md#配置) 与 [本页安装](#安装步骤)。

见 [顿号节](b.md#链协议与、udp-承载) 与 [箭头节](b.md#升级-→-下一步)。

## 安装步骤

正文。
EOF
cat > "$DOC/b.md" <<'EOF'
# 页面 B

## 配置

## 链协议与、UDP 承载

## 升级 → 下一步

正文。
EOF

echo "== baseline: all anchors resolve, must PASS =="
if node "$GATE" "$DOC" > "$TMP/base.log" 2>&1; then
  echo "OK: baseline PASS"
else
  echo "FAIL: baseline did not pass"; sed 's/^/    /' "$TMP/base.log"; exit 1
fi

echo "== variant 1: rename the target heading (anchor dies) must FAIL and name it =="
sed -i 's|^## 配置$|## 配置项|' "$DOC/b.md"
if node "$GATE" "$DOC" > "$TMP/v1.log" 2>&1; then
  echo "FAIL: variant 1 was not caught"; exit 1
fi
grep -q "无此锚点" "$TMP/v1.log" && echo "OK: variant 1 caught and named" || {
  echo "FAIL: variant 1 caught but the dead anchor was not named"; sed 's/^/    /' "$TMP/v1.log"; exit 1; }
sed -i 's|^## 配置项$|## 配置|' "$DOC/b.md"

echo "== variant 2: link to a missing file must FAIL and name it =="
printf '\n见 [缺失页](nope.md#配置)。\n' >> "$DOC/a.md"
if node "$GATE" "$DOC" > "$TMP/v2.log" 2>&1; then
  echo "FAIL: variant 2 was not caught"; exit 1
fi
grep -q "目标文件不存在" "$TMP/v2.log" && echo "OK: variant 2 caught and named" || {
  echo "FAIL: variant 2 caught but the missing file was not named"; sed 's/^/    /' "$TMP/v2.log"; exit 1; }

echo "== variant 3: unclosed link (R6-A-01 shape: full-width parens, no ASCII close) must FAIL and name it =="
printf '\n见 [升级 - 下载校验](./upgrade.md#面板自升级的下载校验跨线路第二锚））。\n' >> "$DOC/a.md"
if node "$GATE" "$DOC" > "$TMP/v3.log" 2>&1; then
  echo "FAIL: variant 3 was not caught"; exit 1
fi
grep -q "未闭合" "$TMP/v3.log" && echo "OK: variant 3 caught and named" || {
  echo "FAIL: variant 3 caught but the unclosed link was not named"; sed 's/^/    /' "$TMP/v3.log"; exit 1; }

echo "== variant 4: unanchored link to a missing file (R18-A4-03) must FAIL and name it =="
printf '\n见 [缺失页](gone.md)。\n' >> "$DOC/a.md"
if node "$GATE" "$DOC" > "$TMP/v4.log" 2>&1; then
  echo "FAIL: variant 4 was not caught"; exit 1
fi
grep -q "目标文件不存在" "$TMP/v4.log" && grep -q "gone.md" "$TMP/v4.log" && echo "OK: variant 4 caught and named" || {
  echo "FAIL: variant 4 caught but the missing file was not named"; sed 's/^/    /' "$TMP/v4.log"; exit 1; }

echo "== variant 5: AUD-09 shape — link folds 、 to - must FAIL and name it =="
sed -i 's|b.md#链协议与、udp-承载|b.md#链协议与-udp-承载|' "$DOC/a.md"
if node "$GATE" "$DOC" > "$TMP/v5.log" 2>&1; then
  echo "FAIL: variant 5 was not caught"; exit 1
fi
grep -q "无此锚点" "$TMP/v5.log" && echo "OK: variant 5 caught and named" || {
  echo "FAIL: variant 5 caught but the dead anchor was not named"; sed 's/^/    /' "$TMP/v5.log"; exit 1; }
sed -i 's|b.md#链协议与-udp-承载|b.md#链协议与、udp-承载|' "$DOC/a.md"

echo "== variant 6: link folds → to - must FAIL and name it =="
sed -i 's|b.md#升级-→-下一步|b.md#升级-下一步|' "$DOC/a.md"
if node "$GATE" "$DOC" > "$TMP/v6.log" 2>&1; then
  echo "FAIL: variant 6 was not caught"; exit 1
fi
grep -q "无此锚点" "$TMP/v6.log" && echo "OK: variant 6 caught and named" || {
  echo "FAIL: variant 6 caught but the dead anchor was not named"; sed 's/^/    /' "$TMP/v6.log"; exit 1; }
sed -i 's|b.md#升级-下一步|b.md#升级-→-下一步|' "$DOC/a.md"

echo "SELFTEST PASS"
