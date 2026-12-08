#!/usr/bin/env bash
# check-image-digest-freshness-selftest.sh — 镜像 digest 新鲜度门禁的变体自检（A-R3-NEW-01/02/03、A-R4-NEW-01/02、A-R5-NEW-01/02）。
#
# 背景：本门此前无任何变异自测——65 位 digest 被静默截断成 64 位
# 误判 fresh（A-R3-NEW-01）、畸形近似 pin 行在混合文件里被静默
# 跳过（A-R3-NEW-03）、Docker Hub 自家域名被当非 Docker Hub 拒
# 绝（A-R3-NEW-02），都无从被发现。本自检用临时夹具文件跑门禁：
# 畸形夹具必须 exit 1 并点名；非 Docker Hub pin 仍须 exit 2 并点
# 名；Docker Hub 自家域名须走到 Docker Hub 核对（以不存在的镜像
# 探路：exit 2 且报“registry 不可达”，而非“不支持非 Docker Hub”；
# 该断言不依赖任何 pin 值，Hub 宕机/断网时同样成立——取不到现值
# 与“被拒在核对范围外”是同一报文类）。
#
# A-R4-NEW-01 的尾巴变体（变体 8/9）是 exit 1 断言，直接入自检；
# A-R5-NEW-01 的非字母数字尾巴变体（变体 12：_x / .bak / -x / :foo / /foo 五种尾巴）
# 同为 exit 1 断言；A-R5-NEW-02 的变量化/行首裸 token 变体（变体 13/14 畸形 exit 1、
# 变体 15 长度正确变量化 exit 2“无法核对”、变体 16 行首裸长度正确 exit 1“缺少镜像名”、
# 变体 17 排除口径对照 exit 2 且无格式错误）直接入自检。
# A-R6-NEW-01 的参数展开/命令替换变体（变体 18：五种参数展开长度正确 exit 2“无法核对”、
# 变体 19：命令替换长度正确 exit 2“无法核对”、变体 20：参数展开 63 位 exit 1 点名位数与完整引用）
# 直接入自检；A-R6-NEW-02 的注释变体（变体 21：注释旧 pin 单独成文件 exit 2 无 pin 且无格式错误、
# 变体 22：注释 fresh + 在用 stale 只报过期不报分叉、变体 23：散文提及 @sha256: 单独成文件 exit 2 无 pin）
# 直接入自检；A-R6-NEW-03 的 shell 分隔符变体（变体 24：八种分隔符均须被接受——沿用变体 6 的探路写法，
# 用不存在的镜像断言“走到 Hub 核对且无格式错误”，不依赖 pin 现值；变体 25：= ! ? * ~ 仍须 exit 1 拒绝）
# 直接入自检。
# A-R7-NEW-01 的含空格变量化引用变体（变体 26：五种含空格引用各自点名 exit 2“无法核对”、
# 混合文件里新鲜 pin 的 fresh verdict 仍须输出、63 位同款仍走预检报“63 位”）直接入自检。
# A-R7-NEW-02 的引号内 # 变体（变体 27：单/双引号内 # 与 $(…) 内 # 不截行、过期 pin 须报过期
# exit 1；${IMAGE#alpine} 仍保留；行内注释仍剥离）直接入自检。
# A-R8-NEW-01/02 的行尾 \ 续行变体（变体 28：续行引号内 # 不截行、续行过期 pin 须报过期
# exit 1 并点名物理行号；变体 28b：续行引号闭合后的行内注释仍剥离 exit 0；变体 28c：多行
# 续行引号跨两行仍不截行；变体 28d：续行内 ${…} 跨行、# 受深度保护；变体 28e：续行内
# $(…) 跨行、# 受深度保护；变体 28f：多行续行闭合后的行内注释仍剥离 exit 0）直接入自检。
# A-R9-NEW-01/02 的无反斜杠裸换行变体（变体 29：裸换行双引号内 # 不截行、裸换行过期 pin
# 须报过期 exit 1 并点名物理行号；变体 29b：裸换行 ${…} 内 # 受深度保护；变体 29c：裸换
# 行单引号内 # 不截行；变体 29d：裸换行双引号闭合后的行内注释仍剥离 exit 0；变体 29e：
# 裸换行单引号闭合后的行内注释仍剥离 exit 0；变体 29f：裸换行 ${…} 在后半行闭合后的行内
# 注释仍剥离 exit 0；变体 29g：同 29f 的闭合引号完整写法；变体 29h：裸换行 $(…) 在后半
# 行闭合后的行内注释仍剥离 exit 0；变体 29i：同 29h 的闭合引号完整写法）直接入自检。
# A-R9-NEW-03 的关键字感知裸 @ 变体（变体 30：混合文件里 FROM @sha256: 须 exit 1 点名
# “缺少镜像名”；变体 30b：FROM alpine @sha256: 同口径；变体 30c：image: postgres
# @sha256: 同口径；变体 30d：无关键字的散文提及 + 新鲜 pin 仍 exit 0，不误报）直接入自检。
# A-R10-NEW-01 的跨行展开闭合后重开引号变体（变体 31：${…} 闭合后
# 同行新开引号内的 # 仍受保护、过期 pin 须报过期 exit 1 并点名物理行 2；
# 变体 31b：同 31 的 $(…) 版）与 A-R10-NEW-02 的关键字分支缺口变体
# （变体 31c：IMAGE: 全大写须 exit 1 点名“缺少镜像名”；变体 31d：FROM
# 与 @ 之间两个词须 exit 1 点名“缺少镜像名”；变体 31e/31f：同 31c/31d
# 的裸 hex 形态须 exit 1 点名“缺少 sha256: 前缀”；变体 31g：IMAGE: 后
# 40 位 git SHA 仍排除，配新鲜 pin 须 exit 0）直接入自检。
# A-R11-NEW-01 的关键字分支 ≥3 词缺口变体（变体 32：FROM 与 @ 之间三个词
# 的 sha256: 形态须 exit 1 点名“缺少镜像名”；变体 32b：同 32 的裸 hex
# 形态须 exit 1 点名“缺少 sha256: 前缀”；变体 32c：IMAGE: 与 @ 之间三个词
# 的 sha256: 形态须 exit 1 点名“缺少镜像名”；变体 32d：FROM 与 @ 之间三个词
# 的 40 位 git SHA 仍排除，配新鲜 pin 须 exit 0）直接入自检。
# A-R15-NEW-01 的自检词数/分隔符/大小写覆盖变体（变体 33：FROM 与 @ 之间四个词
# 的 sha256: 形态须 exit 1 点名“缺少镜像名”；变体 33b：同 33 的五词裸 hex
# 形态须 exit 1 点名“缺少 sha256: 前缀”；变体 33c：混合大小写 iMaGe: 三词
# 须 exit 1 点名“缺少镜像名”；变体 33d：Tab 分隔三词须 exit 1 点名“缺少镜像名”；
# 变体 33e：全小写 from 三词须 exit 1 点名“缺少镜像名”；变体 33f：IMAGE: 四词
# 裸 hex 形态须 exit 1 点名“缺少 sha256: 前缀”；变体 33g：关键字与词混合大小写
# From a B c 须 exit 1 点名“缺少镜像名”）直接入自检。
# A-R4-NEW-02 的大写域名 / :443 变体（变体 10/11）沿用变体 6 的
# 探路写法（不存在的镜像 + 大写域名 / :443 前缀），只断言“走到
# Docker Hub 核对而非被拒”——正向 fresh 仍由人工夹具以当场 live
# digest 复核，不写死进本自检（见下）。
#
# 正向 fresh 判定（docker.io 前缀、大小写 hex、大写 hex pin 的新
# 鲜度）依赖上游现值，不写死进本自检——由每周一例行门禁
# （docker-pin-freshness.yml）与人工夹具复核覆盖；写死现值会随
# 上游重建而误红。
#
# 用法：check-image-digest-freshness-selftest.sh（无参数，作用于本仓库）。
# 退出码：0 = 全部变体均被抓/放行如预期；1 = 任一断言不成立。
set -u

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
GATE="$ROOT/scripts/check-image-digest-freshness.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
# 夹具底料：取自仓内 live pin 的真值，只用来拼畸形/路由夹具的形状，
# 本自检不验它们的新鲜度（见头注释）。
A322="49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f"
ALAT="69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc"

run_gate() { # run_gate <log> <file...>
  local log="$1"; shift
  bash "$GATE" "$@" > "$log" 2>&1
}

expect_rc() { # expect_rc <want> <got> <label> <log>
  if [ "$2" -ne "$1" ]; then
    echo "FAIL: $3 expected exit $1, got $2"; sed 's/^/    /' "$4"; exit 1
  fi
}

echo "== variant 1: 65-bit digest must FAIL exit 1 and name the length (A-R3-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%sa\n' "$A322" > "$TMP/v1.txt"
run_gate "$TMP/v1.log" "$TMP/v1.txt"; rc=$?
expect_rc 1 "$rc" "variant 1" "$TMP/v1.log"
grep -q "65 位" "$TMP/v1.log" && grep -q "digest 格式错误" "$TMP/v1.log" && echo "OK: variant 1 caught and named" || {
  echo "FAIL: variant 1 caught but the format error was not named"; sed 's/^/    /' "$TMP/v1.log"; exit 1; }

echo "== variant 2: 63-bit digest mixed with a valid pin must FAIL exit 1 (A-R3-NEW-03) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$A322" "${A322:0:63}" > "$TMP/v2.txt"
run_gate "$TMP/v2.log" "$TMP/v2.txt"; rc=$?
expect_rc 1 "$rc" "variant 2" "$TMP/v2.log"
grep -q "63 位" "$TMP/v2.log" && echo "OK: variant 2 caught and named" || {
  echo "FAIL: variant 2 caught but the format error was not named"; sed 's/^/    /' "$TMP/v2.log"; exit 1; }

echo "== variant 3: uppercase SHA256: scheme mixed with a valid pin must FAIL exit 1 (A-R3-NEW-03) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM alpine:3.22@SHA256:%s\n' "$A322" "$ALAT" > "$TMP/v3.txt"
run_gate "$TMP/v3.log" "$TMP/v3.txt"; rc=$?
expect_rc 1 "$rc" "variant 3" "$TMP/v3.log"
grep -q "scheme 须为小写 sha256:" "$TMP/v3.log" && echo "OK: variant 3 caught and named" || {
  echo "FAIL: variant 3 caught but the format error was not named"; sed 's/^/    /' "$TMP/v3.log"; exit 1; }

echo "== variant 4: @sha256 without colon mixed with a valid pin must FAIL exit 1 (A-R3-NEW-03) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM alpine:3.22@sha256%s\n' "$A322" "$ALAT" > "$TMP/v4.txt"
run_gate "$TMP/v4.log" "$TMP/v4.txt"; rc=$?
expect_rc 1 "$rc" "variant 4" "$TMP/v4.log"
grep -q "缺少冒号" "$TMP/v4.log" && echo "OK: variant 4 caught and named" || {
  echo "FAIL: variant 4 caught but the format error was not named"; sed 's/^/    /' "$TMP/v4.log"; exit 1; }

echo "== variant 5: bare 64-bit hex (no sha256: prefix) mixed with a valid pin must FAIL exit 1 (A-R3-NEW-03) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM alpine@%s\n' "$A322" "$ALAT" > "$TMP/v5.txt"
run_gate "$TMP/v5.log" "$TMP/v5.txt"; rc=$?
expect_rc 1 "$rc" "variant 5" "$TMP/v5.log"
grep -q "缺少 sha256: 前缀" "$TMP/v5.log" && echo "OK: variant 5 caught and named" || {
  echo "FAIL: variant 5 caught but the format error was not named"; sed 's/^/    /' "$TMP/v5.log"; exit 1; }

echo "== variant 6: docker.io nonexistent image must reach Docker Hub, not be rejected as non-Docker-Hub (A-R3-NEW-02) =="
printf 'FROM docker.io/library/does-not-exist-ovo-test@sha256:%s\n' "$A322" > "$TMP/v6.txt"
run_gate "$TMP/v6.log" "$TMP/v6.txt"; rc=$?
expect_rc 2 "$rc" "variant 6" "$TMP/v6.log"
grep -q "registry 不可达" "$TMP/v6.log" && ! grep -q "不支持非 Docker Hub" "$TMP/v6.log" && echo "OK: variant 6 reached Docker Hub (uncheckable, not rejected)" || {
  echo "FAIL: variant 6 did not reach Docker Hub as expected"; sed 's/^/    /' "$TMP/v6.log"; exit 1; }

echo "== variant 7: ghcr.io pin must still be rejected exit 2 as non-Docker-Hub (negative control, A-R3-NEW-02) =="
printf 'FROM ghcr.io/yhfc1775-maker/ovo-agent@sha256:%s\n' "$A322" > "$TMP/v7.txt"
run_gate "$TMP/v7.log" "$TMP/v7.txt"; rc=$?
expect_rc 2 "$rc" "variant 7" "$TMP/v7.log"
grep -q "不支持非 Docker Hub registry 的 pin：ghcr.io/yhfc1775-maker/ovo-agent" "$TMP/v7.log" && echo "OK: variant 7 rejected and named" || {
  echo "FAIL: variant 7 rejected but the registry was not named"; sed 's/^/    /' "$TMP/v7.log"; exit 1; }

echo "== variant 8: 64-bit digest followed by 'xyz' tail must FAIL exit 1 and name the trailing chars (A-R4-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM alpine:3.22@sha256:%sxyz\n' "$A322" "$A322" > "$TMP/v8.txt"
run_gate "$TMP/v8.log" "$TMP/v8.txt"; rc=$?
expect_rc 1 "$rc" "variant 8" "$TMP/v8.log"
grep -q "digest 后有多余字符" "$TMP/v8.log" && grep -q "digest 格式错误" "$TMP/v8.log" && echo "OK: variant 8 caught and named" || {
  echo "FAIL: variant 8 caught but the trailing chars were not named"; sed 's/^/    /' "$TMP/v8.log"; exit 1; }

echo "== variant 9: 64-bit digest followed by single 'g' tail must FAIL exit 1 and name the trailing chars (A-R4-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM alpine:3.22@sha256:%sg\n' "$A322" "$A322" > "$TMP/v9.txt"
run_gate "$TMP/v9.log" "$TMP/v9.txt"; rc=$?
expect_rc 1 "$rc" "variant 9" "$TMP/v9.log"
grep -q "digest 后有多余字符" "$TMP/v9.log" && grep -q "digest 格式错误" "$TMP/v9.log" && echo "OK: variant 9 caught and named" || {
  echo "FAIL: variant 9 caught but the trailing chars were not named"; sed 's/^/    /' "$TMP/v9.log"; exit 1; }

echo "== variant 10: DOCKER.IO (uppercase) nonexistent image must reach Docker Hub, not be rejected as non-Docker-Hub (A-R4-NEW-02) =="
printf 'FROM DOCKER.IO/library/does-not-exist-ovo-test@sha256:%s\n' "$A322" > "$TMP/v10.txt"
run_gate "$TMP/v10.log" "$TMP/v10.txt"; rc=$?
expect_rc 2 "$rc" "variant 10" "$TMP/v10.log"
grep -q "registry 不可达" "$TMP/v10.log" && ! grep -q "不支持非 Docker Hub" "$TMP/v10.log" && echo "OK: variant 10 reached Docker Hub (uncheckable, not rejected)" || {
  echo "FAIL: variant 10 did not reach Docker Hub as expected"; sed 's/^/    /' "$TMP/v10.log"; exit 1; }

echo "== variant 11: docker.io:443 (explicit default port) nonexistent image must reach Docker Hub, not be rejected as non-Docker-Hub (A-R4-NEW-02) =="
printf 'FROM docker.io:443/library/does-not-exist-ovo-test@sha256:%s\n' "$A322" > "$TMP/v11.txt"
run_gate "$TMP/v11.log" "$TMP/v11.txt"; rc=$?
expect_rc 2 "$rc" "variant 11" "$TMP/v11.log"
grep -q "registry 不可达" "$TMP/v11.log" && ! grep -q "不支持非 Docker Hub" "$TMP/v11.log" && echo "OK: variant 11 reached Docker Hub (uncheckable, not rejected)" || {
  echo "FAIL: variant 11 did not reach Docker Hub as expected"; sed 's/^/    /' "$TMP/v11.log"; exit 1; }

echo "== variant 12: 64-bit digest followed by '_x' / '.bak' / '-x' / ':foo' / '/foo' tails must FAIL exit 1 and name the trailing chars (A-R5-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM alpine:3.22@sha256:%s_x\nFROM alpine:3.22@sha256:%s.bak\nFROM alpine:3.22@sha256:%s-x\nFROM alpine:3.22@sha256:%s:foo\nFROM alpine:3.22@sha256:%s/foo\n' "$A322" "$A322" "$A322" "$A322" "$A322" "$A322" > "$TMP/v12.txt"
run_gate "$TMP/v12.log" "$TMP/v12.txt"; rc=$?
expect_rc 1 "$rc" "variant 12" "$TMP/v12.log"
grep -q "digest 后有多余字符" "$TMP/v12.log" && grep -q "_x" "$TMP/v12.log" && grep -q ".bak" "$TMP/v12.log" && grep -q ":foo" "$TMP/v12.log" && grep -q "/foo" "$TMP/v12.log" && echo "OK: variant 12 caught all five tails and named" || {
  echo "FAIL: variant 12 caught but not all tails were named"; sed 's/^/    /' "$TMP/v12.log"; exit 1; }

echo "== variant 13: variable image \${IMAGE} with 63-bit digest mixed with a valid pin must FAIL exit 1 and name the length (A-R5-NEW-02) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM ${IMAGE}@sha256:%s\n' "$A322" "${A322:0:63}" > "$TMP/v13.txt"
run_gate "$TMP/v13.log" "$TMP/v13.txt"; rc=$?
expect_rc 1 "$rc" "variant 13" "$TMP/v13.log"
grep -q "63 位" "$TMP/v13.log" && grep -q '\${IMAGE}' "$TMP/v13.log" && echo "OK: variant 13 caught and named" || {
  echo "FAIL: variant 13 caught but the variable pin was not named"; sed 's/^/    /' "$TMP/v13.log"; exit 1; }

echo "== variant 14: bare @sha256: with 63-bit digest at line start mixed with a valid pin must FAIL exit 1 and name the length (A-R5-NEW-02) =="
printf 'FROM alpine:3.22@sha256:%s\n@sha256:%s\n' "$A322" "${A322:0:63}" > "$TMP/v14.txt"
run_gate "$TMP/v14.log" "$TMP/v14.txt"; rc=$?
expect_rc 1 "$rc" "variant 14" "$TMP/v14.log"
grep -q "63 位" "$TMP/v14.log" && echo "OK: variant 14 caught and named" || {
  echo "FAIL: variant 14 caught but the bare pin was not named"; sed 's/^/    /' "$TMP/v14.log"; exit 1; }

echo "== variant 15: variable image \${IMAGE} with correct-length digest must be UNCHECKABLE exit 2, not fresh (A-R5-NEW-02) =="
printf 'FROM ${IMAGE}@sha256:%s\n' "$A322" > "$TMP/v15.txt"
run_gate "$TMP/v15.log" "$TMP/v15.txt"; rc=$?
expect_rc 2 "$rc" "variant 15" "$TMP/v15.log"
grep -q "变量化镜像引用无法核对" "$TMP/v15.log" && grep -q '\${IMAGE}' "$TMP/v15.log" && ! grep -q "全部.*新鲜" "$TMP/v15.log" && echo "OK: variant 15 uncheckable and named" || {
  echo "FAIL: variant 15 was not reported uncheckable as expected"; sed 's/^/    /' "$TMP/v15.log"; exit 1; }

echo "== variant 16: bare @sha256: with correct-length digest at line start must FAIL exit 1 and name the missing image (A-R5-NEW-02) =="
printf 'FROM alpine:3.22@sha256:%s\n@sha256:%s\n' "$A322" "$A322" > "$TMP/v16.txt"
run_gate "$TMP/v16.log" "$TMP/v16.txt"; rc=$?
expect_rc 1 "$rc" "variant 16" "$TMP/v16.log"
grep -q "缺少镜像名" "$TMP/v16.log" && echo "OK: variant 16 caught and named" || {
  echo "FAIL: variant 16 caught but the missing image was not named"; sed 's/^/    /' "$TMP/v16.log"; exit 1; }

echo "== variant 17: isolated @sha256: in a comment, 40-bit git SHA and bare 31-bit hex must stay excluded (no format error) (A-R5-NEW-02) =="
printf 'FROM docker.io/library/does-not-exist-ovo-test@sha256:%s\n# comment mentions @sha256: literally\nFROM actions/checkout@11bd71901bbe5b1630ceea73d27597364c9af683\nabcdef0123456789abcdef01234567\n' "$A322" > "$TMP/v17.txt"
run_gate "$TMP/v17.log" "$TMP/v17.txt"; rc=$?
expect_rc 2 "$rc" "variant 17" "$TMP/v17.log"
grep -q "registry 不可达" "$TMP/v17.log" && ! grep -q "digest 格式错误" "$TMP/v17.log" && echo "OK: variant 17 exclusions held (uncheckable, not a format error)" || {
  echo "FAIL: variant 17 exclusions did not hold"; sed 's/^/    /' "$TMP/v17.log"; exit 1; }

echo "== variant 18: five parameter-expansion variable images with correct-length digest must be UNCHECKABLE exit 2, not fresh (A-R6-NEW-01) =="
printf 'FROM ${IMAGE:-alpine}@sha256:%s\nFROM ${IMAGE-alpine}@sha256:%s\nFROM ${IMAGE:?err}@sha256:%s\nFROM ${IMAGE:=alpine}@sha256:%s\nFROM ${IMAGE:+alpine}@sha256:%s\n' "$A322" "$A322" "$A322" "$A322" "$A322" > "$TMP/v18.txt"
run_gate "$TMP/v18.log" "$TMP/v18.txt"; rc=$?
expect_rc 2 "$rc" "variant 18" "$TMP/v18.log"
grep -q "变量化镜像引用无法核对" "$TMP/v18.log" && grep -Fq '${IMAGE:-alpine}' "$TMP/v18.log" && grep -Fq '${IMAGE-alpine}' "$TMP/v18.log" && grep -Fq '${IMAGE:?err}' "$TMP/v18.log" && grep -Fq '${IMAGE:=alpine}' "$TMP/v18.log" && grep -Fq '${IMAGE:+alpine}' "$TMP/v18.log" && ! grep -q "全部.*新鲜" "$TMP/v18.log" && echo "OK: variant 18 all five expansions uncheckable and named" || {
  echo "FAIL: variant 18 expansions were not reported uncheckable as expected"; sed 's/^/    /' "$TMP/v18.log"; exit 1; }

echo "== variant 19: command-substitution image \$(get_image) with correct-length digest must be UNCHECKABLE exit 2, not fresh (A-R6-NEW-01) =="
printf 'FROM $(get_image)@sha256:%s\n' "$A322" > "$TMP/v19.txt"
run_gate "$TMP/v19.log" "$TMP/v19.txt"; rc=$?
expect_rc 2 "$rc" "variant 19" "$TMP/v19.log"
grep -q "变量化镜像引用无法核对" "$TMP/v19.log" && grep -Fq '$(get_image)' "$TMP/v19.log" && ! grep -q "全部.*新鲜" "$TMP/v19.log" && echo "OK: variant 19 command substitution uncheckable and named" || {
  echo "FAIL: variant 19 was not reported uncheckable as expected"; sed 's/^/    /' "$TMP/v19.log"; exit 1; }

echo "== variant 20: parameter-expansion image \${IMAGE:-alpine} with 63-bit digest mixed with a valid pin must FAIL exit 1 and name the length and the full reference (A-R6-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM ${IMAGE:-alpine}@sha256:%s\n' "$A322" "${A322:0:63}" > "$TMP/v20.txt"
run_gate "$TMP/v20.log" "$TMP/v20.txt"; rc=$?
expect_rc 1 "$rc" "variant 20" "$TMP/v20.log"
grep -q "63 位" "$TMP/v20.log" && grep -Fq '${IMAGE:-alpine}' "$TMP/v20.log" && echo "OK: variant 20 caught and named" || {
  echo "FAIL: variant 20 caught but the expansion pin was not named"; sed 's/^/    /' "$TMP/v20.log"; exit 1; }

echo "== variant 21: commented-out old pin alone must be NO PIN exit 2, not stale and not a format error (A-R6-NEW-02) =="
printf '# FROM alpine:3.22@sha256:%s\n' "$ALAT" > "$TMP/v21.txt"
run_gate "$TMP/v21.log" "$TMP/v21.txt"; rc=$?
expect_rc 2 "$rc" "variant 21" "$TMP/v21.log"
grep -q "没有找到任何.*pin" "$TMP/v21.log" && ! grep -q "digest 格式错误" "$TMP/v21.log" && ! grep -q "已过期" "$TMP/v21.log" && ! grep -q "分叉" "$TMP/v21.log" && echo "OK: variant 21 comment pin ignored (no pin, not stale)" || {
  echo "FAIL: variant 21 comment pin was not ignored"; sed 's/^/    /' "$TMP/v21.log"; exit 1; }

echo "== variant 22: comment fresh pin plus live stale pin of the same tag must report only the stale pin, never a fork (A-R6-NEW-02) =="
printf '# FROM alpine:3.22@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$A322" "$ALAT" > "$TMP/v22.txt"
run_gate "$TMP/v22.log" "$TMP/v22.txt"; rc=$?
expect_rc 1 "$rc" "variant 22" "$TMP/v22.log"
grep -q "digest pin 已过期" "$TMP/v22.log" && ! grep -q "分叉" "$TMP/v22.log" && echo "OK: variant 22 only the live stale pin reported, no fork" || {
  echo "FAIL: variant 22 reported a fork or missed the stale pin"; sed 's/^/    /' "$TMP/v22.log"; exit 1; }

echo "== variant 23: prose mention of @sha256: alone must be NO PIN exit 2, not a missing-image format error (A-R6-NEW-02) =="
printf 'note @sha256:%s here\n' "$A322" > "$TMP/v23.txt"
run_gate "$TMP/v23.log" "$TMP/v23.txt"; rc=$?
expect_rc 2 "$rc" "variant 23" "$TMP/v23.log"
grep -q "没有找到任何.*pin" "$TMP/v23.log" && ! grep -q "digest 格式错误" "$TMP/v23.log" && echo "OK: variant 23 prose mention ignored (no pin, not a format error)" || {
  echo "FAIL: variant 23 prose mention was not ignored"; sed 's/^/    /' "$TMP/v23.log"; exit 1; }

echo "== variant 24: 64-bit digest followed by shell separators ';' / '&&' / '|' / '>' / '<' / '&' / '||' / ';echo' must be accepted (reach Docker Hub, no format error) (A-R6-NEW-03) =="
printf 'FROM docker.io/library/does-not-exist-ovo-test@sha256:%s;\nFROM docker.io/library/does-not-exist-ovo-test@sha256:%s&&echo ok\nFROM docker.io/library/does-not-exist-ovo-test@sha256:%s|cat\nFROM docker.io/library/does-not-exist-ovo-test@sha256:%s>out\nFROM docker.io/library/does-not-exist-ovo-test@sha256:%s<in\nFROM docker.io/library/does-not-exist-ovo-test@sha256:%s&\nFROM docker.io/library/does-not-exist-ovo-test@sha256:%s||echo\nFROM docker.io/library/does-not-exist-ovo-test@sha256:%s;echo\n' "$A322" "$A322" "$A322" "$A322" "$A322" "$A322" "$A322" "$A322" > "$TMP/v24.txt"
run_gate "$TMP/v24.log" "$TMP/v24.txt"; rc=$?
expect_rc 2 "$rc" "variant 24" "$TMP/v24.log"
grep -q "registry 不可达" "$TMP/v24.log" && ! grep -q "digest 格式错误" "$TMP/v24.log" && ! grep -q "digest 后有多余字符" "$TMP/v24.log" && echo "OK: variant 24 all eight shell separators accepted (reached Docker Hub)" || {
  echo "FAIL: variant 24 shell separators were not all accepted"; sed 's/^/    /' "$TMP/v24.log"; exit 1; }

echo "== variant 25: 64-bit digest followed by '=' / '!' / '?' / '*' / '~' must still FAIL exit 1 and name the trailing chars (A-R6-NEW-03 negative control) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM alpine:3.22@sha256:%s=foo\nFROM alpine:3.22@sha256:%s!foo\nFROM alpine:3.22@sha256:%s?foo\nFROM alpine:3.22@sha256:%s*foo\nFROM alpine:3.22@sha256:%s~foo\n' "$A322" "$A322" "$A322" "$A322" "$A322" "$A322" > "$TMP/v25.txt"
run_gate "$TMP/v25.log" "$TMP/v25.txt"; rc=$?
expect_rc 1 "$rc" "variant 25" "$TMP/v25.log"
grep -q "digest 后有多余字符" "$TMP/v25.log" && grep -Fq '=foo' "$TMP/v25.log" && grep -Fq '!foo' "$TMP/v25.log" && grep -Fq '?foo' "$TMP/v25.log" && grep -Fq '*foo' "$TMP/v25.log" && grep -Fq '~foo' "$TMP/v25.log" && echo "OK: variant 25 non-separators still rejected and named" || {
  echo "FAIL: variant 25 non-separators were not all rejected"; sed 's/^/    /' "$TMP/v25.log"; exit 1; }

echo "== variant 26: spaced variable image refs must be UNCHECKABLE exit 2 and named in full, never crash the verdict loop (A-R7-NEW-01) =="
printf 'FROM $(get_image alpine)@sha256:%s\nFROM $(get_image "a b")@sha256:%s\nFROM $(get_image )@sha256:%s\nFROM ${IMAGE:-foo bar}@sha256:%s\nFROM ${IMAGE:+a b}@sha256:%s\n' "$A322" "$A322" "$A322" "$A322" "$A322" > "$TMP/v26.txt"
run_gate "$TMP/v26.log" "$TMP/v26.txt"; rc=$?
expect_rc 2 "$rc" "variant 26" "$TMP/v26.log"
grep -q "变量化镜像引用无法核对" "$TMP/v26.log" && grep -Fq '$(get_image alpine)' "$TMP/v26.log" && grep -Fq '$(get_image "a b")' "$TMP/v26.log" && grep -Fq '$(get_image )' "$TMP/v26.log" && grep -Fq '${IMAGE:-foo bar}' "$TMP/v26.log" && grep -Fq '${IMAGE:+a b}' "$TMP/v26.log" && ! grep -q "unbound variable" "$TMP/v26.log" && ! grep -q "全部.*新鲜" "$TMP/v26.log" && echo "OK: variant 26 all five spaced refs uncheckable and named, no crash" || {
  echo "FAIL: variant 26 spaced refs were not all reported uncheckable"; sed 's/^/    /' "$TMP/v26.log"; exit 1; }

echo "== variant 26b: fresh pin plus a spaced variable ref must still print the fresh verdict for the first pin (A-R7-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM $(get_image alpine)@sha256:%s\n' "$A322" "$A322" > "$TMP/v26b.txt"
run_gate "$TMP/v26b.log" "$TMP/v26b.txt"; rc=$?
expect_rc 2 "$rc" "variant 26b" "$TMP/v26b.log"
grep -q "^fresh: alpine:3.22@" "$TMP/v26b.log" && grep -Fq '$(get_image alpine)' "$TMP/v26b.log" && ! grep -q "unbound variable" "$TMP/v26b.log" && echo "OK: variant 26b fresh verdict printed, spaced ref named" || {
  echo "FAIL: variant 26b fresh verdict was lost or the spaced ref was not named"; sed 's/^/    /' "$TMP/v26b.log"; exit 1; }

echo "== variant 26c: spaced variable image with 63-bit digest must still FAIL exit 1 via precheck and name the length (A-R7-NEW-01) =="
printf 'FROM $(get_image alpine)@sha256:%s\n' "${A322:0:63}" > "$TMP/v26c.txt"
run_gate "$TMP/v26c.log" "$TMP/v26c.txt"; rc=$?
expect_rc 1 "$rc" "variant 26c" "$TMP/v26c.log"
grep -q "63 位" "$TMP/v26c.log" && grep -Fq '$(get_image alpine)' "$TMP/v26c.log" && echo "OK: variant 26c 63-bit spaced ref caught and named" || {
  echo "FAIL: variant 26c 63-bit spaced ref was not caught"; sed 's/^/    /' "$TMP/v26c.log"; exit 1; }

echo "== variant 27: '#' inside single/double quotes or \$(...) must not strip a live stale pin on the same line (A-R7-NEW-02) =="
printf 'FROM alpine:3.22@sha256:%s\nRUN echo "a#b" && docker pull alpine:3.21@sha256:%s\n' "$A322" "$ALAT" > "$TMP/v27.txt"
run_gate "$TMP/v27.log" "$TMP/v27.txt"; rc=$?
expect_rc 1 "$rc" "variant 27" "$TMP/v27.log"
grep -q "digest pin 已过期" "$TMP/v27.log" && grep -q "alpine:3.21" "$TMP/v27.log" && echo "OK: variant 27 double-quoted '#' did not hide the stale pin" || {
  echo "FAIL: variant 27 stale pin behind double-quoted '#' was missed"; sed 's/^/    /' "$TMP/v27.log"; exit 1; }

echo "== variant 27b: '#' inside single quotes must not strip a live stale pin (A-R7-NEW-02) =="
printf 'RUN echo '"'"'a#b'"'"' && docker pull alpine:3.21@sha256:%s\n' "$ALAT" > "$TMP/v27b.txt"
run_gate "$TMP/v27b.log" "$TMP/v27b.txt"; rc=$?
expect_rc 1 "$rc" "variant 27b" "$TMP/v27b.log"
grep -q "digest pin 已过期" "$TMP/v27b.log" && grep -q "alpine:3.21" "$TMP/v27b.log" && echo "OK: variant 27b single-quoted '#' did not hide the stale pin" || {
  echo "FAIL: variant 27b stale pin behind single-quoted '#' was missed"; sed 's/^/    /' "$TMP/v27b.log"; exit 1; }

echo "== variant 27c: '#' inside \$(...) must not strip a live stale pin (A-R7-NEW-02) =="
printf 'FROM alpine:3.22@sha256:%s\nRUN echo $(echo #x) && docker pull alpine:3.21@sha256:%s\n' "$A322" "$ALAT" > "$TMP/v27c.txt"
run_gate "$TMP/v27c.log" "$TMP/v27c.txt"; rc=$?
expect_rc 1 "$rc" "variant 27c" "$TMP/v27c.log"
grep -q "digest pin 已过期" "$TMP/v27c.log" && grep -q "alpine:3.21" "$TMP/v27c.log" && echo "OK: variant 27c '#'-in-command-substitution did not hide the stale pin" || {
  echo "FAIL: variant 27c stale pin behind '#'-in-command-substitution was missed"; sed 's/^/    /' "$TMP/v27c.log"; exit 1; }

echo "== variant 27d: '\${IMAGE#alpine}' operator '#' must still be kept (uncheckable exit 2, not stripped) (A-R7-NEW-02) =="
printf 'FROM ${IMAGE#alpine}@sha256:%s\n' "$A322" > "$TMP/v27d.txt"
run_gate "$TMP/v27d.log" "$TMP/v27d.txt"; rc=$?
expect_rc 2 "$rc" "variant 27d" "$TMP/v27d.log"
grep -q "变量化镜像引用无法核对" "$TMP/v27d.log" && grep -Fq '${IMAGE#alpine}' "$TMP/v27d.log" && echo "OK: variant 27d operator '#' kept" || {
  echo "FAIL: variant 27d operator '#' was not kept"; sed 's/^/    /' "$TMP/v27d.log"; exit 1; }

echo "== variant 27e: a real trailing comment must still be stripped (old pin in the comment stays ignored) (A-R7-NEW-02) =="
printf 'FROM docker.io/library/does-not-exist-ovo-test@sha256:%s # FROM alpine:3.22@sha256:%s\n' "$A322" "$ALAT" > "$TMP/v27e.txt"
run_gate "$TMP/v27e.log" "$TMP/v27e.txt"; rc=$?
expect_rc 2 "$rc" "variant 27e" "$TMP/v27e.log"
grep -q "registry 不可达" "$TMP/v27e.log" && ! grep -q "digest 格式错误" "$TMP/v27e.log" && ! grep -q "已过期" "$TMP/v27e.log" && echo "OK: variant 27e trailing comment still stripped" || {
  echo "FAIL: variant 27e trailing comment was not stripped"; sed 's/^/    /' "$TMP/v27e.log"; exit 1; }

echo "== variant 28: '#' inside a double quote spanning a backslash continuation must not hide a live stale pin on the continuation line (A-R8-NEW-01) =="
printf 'RUN echo "foo \\\nbar#b" && docker pull alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v28.txt"
run_gate "$TMP/v28.log" "$TMP/v28.txt"; rc=$?
expect_rc 1 "$rc" "variant 28" "$TMP/v28.log"
grep -q "digest pin 已过期" "$TMP/v28.log" && grep -q "alpine:3.21" "$TMP/v28.log" && grep -q "v28.txt:2" "$TMP/v28.log" && echo "OK: variant 28 continuation-line quoted '#' did not hide the stale pin (named at physical line 2)" || {
  echo "FAIL: variant 28 stale pin on the continuation line was missed or mislocated"; sed 's/^/    /' "$TMP/v28.log"; exit 1; }

echo "== variant 28b: a comment after the closing quote on the continuation line must still be stripped (A-R8-NEW-02) =="
printf 'RUN echo "foo \\\nbar" # FROM alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v28b.txt"
run_gate "$TMP/v28b.log" "$TMP/v28b.txt"; rc=$?
expect_rc 0 "$rc" "variant 28b" "$TMP/v28b.log"
grep -q "全部 1 类镜像 digest pin 新鲜" "$TMP/v28b.log" && ! grep -q "已过期" "$TMP/v28b.log" && echo "OK: variant 28b continuation-line comment still stripped" || {
  echo "FAIL: variant 28b comment pin on the continuation line was not stripped"; sed 's/^/    /' "$TMP/v28b.log"; exit 1; }

echo "== variant 28c: a double quote spanning two backslash continuations must not hide a live stale pin (A-R8-NEW-01, multi-line) =="
printf 'RUN echo "foo \\\nbar \\\nbaz#b" && docker pull alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v28c.txt"
run_gate "$TMP/v28c.log" "$TMP/v28c.txt"; rc=$?
expect_rc 1 "$rc" "variant 28c" "$TMP/v28c.log"
grep -q "digest pin 已过期" "$TMP/v28c.log" && grep -q "alpine:3.21" "$TMP/v28c.log" && grep -q "v28c.txt:3" "$TMP/v28c.log" && echo "OK: variant 28c multi-line continuation quoted '#' did not hide the stale pin (named at physical line 3)" || {
  echo "FAIL: variant 28c stale pin after two continuations was missed or mislocated"; sed 's/^/    /' "$TMP/v28c.log"; exit 1; }

echo "== variant 28d: '#' inside \${...} spanning a backslash continuation must stay protected (A-R8-NEW-01, expansion across lines) =="
printf 'RUN echo "${X:-foo \\\na#b}" && docker pull alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v28d.txt"
run_gate "$TMP/v28d.log" "$TMP/v28d.txt"; rc=$?
expect_rc 1 "$rc" "variant 28d" "$TMP/v28d.log"
grep -q "digest pin 已过期" "$TMP/v28d.log" && grep -q "alpine:3.21" "$TMP/v28d.log" && grep -q "v28d.txt:2" "$TMP/v28d.log" && echo "OK: variant 28d '#'-in-expansion across the continuation did not hide the stale pin" || {
  echo "FAIL: variant 28d stale pin behind '#'-in-expansion across the continuation was missed"; sed 's/^/    /' "$TMP/v28d.log"; exit 1; }

echo "== variant 28e: '#' inside \$(...) spanning a backslash continuation must stay protected (A-R8-NEW-01, command substitution across lines) =="
printf 'RUN echo "$(echo foo \\\n#x)" && docker pull alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v28e.txt"
run_gate "$TMP/v28e.log" "$TMP/v28e.txt"; rc=$?
expect_rc 1 "$rc" "variant 28e" "$TMP/v28e.log"
grep -q "digest pin 已过期" "$TMP/v28e.log" && grep -q "alpine:3.21" "$TMP/v28e.log" && grep -q "v28e.txt:2" "$TMP/v28e.log" && echo "OK: variant 28e '#'-in-command-substitution across the continuation did not hide the stale pin" || {
  echo "FAIL: variant 28e stale pin behind '#'-in-command-substitution across the continuation was missed"; sed 's/^/    /' "$TMP/v28e.log"; exit 1; }

echo "== variant 28f: a comment after the closing quote on the second continuation line must still be stripped (A-R8-NEW-02, multi-line) =="
printf 'RUN echo "foo \\\nbar \\\nbaz" # FROM alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v28f.txt"
run_gate "$TMP/v28f.log" "$TMP/v28f.txt"; rc=$?
expect_rc 0 "$rc" "variant 28f" "$TMP/v28f.log"
grep -q "全部 1 类镜像 digest pin 新鲜" "$TMP/v28f.log" && ! grep -q "已过期" "$TMP/v28f.log" && echo "OK: variant 28f multi-line continuation comment still stripped" || {
  echo "FAIL: variant 28f comment pin after two continuations was not stripped"; sed 's/^/    /' "$TMP/v28f.log"; exit 1; }

echo "== variant 29: '#' inside a double quote spanning a bare newline (no backslash) must not hide a live stale pin on the next line (A-R9-NEW-01) =="
printf 'RUN echo "foo\nbar#b" && docker pull alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v29.txt"
run_gate "$TMP/v29.log" "$TMP/v29.txt"; rc=$?
expect_rc 1 "$rc" "variant 29" "$TMP/v29.log"
grep -q "digest pin 已过期" "$TMP/v29.log" && grep -q "alpine:3.21" "$TMP/v29.log" && grep -q "v29.txt:2" "$TMP/v29.log" && echo "OK: variant 29 bare-newline quoted '#' did not hide the stale pin (named at physical line 2)" || {
  echo "FAIL: variant 29 stale pin after the bare newline was missed or mislocated"; sed 's/^/    /' "$TMP/v29.log"; exit 1; }

echo "== variant 29b: '#' inside \${...} spanning a bare newline must stay protected (A-R9-NEW-01, expansion across lines) =="
printf 'RUN echo "${X:-foo\na#b}" && docker pull alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v29b.txt"
run_gate "$TMP/v29b.log" "$TMP/v29b.txt"; rc=$?
expect_rc 1 "$rc" "variant 29b" "$TMP/v29b.log"
grep -q "digest pin 已过期" "$TMP/v29b.log" && grep -q "alpine:3.21" "$TMP/v29b.log" && grep -q "v29b.txt:2" "$TMP/v29b.log" && echo "OK: variant 29b '#'-in-expansion across the bare newline did not hide the stale pin" || {
  echo "FAIL: variant 29b stale pin behind '#'-in-expansion across the bare newline was missed"; sed 's/^/    /' "$TMP/v29b.log"; exit 1; }

echo "== variant 29c: '#' inside a single quote spanning a bare newline must not hide a live stale pin (A-R9-NEW-01) =="
printf 'RUN echo '"'"'foo\nbar#b'"'"' && docker pull alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v29c.txt"
run_gate "$TMP/v29c.log" "$TMP/v29c.txt"; rc=$?
expect_rc 1 "$rc" "variant 29c" "$TMP/v29c.log"
grep -q "digest pin 已过期" "$TMP/v29c.log" && grep -q "alpine:3.21" "$TMP/v29c.log" && grep -q "v29c.txt:2" "$TMP/v29c.log" && echo "OK: variant 29c bare-newline single-quoted '#' did not hide the stale pin" || {
  echo "FAIL: variant 29c stale pin behind single-quoted '#' across the bare newline was missed"; sed 's/^/    /' "$TMP/v29c.log"; exit 1; }

echo "== variant 29d: a comment after the closing double quote on the bare-newline line must still be stripped (A-R9-NEW-02) =="
printf 'RUN echo "foo\nbar" # FROM alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v29d.txt"
run_gate "$TMP/v29d.log" "$TMP/v29d.txt"; rc=$?
expect_rc 0 "$rc" "variant 29d" "$TMP/v29d.log"
grep -q "全部 1 类镜像 digest pin 新鲜" "$TMP/v29d.log" && ! grep -q "已过期" "$TMP/v29d.log" && echo "OK: variant 29d bare-newline comment after the closing quote still stripped" || {
  echo "FAIL: variant 29d comment pin on the bare-newline line was not stripped"; sed 's/^/    /' "$TMP/v29d.log"; exit 1; }

echo "== variant 29e: a comment after the closing single quote on the bare-newline line must still be stripped (A-R9-NEW-02) =="
printf 'RUN echo '"'"'foo\nbar'"'"' # FROM alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v29e.txt"
run_gate "$TMP/v29e.log" "$TMP/v29e.txt"; rc=$?
expect_rc 0 "$rc" "variant 29e" "$TMP/v29e.log"
grep -q "全部 1 类镜像 digest pin 新鲜" "$TMP/v29e.log" && ! grep -q "已过期" "$TMP/v29e.log" && echo "OK: variant 29e bare-newline comment after the closing single quote still stripped" || {
  echo "FAIL: variant 29e comment pin on the bare-newline line was not stripped"; sed 's/^/    /' "$TMP/v29e.log"; exit 1; }

echo "== variant 29f: a comment after \${...} closes on the bare-newline line must still be stripped (A-R9-NEW-02, k20) =="
printf 'RUN echo "${X:-foo\nbar} # FROM alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v29f.txt"
run_gate "$TMP/v29f.log" "$TMP/v29f.txt"; rc=$?
expect_rc 0 "$rc" "variant 29f" "$TMP/v29f.log"
grep -q "全部 1 类镜像 digest pin 新鲜" "$TMP/v29f.log" && ! grep -q "已过期" "$TMP/v29f.log" && echo "OK: variant 29f bare-newline comment after the expansion closed still stripped" || {
  echo "FAIL: variant 29f comment pin after the expansion closed was not stripped"; sed 's/^/    /' "$TMP/v29f.log"; exit 1; }

echo "== variant 29g: same as 29f with the closing double quote present (A-R9-NEW-02, k20 realistic form) =="
printf 'RUN echo "${X:-foo\nbar}" # FROM alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v29g.txt"
run_gate "$TMP/v29g.log" "$TMP/v29g.txt"; rc=$?
expect_rc 0 "$rc" "variant 29g" "$TMP/v29g.log"
grep -q "全部 1 类镜像 digest pin 新鲜" "$TMP/v29g.log" && ! grep -q "已过期" "$TMP/v29g.log" && echo "OK: variant 29g realistic closed-quote form still stripped" || {
  echo "FAIL: variant 29g comment pin in the realistic closed-quote form was not stripped"; sed 's/^/    /' "$TMP/v29g.log"; exit 1; }

echo "== variant 29h: a comment after \$(...) closes on the bare-newline line must still be stripped (A-R9-NEW-02, k23) =="
printf 'RUN echo $(echo foo\nbar) # FROM alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v29h.txt"
run_gate "$TMP/v29h.log" "$TMP/v29h.txt"; rc=$?
expect_rc 0 "$rc" "variant 29h" "$TMP/v29h.log"
grep -q "全部 1 类镜像 digest pin 新鲜" "$TMP/v29h.log" && ! grep -q "已过期" "$TMP/v29h.log" && echo "OK: variant 29h bare-newline comment after the command substitution closed still stripped" || {
  echo "FAIL: variant 29h comment pin after the command substitution closed was not stripped"; sed 's/^/    /' "$TMP/v29h.log"; exit 1; }

echo "== variant 29i: same as 29h with the closing double quote present (A-R9-NEW-02, k23 realistic form) =="
printf 'RUN echo "$(echo foo\nbar)" # FROM alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v29i.txt"
run_gate "$TMP/v29i.log" "$TMP/v29i.txt"; rc=$?
expect_rc 0 "$rc" "variant 29i" "$TMP/v29i.log"
grep -q "全部 1 类镜像 digest pin 新鲜" "$TMP/v29i.log" && ! grep -q "已过期" "$TMP/v29i.log" && echo "OK: variant 29i realistic closed-quote form still stripped" || {
  echo "FAIL: variant 29i comment pin in the realistic closed-quote form was not stripped"; sed 's/^/    /' "$TMP/v29i.log"; exit 1; }

echo "== variant 30: 'FROM @sha256:' with no image name mixed with a valid pin must FAIL exit 1 and name the missing image (A-R9-NEW-03) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM @sha256:%s\n' "$A322" "$ALAT" > "$TMP/v30.txt"
run_gate "$TMP/v30.log" "$TMP/v30.txt"; rc=$?
expect_rc 1 "$rc" "variant 30" "$TMP/v30.log"
grep -q "缺少镜像名" "$TMP/v30.log" && grep -q "v30.txt:2" "$TMP/v30.log" && echo "OK: variant 30 keyword bare '@' caught and named" || {
  echo "FAIL: variant 30 keyword bare '@' was not caught"; sed 's/^/    /' "$TMP/v30.log"; exit 1; }

echo "== variant 30b: 'FROM alpine @sha256:' mixed with a valid pin must FAIL exit 1 and name the missing image (A-R9-NEW-03) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM alpine @sha256:%s\n' "$A322" "$ALAT" > "$TMP/v30b.txt"
run_gate "$TMP/v30b.log" "$TMP/v30b.txt"; rc=$?
expect_rc 1 "$rc" "variant 30b" "$TMP/v30b.log"
grep -q "缺少镜像名" "$TMP/v30b.log" && grep -q "v30b.txt:2" "$TMP/v30b.log" && echo "OK: variant 30b 'FROM <name> @' caught and named" || {
  echo "FAIL: variant 30b 'FROM <name> @' was not caught"; sed 's/^/    /' "$TMP/v30b.log"; exit 1; }

echo "== variant 30c: 'image: postgres @sha256:' mixed with a valid pin must FAIL exit 1 and name the missing image (A-R9-NEW-03) =="
printf 'FROM alpine:3.22@sha256:%s\nimage: postgres @sha256:%s\n' "$A322" "$ALAT" > "$TMP/v30c.txt"
run_gate "$TMP/v30c.log" "$TMP/v30c.txt"; rc=$?
expect_rc 1 "$rc" "variant 30c" "$TMP/v30c.log"
grep -q "缺少镜像名" "$TMP/v30c.log" && grep -q "v30c.txt:2" "$TMP/v30c.log" && echo "OK: variant 30c 'image: <name> @' caught and named" || {
  echo "FAIL: variant 30c 'image: <name> @' was not caught"; sed 's/^/    /' "$TMP/v30c.log"; exit 1; }

echo "== variant 30d: prose mention of @sha256: plus a fresh pin must stay exit 0 with no format error (A-R9-NEW-03 negative control) =="
printf 'note @sha256:%s here\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v30d.txt"
run_gate "$TMP/v30d.log" "$TMP/v30d.txt"; rc=$?
expect_rc 0 "$rc" "variant 30d" "$TMP/v30d.log"
grep -q "全部 1 类镜像 digest pin 新鲜" "$TMP/v30d.log" && ! grep -q "digest 格式错误" "$TMP/v30d.log" && echo "OK: variant 30d prose mention still ignored (no pin, not a format error)" || {
  echo "FAIL: variant 30d prose mention was not ignored"; sed 's/^/    /' "$TMP/v30d.log"; exit 1; }

echo "== variant 31: '#' inside a NEW double quote opened after a bare-newline \${...} closed must stay protected (A-R10-NEW-01, expclosed must not stick) =="
printf 'RUN echo "${X:-foo\nbar}" "x" "a#b" && docker pull alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v31.txt"
run_gate "$TMP/v31.log" "$TMP/v31.txt"; rc=$?
expect_rc 1 "$rc" "variant 31" "$TMP/v31.log"
grep -q "digest pin 已过期" "$TMP/v31.log" && grep -q "alpine:3.21" "$TMP/v31.log" && grep -q "v31.txt:2" "$TMP/v31.log" && echo "OK: variant 31 requoted '#' after the expansion closed did not hide the stale pin (named at physical line 2)" || {
  echo "FAIL: variant 31 stale pin behind the requoted '#' was missed or mislocated"; sed 's/^/    /' "$TMP/v31.log"; exit 1; }

echo "== variant 31b: same as 31 with \$(...) closing on the bare-newline line (A-R10-NEW-01, preset path) =="
printf 'RUN echo "$(echo foo\nbar)" "x" "a#b" && docker pull alpine:3.21@sha256:%s\nFROM alpine:3.22@sha256:%s\n' "$ALAT" "$A322" > "$TMP/v31b.txt"
run_gate "$TMP/v31b.log" "$TMP/v31b.txt"; rc=$?
expect_rc 1 "$rc" "variant 31b" "$TMP/v31b.log"
grep -q "digest pin 已过期" "$TMP/v31b.log" && grep -q "alpine:3.21" "$TMP/v31b.log" && grep -q "v31b.txt:2" "$TMP/v31b.log" && echo "OK: variant 31b requoted '#' after the command substitution closed did not hide the stale pin (named at physical line 2)" || {
  echo "FAIL: variant 31b stale pin behind the requoted '#' was missed or mislocated"; sed 's/^/    /' "$TMP/v31b.log"; exit 1; }

echo "== variant 31c: 'IMAGE: postgres @sha256:' (all-uppercase keyword) mixed with a valid pin must FAIL exit 1 and name the missing image (A-R10-NEW-02) =="
printf 'FROM alpine:3.22@sha256:%s\nIMAGE: postgres @sha256:%s\n' "$A322" "$ALAT" > "$TMP/v31c.txt"
run_gate "$TMP/v31c.log" "$TMP/v31c.txt"; rc=$?
expect_rc 1 "$rc" "variant 31c" "$TMP/v31c.log"
grep -q "缺少镜像名" "$TMP/v31c.log" && grep -q "v31c.txt:2" "$TMP/v31c.log" && echo "OK: variant 31c all-uppercase 'IMAGE:' caught and named" || {
  echo "FAIL: variant 31c all-uppercase 'IMAGE:' was not caught"; sed 's/^/    /' "$TMP/v31c.log"; exit 1; }

echo "== variant 31d: 'FROM a b @sha256:' (two words between FROM and @) mixed with a valid pin must FAIL exit 1 and name the missing image (A-R10-NEW-02) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM a b @sha256:%s\n' "$A322" "$ALAT" > "$TMP/v31d.txt"
run_gate "$TMP/v31d.log" "$TMP/v31d.txt"; rc=$?
expect_rc 1 "$rc" "variant 31d" "$TMP/v31d.log"
grep -q "缺少镜像名" "$TMP/v31d.log" && grep -q "v31d.txt:2" "$TMP/v31d.log" && echo "OK: variant 31d 'FROM <two words> @' caught and named" || {
  echo "FAIL: variant 31d 'FROM <two words> @' was not caught"; sed 's/^/    /' "$TMP/v31d.log"; exit 1; }

echo "== variant 31e: 'IMAGE: postgres @<64-bit hex>' (all-uppercase keyword, bare hex) must FAIL exit 1 and name the missing sha256: prefix (A-R10-NEW-02) =="
printf 'FROM alpine:3.22@sha256:%s\nIMAGE: postgres @%s\n' "$A322" "$ALAT" > "$TMP/v31e.txt"
run_gate "$TMP/v31e.log" "$TMP/v31e.txt"; rc=$?
expect_rc 1 "$rc" "variant 31e" "$TMP/v31e.log"
grep -q "缺少 sha256: 前缀" "$TMP/v31e.log" && grep -q "v31e.txt:2" "$TMP/v31e.log" && echo "OK: variant 31e all-uppercase 'IMAGE:' bare hex caught and named" || {
  echo "FAIL: variant 31e all-uppercase 'IMAGE:' bare hex was not caught"; sed 's/^/    /' "$TMP/v31e.log"; exit 1; }

echo "== variant 31f: 'FROM a b @<64-bit hex>' (two words, bare hex) must FAIL exit 1 and name the missing sha256: prefix (A-R10-NEW-02) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM a b @%s\n' "$A322" "$ALAT" > "$TMP/v31f.txt"
run_gate "$TMP/v31f.log" "$TMP/v31f.txt"; rc=$?
expect_rc 1 "$rc" "variant 31f" "$TMP/v31f.log"
grep -q "缺少 sha256: 前缀" "$TMP/v31f.log" && grep -q "v31f.txt:2" "$TMP/v31f.log" && echo "OK: variant 31f 'FROM <two words> @' bare hex caught and named" || {
  echo "FAIL: variant 31f 'FROM <two words> @' bare hex was not caught"; sed 's/^/    /' "$TMP/v31f.log"; exit 1; }

echo "== variant 31g: 'IMAGE: postgres @<40-bit git SHA>' plus a fresh pin must stay exit 0 with no format error (A-R10-NEW-02 negative control) =="
printf 'IMAGE: postgres @11bd71901bbe5b1630ceea73d27597364c9af683\nFROM alpine:3.22@sha256:%s\n' "$A322" > "$TMP/v31g.txt"
run_gate "$TMP/v31g.log" "$TMP/v31g.txt"; rc=$?
expect_rc 0 "$rc" "variant 31g" "$TMP/v31g.log"
grep -q "全部 1 类镜像 digest pin 新鲜" "$TMP/v31g.log" && ! grep -q "digest 格式错误" "$TMP/v31g.log" && echo "OK: variant 31g 40-bit git SHA after all-uppercase 'IMAGE:' still excluded" || {
  echo "FAIL: variant 31g 40-bit git SHA was not excluded"; sed 's/^/    /' "$TMP/v31g.log"; exit 1; }

echo "== variant 32: 'FROM a b c @sha256:' (three words between FROM and @) mixed with a valid pin must FAIL exit 1 and name the missing image (A-R11-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM a b c @sha256:%s\n' "$A322" "$ALAT" > "$TMP/v32.txt"
run_gate "$TMP/v32.log" "$TMP/v32.txt"; rc=$?
expect_rc 1 "$rc" "variant 32" "$TMP/v32.log"
grep -q "缺少镜像名" "$TMP/v32.log" && grep -q "v32.txt:2" "$TMP/v32.log" && echo "OK: variant 32 'FROM <three words> @' caught and named" || {
  echo "FAIL: variant 32 'FROM <three words> @' was not caught"; sed 's/^/    /' "$TMP/v32.log"; exit 1; }

echo "== variant 32b: 'FROM a b c @<64-bit hex>' (three words, bare hex) must FAIL exit 1 and name the missing sha256: prefix (A-R11-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM a b c @%s\n' "$A322" "$ALAT" > "$TMP/v32b.txt"
run_gate "$TMP/v32b.log" "$TMP/v32b.txt"; rc=$?
expect_rc 1 "$rc" "variant 32b" "$TMP/v32b.log"
grep -q "缺少 sha256: 前缀" "$TMP/v32b.log" && grep -q "v32b.txt:2" "$TMP/v32b.log" && echo "OK: variant 32b 'FROM <three words> @' bare hex caught and named" || {
  echo "FAIL: variant 32b 'FROM <three words> @' bare hex was not caught"; sed 's/^/    /' "$TMP/v32b.log"; exit 1; }

echo "== variant 32c: 'IMAGE: a b c @sha256:' (three words between IMAGE: and @) mixed with a valid pin must FAIL exit 1 and name the missing image (A-R11-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\nIMAGE: a b c @sha256:%s\n' "$A322" "$ALAT" > "$TMP/v32c.txt"
run_gate "$TMP/v32c.log" "$TMP/v32c.txt"; rc=$?
expect_rc 1 "$rc" "variant 32c" "$TMP/v32c.log"
grep -q "缺少镜像名" "$TMP/v32c.log" && grep -q "v32c.txt:2" "$TMP/v32c.log" && echo "OK: variant 32c 'IMAGE: <three words> @' caught and named" || {
  echo "FAIL: variant 32c 'IMAGE: <three words> @' was not caught"; sed 's/^/    /' "$TMP/v32c.log"; exit 1; }

echo "== variant 32d: 'FROM a b c @<40-bit git SHA>' plus a fresh pin must stay exit 0 with no format error (A-R11-NEW-01 negative control) =="
printf 'FROM a b c @11bd71901bbe5b1630ceea73d27597364c9af683\nFROM alpine:3.22@sha256:%s\n' "$A322" > "$TMP/v32d.txt"
run_gate "$TMP/v32d.log" "$TMP/v32d.txt"; rc=$?
expect_rc 0 "$rc" "variant 32d" "$TMP/v32d.log"
grep -q "全部 1 类镜像 digest pin 新鲜" "$TMP/v32d.log" && ! grep -q "digest 格式错误" "$TMP/v32d.log" && echo "OK: variant 32d 40-bit git SHA after three words still excluded" || {
  echo "FAIL: variant 32d 40-bit git SHA was not excluded"; sed 's/^/    /' "$TMP/v32d.log"; exit 1; }

echo "== variant 33: 'FROM a b c d @sha256:' (four words between FROM and @) mixed with a valid pin must FAIL exit 1 and name the missing image (A-R15-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM a b c d @sha256:%s\n' "$A322" "$ALAT" > "$TMP/v33.txt"
run_gate "$TMP/v33.log" "$TMP/v33.txt"; rc=$?
expect_rc 1 "$rc" "variant 33" "$TMP/v33.log"
grep -q "缺少镜像名" "$TMP/v33.log" && grep -q "v33.txt:2" "$TMP/v33.log" && echo "OK: variant 33 'FROM <four words> @' caught and named" || {
  echo "FAIL: variant 33 'FROM <four words> @' was not caught"; sed 's/^/    /' "$TMP/v33.log"; exit 1; }

echo "== variant 33b: 'FROM a b c d e @<64-bit hex>' (five words, bare hex) must FAIL exit 1 and name the missing sha256: prefix (A-R15-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM a b c d e @%s\n' "$A322" "$ALAT" > "$TMP/v33b.txt"
run_gate "$TMP/v33b.log" "$TMP/v33b.txt"; rc=$?
expect_rc 1 "$rc" "variant 33b" "$TMP/v33b.log"
grep -q "缺少 sha256: 前缀" "$TMP/v33b.log" && grep -q "v33b.txt:2" "$TMP/v33b.log" && echo "OK: variant 33b 'FROM <five words> @' bare hex caught and named" || {
  echo "FAIL: variant 33b 'FROM <five words> @' bare hex was not caught"; sed 's/^/    /' "$TMP/v33b.log"; exit 1; }

echo "== variant 33c: 'iMaGe: a b c @sha256:' (mixed-case keyword) mixed with a valid pin must FAIL exit 1 and name the missing image (A-R15-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\niMaGe: a b c @sha256:%s\n' "$A322" "$ALAT" > "$TMP/v33c.txt"
run_gate "$TMP/v33c.log" "$TMP/v33c.txt"; rc=$?
expect_rc 1 "$rc" "variant 33c" "$TMP/v33c.log"
grep -q "缺少镜像名" "$TMP/v33c.log" && grep -q "v33c.txt:2" "$TMP/v33c.log" && echo "OK: variant 33c mixed-case 'iMaGe:' caught and named" || {
  echo "FAIL: variant 33c mixed-case 'iMaGe:' was not caught"; sed 's/^/    /' "$TMP/v33c.log"; exit 1; }

echo "== variant 33d: 'FROM<TAB>a<TAB>b<TAB>c<TAB>@sha256:' (Tab-separated words) mixed with a valid pin must FAIL exit 1 and name the missing image (A-R15-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\nFROM\ta\tb\tc\t@sha256:%s\n' "$A322" "$ALAT" > "$TMP/v33d.txt"
run_gate "$TMP/v33d.log" "$TMP/v33d.txt"; rc=$?
expect_rc 1 "$rc" "variant 33d" "$TMP/v33d.log"
grep -q "缺少镜像名" "$TMP/v33d.log" && grep -q "v33d.txt:2" "$TMP/v33d.log" && echo "OK: variant 33d Tab-separated words caught and named" || {
  echo "FAIL: variant 33d Tab-separated words were not caught"; sed 's/^/    /' "$TMP/v33d.log"; exit 1; }

echo "== variant 33e: 'from a b c @sha256:' (all-lowercase keyword) mixed with a valid pin must FAIL exit 1 and name the missing image (A-R15-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\nfrom a b c @sha256:%s\n' "$A322" "$ALAT" > "$TMP/v33e.txt"
run_gate "$TMP/v33e.log" "$TMP/v33e.txt"; rc=$?
expect_rc 1 "$rc" "variant 33e" "$TMP/v33e.log"
grep -q "缺少镜像名" "$TMP/v33e.log" && grep -q "v33e.txt:2" "$TMP/v33e.log" && echo "OK: variant 33e all-lowercase 'from' caught and named" || {
  echo "FAIL: variant 33e all-lowercase 'from' was not caught"; sed 's/^/    /' "$TMP/v33e.log"; exit 1; }

echo "== variant 33f: 'IMAGE: a b c d @<64-bit hex>' (four words, bare hex) must FAIL exit 1 and name the missing sha256: prefix (A-R15-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\nIMAGE: a b c d @%s\n' "$A322" "$ALAT" > "$TMP/v33f.txt"
run_gate "$TMP/v33f.log" "$TMP/v33f.txt"; rc=$?
expect_rc 1 "$rc" "variant 33f" "$TMP/v33f.log"
grep -q "缺少 sha256: 前缀" "$TMP/v33f.log" && grep -q "v33f.txt:2" "$TMP/v33f.log" && echo "OK: variant 33f 'IMAGE: <four words> @' bare hex caught and named" || {
  echo "FAIL: variant 33f 'IMAGE: <four words> @' bare hex was not caught"; sed 's/^/    /' "$TMP/v33f.log"; exit 1; }

echo "== variant 33g: 'From a B c @sha256:' (keyword and words mixed case) mixed with a valid pin must FAIL exit 1 and name the missing image (A-R15-NEW-01) =="
printf 'FROM alpine:3.22@sha256:%s\nFrom a B c @sha256:%s\n' "$A322" "$ALAT" > "$TMP/v33g.txt"
run_gate "$TMP/v33g.log" "$TMP/v33g.txt"; rc=$?
expect_rc 1 "$rc" "variant 33g" "$TMP/v33g.log"
grep -q "缺少镜像名" "$TMP/v33g.log" && grep -q "v33g.txt:2" "$TMP/v33g.log" && echo "OK: variant 33g mixed-case 'From a B c' caught and named" || {
  echo "FAIL: variant 33g mixed-case 'From a B c' was not caught"; sed 's/^/    /' "$TMP/v33g.log"; exit 1; }

echo "SELFTEST PASS"
