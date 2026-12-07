#!/usr/bin/env bash
# check-doc-consistency-selftest.sh — 文档一致性门禁的变体自检（A4-02）。
#
# 背景：本门此前无变异自测。本自检把整棵树镜像到临时目录（doc 门
# 的读取面横跨 doc/skills/脚本/后端/前端，逐文件镜像易漏面，整树
# 镜像 28MB 量级可接受；vite-frontend/node_modules 以符号链接指回
# 真实树，与门禁在 CI 前端 job 的运行前提一致）：未变异镜像必须
# PASS；两个变体必须 FAIL 并点名——(1) 技能包 package.json 版本与
# SKILL.md/ai-skill.md 脱钩（§3 三处一致）；(2) 技能包引用不存在的
# 路由（§2 幽灵接口）。
#
# 前提：node 在 PATH；go 在场时 §10/§16 等子项实核、无 go 时按门
# 自身口径 PENDING（不影响本自检的变体判定面——两变体均为纯文本
# 对账）。CI 的 gate-selftests job 所在 runner 自带 go 并先装前端
# 依赖；本地同理（未装依赖时 §14 会先红在环境前提上，按其输出装
# 依赖后复跑）。
#
# （原变体 4 对应的 §18 去重键口径门已随订阅
# 去重功能于 2.1.2 删除，同波拆除；变体 5–7 对应的 §19–§21 已随
# 文字指南删除而拆除。）§10(b) 的 x 包计数标记属
# 环境漂移敏感面（合并波次新增带测试包即漂移），不属本自检变体
# 面：计数对账由 INT-3/R2 在合并尖端按实数重标定并点名。
# FIX-XCOUNT 扩围：变体 8 覆盖 §10(b) x 包计数标记
# （ci-build.yml 的 [K11-COUNT:x-tested/x-untested] 声称 vs go list
# 实数）。标记在 int-wave 尖端 e5a83bf1 按实数重标定为 55/153
# （基线 557322be 实数 45/162——INT-3 合入波次给 9 个既有包新增
# 首个测试文件、FIX-LOGS 新增 internal/util/eventlog 包且自带
# 测试，净增 1 包，逐项对账见重标定提交说明）；INT-3 第三轮合入
# 又给 4 个既有包新增首个测试文件（internal/util/kcp、
# internal/util/resolver、limiter/rate、listener/kcp），总数仍
# 208，标记随之重标定为 59/149（逐包差集见重标定提交说明）。
# 变体 8 把镜像内
# 标记的 x-tested 数字改坏，必须被 §10(b) 抓红并点名（FAIL 行含
# 「声称 tested=」且给出实数）。无 go 时 §10(b) 按门自身口径
# PENDING 未核、变体不可判定，本自检在无 go 环境直接 FAIL 点名
# 环境前提（与头部「无 go 时 §10/§16 等子项实核」口径一致），
# 不静默跳过。注：变体 4–7（FIX-DOC-R 的 §18–§21 四族）与本变体
# 同树，合并后自检依次跑变体 1、2、8。
# （变体 9–12 对应的 §22 四钉已随文字指南删除而拆除。）
# D-R7-01 扩围：变体 24 覆盖 §25（S05 前端计量默认门转跑），
# emptyForm 默认改成 true 必须被 §25 抓红并点名——证明转跑本身
# 真实执行，不止子门自检（子门自检只证子门，§25 被拆线时本变体
# 即绿、直接暴露接线丢失）。
# R18-A5-01 扩围：变体 25 覆盖 §30（改密请求体对齐门），auth.md
# 的 updatePassword 例文改回 oldPassword 旧形必须被 §30 抓红并
# 点名 R18-A5-01。
# R18-A2-02 扩围：变体 26 覆盖 §31（迁移镜像 digest 钉选门），
# panel_install.sh 任一 docker run 镜像回退为字面 alpine 必须被
# §31 抓红并点名 R18-A2-02。
# R18-A2-06 扩围：变体 27 覆盖 §32（安装预检回归测试在场门），
# test-install-scripts-proxy.sh 内 panel_find_free_port 的词引
# 用全部删除后必须被 §32 抓红并点名 R18-A2-06。
# R18-A2-11 扩围：变体 28 覆盖 §33（v6 判别锚对账门），
# docker-compose-v6.yml 的 IPv6 子网改值后必须被 §33 抓红并点
# 名 R18-A2-11。
# R18-R2-A4-01/R18-R2-A2-02 扩围：变体 31 覆盖 §33+§34 双重漂移
# （R18-R2-A4-01/R18-R2-A2-02），docker-compose-v6.yml 子网与
# docker-build.yml 面板校验同时改坏后必须两门同报 R18-A2-11 与
# R18-A4-02，且 §35 的 note 行仍在（旧实现把 §34/§35 嵌进 §33
# 的 else，§33 一红即静默跳过两门；单点变异测不到）。
# A-NEW-01 扩围：变体 32 覆盖 §36（裸管道安装指导语门），
# check_docker 的手动安装提示回退为裸 curl|sh 后必须被 §36 抓
# 红并点名 A-NEW-01。变异只改管道目标（| sha256sum -c - && sh
# /tmp/... → | sh），落点断言防静默空转。
# A-R3-NEW-04 扩围：变体 33 覆盖 §31 大写 hex（迁移镜像常量 digest
# 全大写后 §31 仍须 PASS，与新鲜度脚本的归一化口径一致；正向变
# 体，不求 FAIL）。
# FIX-GATE-CALIB 改钉（R2-GATE-02）：上文 55/153、59/149 均为历史
# 标定记录（出处见各重标定提交），不再是变体 8 的写死锚点——变体
# 8 改为运行时从镜像内 ci-build.yml 机械读现行标记值（其后标记又
# 经 INT-5 重标定为 61/147），按实读值做 -1 变异并按实读值拼装
# 期望点名串，另加变异落点断言防静默空转；各变体变异后逐个还原
# 本变体文件（变体 7 的 monitoring.md 还原一并补齐，旧实现漏还原
# 曾污染变体 8 的判定环境）。
#
# 用法：check-doc-consistency-selftest.sh（无参数，作用于本仓库）。
# 退出码：0 = 基线 PASS 且变体均被抓；1 = 任一断言不成立。
set -u

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
MIR="$TMP/repo"
mkdir -p "$MIR"

# 整树镜像，但排除 .git 与 node_modules（后者以符号链接指回真实
# 树，避免 CI 里整包拷贝数百 MB 依赖）。镜像内另建空 git 索引并
# 全量 add：§14 的 check-secret-material 按 git 跟踪集（ls-files）
# 枚举扫描面，无 .git 时枚举失败、基线必红——索引须在挂
# node_modules 符号链接之前建好，使链接保持未跟踪、不入扫描集。
tar -C "$ROOT" --exclude='./.git' --exclude='./vite-frontend/node_modules' -cf - . | tar -C "$MIR" -xf -
git -C "$MIR" init -q
git -C "$MIR" add -A
if [ -d "$ROOT/vite-frontend/node_modules" ] && [ ! -e "$MIR/vite-frontend/node_modules" ]; then
  ln -s "$ROOT/vite-frontend/node_modules" "$MIR/vite-frontend/node_modules"
fi

run_gate() { bash "$MIR/scripts/check-doc-consistency.sh" > "$1" 2>&1; }

echo "== baseline: unmutated mirror must PASS =="
if run_gate "$TMP/base.log"; then
  echo "OK: baseline PASS"
else
  echo "FAIL: baseline did not pass"; sed 's/^/    /' "$TMP/base.log"; exit 1
fi

echo "== variant 1: skill package.json version drifts from SKILL.md must FAIL and name it (§3) =="
sed -i '0,/"version": "[^"]*"/s//"version": "9.9.9-selftest"/' "$MIR/skills/ovo-api/package.json"
if run_gate "$TMP/v1.log"; then
  echo "FAIL: variant 1 was not caught"; exit 1
fi
grep -q "技能包版本不一致" "$TMP/v1.log" && echo "OK: variant 1 caught and named" || {
  echo "FAIL: variant 1 caught but the drift was not named"; sed 's/^/    /' "$TMP/v1.log"; exit 1; }
cp "$ROOT/skills/ovo-api/package.json" "$MIR/skills/ovo-api/package.json"

echo "== variant 2: skill references a non-existent route must FAIL and name it (§2) =="
printf '\n示例：GET /api/v1/zzz-ghost-route\n' >> "$MIR/skills/ovo-api/SKILL.md"
if run_gate "$TMP/v2.log"; then
  echo "FAIL: variant 2 was not caught"; exit 1
fi
grep -q "zzz-ghost-route" "$TMP/v2.log" && echo "OK: variant 2 caught and named" || {
  echo "FAIL: variant 2 caught but the ghost route was not named"; sed 's/^/    /' "$TMP/v2.log"; exit 1; }
cp "$ROOT/skills/ovo-api/SKILL.md" "$MIR/skills/ovo-api/SKILL.md"

echo "== variant 8: ci-build.yml x-count marker drifts from go list reality must FAIL and name it (§10(b)) =="
if ! command -v go >/dev/null 2>&1; then
  echo "FAIL: variant 8 undecidable — go toolchain missing, §10(b) is PENDING in this environment (see header)"; exit 1
fi
# 变异目标与期望一律从镜像内现行标记机械导出、不写死计数
# （FIX-GATE-CALIB / R2-GATE-02：旧实现写死 59/149，INT-5 把标记
# 重标定为 61/147 后 sed 零匹配静默空转、期望串永不命中，自检在
# 任何环境下都无法 PASS）。变异落点另行断言，锚点漂移即点名红，
# 不许再静默空转。
CI_YML="$MIR/.github/workflows/ci-build.yml"
CUR_T=$(grep -oP '\[K11-COUNT:x-tested=\K[0-9]+' "$CI_YML" | head -n 1)
CUR_U=$(grep -oP '\[K11-COUNT:x-untested=\K[0-9]+' "$CI_YML" | head -n 1)
if [ -z "$CUR_T" ] || [ -z "$CUR_U" ]; then
  echo "FAIL: variant 8 cannot read the current x-count markers from the mirror ci-build.yml"; exit 1
fi
MUT_T=$((CUR_T - 1))
sed -i "s/\[K11-COUNT:x-tested=${CUR_T}\]/[K11-COUNT:x-tested=${MUT_T}]/" "$CI_YML"
grep -q "\[K11-COUNT:x-tested=${MUT_T}\]" "$CI_YML" || {
  echo "FAIL: variant 8 mutation did not land (marker anchor drifted)"; exit 1; }
if run_gate "$TMP/v8.log"; then
  echo "FAIL: variant 8 was not caught"; exit 1
fi
grep -q "声称 tested=${MUT_T} untested=${CUR_U} ≠ 实数 tested=${CUR_T} untested=${CUR_U}" "$TMP/v8.log" && echo "OK: variant 8 caught and named" || {
  echo "FAIL: variant 8 caught but the drift was not named"; sed 's/^/    /' "$TMP/v8.log"; exit 1; }
cp "$ROOT/.github/workflows/ci-build.yml" "$MIR/.github/workflows/ci-build.yml"

# FIX-R4-GATES 扩围：变体 22 覆盖 §24（F1-N2 测试在场）。变体
# 13–21 对应的 §5、§17、§22a–c、§23 已随文字指南删除而拆除。
echo "== variant 22: F1-N2 regression test deregistered must FAIL and name it (§24) =="
sed -i '/^test_report_compose_up_failure_branches$/d' "$MIR/test-install-scripts-proxy.sh"
grep -q "^test_report_compose_up_failure_branches$" "$MIR/test-install-scripts-proxy.sh" && {
  echo "FAIL: variant 22 mutation did not land (registration anchor drifted)"; exit 1; }
if run_gate "$TMP/v22.log"; then
  echo "FAIL: variant 22 was not caught"; exit 1
fi
grep -q "F1-N2 回归测试钉子" "$TMP/v22.log" && echo "OK: variant 22 caught and named" || {
  echo "FAIL: variant 22 caught but the drift was not named"; sed 's/^/    /' "$TMP/v22.log"; exit 1; }
cp "$ROOT/test-install-scripts-proxy.sh" "$MIR/test-install-scripts-proxy.sh"

echo "== variant 23: timeout-budgets premise failure (exit 2) must PENDING, not FAIL (§8, R5-D-01) =="
if OVO_TMP_MIN_KB=999999999 run_gate "$TMP/v23.log"; then
  grep -q "PENDING: 超时预算门前提失效" "$TMP/v23.log" && echo "OK: variant 23 PENDING, not FAIL" || {
    echo "FAIL: variant 23 passed but no §8 PENDING line:"; sed 's/^/    /' "$TMP/v23.log"; exit 1; }
else
  echo "FAIL: variant 23 failed the gate — premise failure must PENDING, not FAIL:"; sed 's/^/    /' "$TMP/v23.log"; exit 1
fi

echo "== variant 24: emptyForm ssSubscriptionUsers default flips to true must FAIL and name it (§25, D-R7-01) =="
python3 - "$MIR/vite-frontend/src/pages/inbound/presets.ts" <<'PYEOF'
import sys
p = sys.argv[1]
s = open(p).read()
start = s.index("export function emptyForm(")
end = s.index("\n}\n", start)
body = s[start:end]
assert "ssSubscriptionUsers: false," in body, "baseline shape changed"
body = body.replace("ssSubscriptionUsers: false,", "ssSubscriptionUsers: true,", 1)
open(p, "w").write(s[:start] + body + s[end:])
PYEOF
grep -q "ssSubscriptionUsers: true," "$MIR/vite-frontend/src/pages/inbound/presets.ts" || {
  echo "FAIL: variant 24 mutation did not land (emptyForm default anchor drifted)"; exit 1; }
if run_gate "$TMP/v24.log"; then
  echo "FAIL: variant 24 was not caught"; exit 1
fi
grep -q "S05 前端计量默认门" "$TMP/v24.log" && echo "OK: variant 24 caught and named" || {
  echo "FAIL: variant 24 caught but the drift was not named"; sed 's/^/    /' "$TMP/v24.log"; exit 1; }
cp "$ROOT/vite-frontend/src/pages/inbound/presets.ts" "$MIR/vite-frontend/src/pages/inbound/presets.ts"

echo "== variant 25: updatePassword doc example reverts to oldPassword must FAIL and name it (§30, R18-A5-01) =="
python3 - "$MIR/skills/ovo-api/references/auth.md" <<'PYEOF'
import sys
p = sys.argv[1]
s = open(p).read()
old = '''  "newUsername": "current-username",
  "currentPassword": "current-password",
  "newPassword": "new-password",
  "confirmPassword": "new-password"'''
new = '''  "oldPassword": "current-password",
  "newPassword": "new-password"'''
assert old in s, "baseline shape changed"
open(p, "w").write(s.replace(old, new, 1))
PYEOF
grep -q '"oldPassword"' "$MIR/skills/ovo-api/references/auth.md" || {
  echo "FAIL: variant 25 mutation did not land (updatePassword example anchor drifted)"; exit 1; }
if run_gate "$TMP/v25.log"; then
  echo "FAIL: variant 25 was not caught"; exit 1
fi
grep -q "R18-A5-01" "$TMP/v25.log" && echo "OK: variant 25 caught and named" || {
  echo "FAIL: variant 25 caught but the drift was not named"; sed 's/^/    /' "$TMP/v25.log"; exit 1; }
cp "$ROOT/skills/ovo-api/references/auth.md" "$MIR/skills/ovo-api/references/auth.md"

echo "== variant 26: migration image unpins back to bare alpine must FAIL and name it (§31, R18-A2-02) =="
sed -i '0,/"\$OVO_MIGRATE_ALPINE_IMAGE"/s//alpine/' "$MIR/panel_install.sh"
grep -q 'docker run.*alpine sh' "$MIR/panel_install.sh" || {
  echo "FAIL: variant 26 mutation did not land (alpine image anchor drifted)"; exit 1; }
if run_gate "$TMP/v26.log"; then
  echo "FAIL: variant 26 was not caught"; exit 1
fi
grep -q "R18-A2-02" "$TMP/v26.log" && echo "OK: variant 26 caught and named" || {
  echo "FAIL: variant 26 caught but the drift was not named"; sed 's/^/    /' "$TMP/v26.log"; exit 1; }
cp "$ROOT/panel_install.sh" "$MIR/panel_install.sh"

echo "== variant 27: preflight helper loses all test references must FAIL and name it (§32, R18-A2-06) =="
sed -i '/panel_find_free_port/d' "$MIR/test-install-scripts-proxy.sh"
! grep -Fwq panel_find_free_port "$MIR/test-install-scripts-proxy.sh" || {
  echo "FAIL: variant 27 mutation did not land (panel_find_free_port references remain)"; exit 1; }
if run_gate "$TMP/v27.log"; then
  echo "FAIL: variant 27 was not caught"; exit 1
fi
grep -q "R18-A2-06" "$TMP/v27.log" && echo "OK: variant 27 caught and named" || {
  echo "FAIL: variant 27 caught but the drift was not named"; sed 's/^/    /' "$TMP/v27.log"; exit 1; }
cp "$ROOT/test-install-scripts-proxy.sh" "$MIR/test-install-scripts-proxy.sh"

echo "== variant 28: v6 compose subnet drifts from the script anchor must FAIL and name it (§33, R18-A2-11) =="
sed -i 's/fd00:dead:beef::\/48/fd00:dead:beee::\/48/' "$MIR/docker-compose-v6.yml"
grep -q 'fd00:dead:beee::/48' "$MIR/docker-compose-v6.yml" || {
  echo "FAIL: variant 28 mutation did not land (v6 subnet anchor drifted)"; exit 1; }
if run_gate "$TMP/v28.log"; then
  echo "FAIL: variant 28 was not caught"; exit 1
fi
grep -q "R18-A2-11" "$TMP/v28.log" && echo "OK: variant 28 caught and named" || {
  echo "FAIL: variant 28 caught but the drift was not named"; sed 's/^/    /' "$TMP/v28.log"; exit 1; }
cp "$ROOT/docker-compose-v6.yml" "$MIR/docker-compose-v6.yml"

echo "== variant 29: Quick Install drops its sha256 check must FAIL and name it (§34, R18-A4-02) =="
python3 - "$MIR/.github/workflows/docker-build.yml" <<'PYEOF'
import sys
p = sys.argv[1]
s = open(p).read()
old = " && curl -L https://github.com/${{ github.repository }}/releases/download/${VERSION}/panel_install.sh.sha256 -o panel_install.sh.sha256 && sha256sum -c panel_install.sh.sha256"
assert old in s, "baseline shape changed"
open(p, "w").write(s.replace(old, "", 1))
PYEOF
[ "$(grep -c 'sha256sum -c panel_install.sh.sha256' "$MIR/.github/workflows/docker-build.yml")" = "1" ] || {
  echo "FAIL: variant 29 mutation did not land (exactly one panel check must remain)"; exit 1; }
if run_gate "$TMP/v29.log"; then
  echo "FAIL: variant 29 was not caught"; exit 1
fi
grep -q "R18-A4-02" "$TMP/v29.log" && echo "OK: variant 26 caught and named" || {
  echo "FAIL: variant 29 caught but the drift was not named"; sed 's/^/    /' "$TMP/v29.log"; exit 1; }
cp "$ROOT/.github/workflows/docker-build.yml" "$MIR/.github/workflows/docker-build.yml"

echo "== variant 30: proxy suite gains an unregistered test must FAIL and name it (§35, R18-A4-04) =="
python3 - "$MIR/test-install-scripts-proxy.sh" <<'PYEOF'
import sys
p = sys.argv[1]
s = open(p).read()
anchor = 'echo "install script tests passed"'
assert anchor in s, "baseline shape changed"
assert 'test_selftest_never_runs' not in s, "ghost test already present"
ghost = 'test_selftest_never_runs() (\n  :\n)\n\n'
open(p, "w").write(s.replace(anchor, ghost + anchor, 1))
PYEOF
grep -q 'test_selftest_never_runs' "$MIR/test-install-scripts-proxy.sh" || {
  echo "FAIL: variant 30 mutation did not land (ghost test anchor drifted)"; exit 1; }
if run_gate "$TMP/v30.log"; then
  echo "FAIL: variant 30 was not caught"; exit 1
fi
grep -q "R18-A4-04" "$TMP/v30.log" && grep -q "test_selftest_never_runs" "$TMP/v30.log" && echo "OK: variant 27 caught and named" || {
  echo "FAIL: variant 30 caught but the drift was not named"; sed 's/^/    /' "$TMP/v30.log"; exit 1; }
cp "$ROOT/test-install-scripts-proxy.sh" "$MIR/test-install-scripts-proxy.sh"

echo "== variant 31: v6 subnet AND Quick Install check drift together must FAIL and name both (§33+§34, R18-R2-A4-01/R18-R2-A2-02) =="
sed -i 's/fd00:dead:beef::\/48/fd00:dead:beee::\/48/' "$MIR/docker-compose-v6.yml"
grep -q 'fd00:dead:beee::/48' "$MIR/docker-compose-v6.yml" || {
  echo "FAIL: variant 31 mutation did not land (v6 subnet anchor drifted)"; exit 1; }
python3 - "$MIR/.github/workflows/docker-build.yml" <<'PYEOF'
import sys
p = sys.argv[1]
s = open(p).read()
old = " && curl -L https://github.com/${{ github.repository }}/releases/download/${VERSION}/panel_install.sh.sha256 -o panel_install.sh.sha256 && sha256sum -c panel_install.sh.sha256"
assert old in s, "baseline shape changed"
open(p, "w").write(s.replace(old, "", 1))
PYEOF
[ "$(grep -c 'sha256sum -c panel_install.sh.sha256' "$MIR/.github/workflows/docker-build.yml")" = "1" ] || {
  echo "FAIL: variant 31 mutation did not land (exactly one panel check must remain)"; exit 1; }
if run_gate "$TMP/v31.log"; then
  echo "FAIL: variant 31 was not caught"; exit 1
fi
grep -q "R18-A2-11" "$TMP/v31.log" && grep -q "R18-A4-02" "$TMP/v31.log" && echo "OK: variant 31 caught and named both" || {
  echo "FAIL: variant 31 caught but one drift was not named"; sed 's/^/    /' "$TMP/v31.log"; exit 1; }
grep -q "R18-A4-04" "$TMP/v31.log" || {
  echo "FAIL: variant 31: §35 did not run (R18-A4-04 note missing — §34/§35 still nested under §33?)"; sed 's/^/    /' "$TMP/v31.log"; exit 1; }
cp "$ROOT/docker-compose-v6.yml" "$MIR/docker-compose-v6.yml"
cp "$ROOT/.github/workflows/docker-build.yml" "$MIR/.github/workflows/docker-build.yml"

echo "== variant 32: check_docker manual-install hint reverts to bare curl|sh must FAIL and name it (§36, A-NEW-01) =="
sed -i 's/| sha256sum -c - && sh \/tmp\/get-docker.sh/| sh/' "$MIR/panel_install.sh"
grep -q 'get.docker.com -o /tmp/get-docker.sh && echo.*| sh' "$MIR/panel_install.sh" || {
  echo "FAIL: variant 32 mutation did not land (verified-install hint anchor drifted)"; exit 1; }
if run_gate "$TMP/v32.log"; then
  echo "FAIL: variant 32 was not caught"; exit 1
fi
grep -q "A-NEW-01" "$TMP/v32.log" && echo "OK: variant 32 caught and named" || {
  echo "FAIL: variant 32 caught but the drift was not named"; sed 's/^/    /' "$TMP/v32.log"; exit 1; }
cp "$ROOT/panel_install.sh" "$MIR/panel_install.sh"

echo "== variant 33: uppercase hex migrate-image digest must still PASS (§31, A-R3-NEW-04, positive variant) =="
sed -i -E 's/^(OVO_MIGRATE_ALPINE_IMAGE="[^"]*@sha256:)([0-9a-f]{64})(")/\1\U\2\E\3/' "$MIR/panel_install.sh"
grep -q '^OVO_MIGRATE_ALPINE_IMAGE="[^"]*@sha256:[0-9A-F]\{64\}"' "$MIR/panel_install.sh" || {
  echo "FAIL: variant 33 mutation did not land (uppercase digest anchor drifted)"; exit 1; }
if run_gate "$TMP/v33.log"; then
  echo "OK: variant 33 passed (uppercase migrate digest accepted)"
else
  echo "FAIL: variant 33 was rejected (uppercase migrate digest must be accepted, A-R3-NEW-04)"; sed 's/^/    /' "$TMP/v33.log"; exit 1; fi
cp "$ROOT/panel_install.sh" "$MIR/panel_install.sh"

echo "SELFTEST PASS"
