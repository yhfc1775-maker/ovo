#!/usr/bin/env bash
# deploy-docs-gate-selftest.sh — scripts/deploy-docs-gate.sh 的夹具
# 自测（A-39-01；CI 的 gate-selftests job 跑本自检）。在临时 git
# 仓库里搭五种触发情形的提交历史，断言 deploy=true/false；另覆
# 盖基线不可得时的保守部署与 GITHUB_OUTPUT 接线。只读 git 历史
# 与环境变量覆盖，不触网络（gh 一律被 DEPLOY_DOCS_GATE_PREV_SHA
# 或 DEPLOY_DOCS_GATE_API_FAIL 绕过）、不写仓库外任何文件。
set -u
export LC_ALL=C
ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
GATE="$ROOT/scripts/deploy-docs-gate.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
PASS=0
FAIL=0

# expect_deploy <期望 true|false> <用例名> <事件> <触发流> <分支> <head>
# 环境覆盖经全局数组 GATE_ENV（形如 VAR=值）传入，env 只作用于
# 被测子进程，不污染本 shell；每个用例前重新赋值。
GATE_ENV=()
expect_deploy() {
  local expected="$1" label="$2" event="$3" trigger="$4" branch="$5" head="$6"
  local out deploy rc
  out=$(cd "$FIXTURE" && env "${GATE_ENV[@]}" bash "$GATE" "$event" "$trigger" "$branch" "$head" 2>&1)
  rc=$?
  deploy=$(printf '%s\n' "$out" | grep -E '^deploy=(true|false)$' | tail -n 1)
  if [[ "$rc" -eq 0 && "$deploy" == "deploy=$expected" ]]; then
    PASS=$((PASS + 1))
    echo "OK: $label -> $deploy"
  else
    FAIL=$((FAIL + 1))
    echo "FAIL: $label: want deploy=$expected, got rc=$rc deploy=${deploy:-（无）}"
    printf '%s\n' "$out" | sed 's/^/    /'
  fi
}

# 夹具历史：c1 非文档 → c2 文档（doc/）→ c3 非文档；c4 仅前端。
FIXTURE="$TMP/repo"
mkdir -p "$FIXTURE"
git -C "$FIXTURE" init -q -b main
git -C "$FIXTURE" config user.email "selftest@example.com"
git -C "$FIXTURE" config user.name "Selftest"
mkdir -p "$FIXTURE/go-backend" "$FIXTURE/doc" "$FIXTURE/vite-frontend/src" "$FIXTURE/.github/workflows"
echo x > "$FIXTURE/go-backend/a.go"
git -C "$FIXTURE" add -A && git -C "$FIXTURE" commit -qm "c1 non-docs"
C1="$(git -C "$FIXTURE" rev-parse HEAD)"
echo d > "$FIXTURE/doc/a.md"
git -C "$FIXTURE" add -A && git -C "$FIXTURE" commit -qm "c2 docs"
C2="$(git -C "$FIXTURE" rev-parse HEAD)"
echo y > "$FIXTURE/go-backend/b.go"
git -C "$FIXTURE" add -A && git -C "$FIXTURE" commit -qm "c3 non-docs"
C3="$(git -C "$FIXTURE" rev-parse HEAD)"
echo f > "$FIXTURE/vite-frontend/src/demo.ts"
git -C "$FIXTURE" add -A && git -C "$FIXTURE" commit -qm "c4 frontend"
C4="$(git -C "$FIXTURE" rev-parse HEAD)"

CI="workflow_run" TRIGGER_CI="CI Build Check"

# 1) 多提交直推（A-39-01 主缺口）：tip c3 未碰文档，c2 碰了，
# 基线 c1 → 区间含文档改动，必须部署；旧 tip 单提交 diff 会漏。
GATE_ENV=("DEPLOY_DOCS_GATE_PREV_SHA=$C1")
expect_deploy true "多提交直推（文档改动在非 tip 提交）" "$CI" "$TRIGGER_CI" "main" "$C3"
# 2) 区间内无文档改动 → 不部署。
GATE_ENV=("DEPLOY_DOCS_GATE_PREV_SHA=$C2")
expect_deploy false "区间内无文档改动" "$CI" "$TRIGGER_CI" "main" "$C3"
# 3) 区间内仅前端改动 → 部署（demo 随前端重建）。
GATE_ENV=("DEPLOY_DOCS_GATE_PREV_SHA=$C3")
expect_deploy true "区间内仅前端改动" "$CI" "$TRIGGER_CI" "main" "$C4"
# 4) 基线等于 head（该提交已部署过）→ 不部署。
GATE_ENV=("DEPLOY_DOCS_GATE_PREV_SHA=$C3")
expect_deploy false "基线等于 head（已部署过）" "$CI" "$TRIGGER_CI" "main" "$C3"
# 5) 合并提交：边支文档提交合入 main，基线为合入前 → 部署。
git -C "$FIXTURE" checkout -qb side "$C1"
mkdir -p "$FIXTURE/doc"
echo s > "$FIXTURE/doc/side.md"
git -C "$FIXTURE" add -A && git -C "$FIXTURE" commit -qm "side docs"
git -C "$FIXTURE" checkout -q main
git -C "$FIXTURE" merge -q --no-ff side -m "merge side"
MERGE="$(git -C "$FIXTURE" rev-parse HEAD)"
GATE_ENV=("DEPLOY_DOCS_GATE_PREV_SHA=$C1")
expect_deploy true "合并提交（含文档改动）" "$CI" "$TRIGGER_CI" "main" "$MERGE"
# 6) PR 分支：区间含文档改动也不部署。
GATE_ENV=("DEPLOY_DOCS_GATE_PREV_SHA=$C1")
expect_deploy false "PR 分支" "$CI" "$TRIGGER_CI" "feature/x" "$C3"
# 7) 发版触发（Build and Push Images 成功）：无条件部署。
GATE_ENV=("DEPLOY_DOCS_GATE_PREV_SHA=$C1")
expect_deploy true "发版触发" "$CI" "Build and Push Images" "main" "$C3"
# 8) 手动触发：无条件部署。
GATE_ENV=()
expect_deploy true "手动触发" "workflow_dispatch" "" "" "$C3"
# 9) 无上次成功部署（空基线）→ 保守部署，不漏。
GATE_ENV=("DEPLOY_DOCS_GATE_PREV_SHA=")
expect_deploy true "无上次成功部署（保守部署）" "$CI" "$TRIGGER_CI" "main" "$C3"
# 10) API 不可用 → 保守部署，不漏。
GATE_ENV=("DEPLOY_DOCS_GATE_API_FAIL=1")
expect_deploy true "API 不可用（保守部署）" "$CI" "$TRIGGER_CI" "main" "$C3"
# 11) 基线不在本地历史 → 保守部署，不漏。
GATE_ENV=("DEPLOY_DOCS_GATE_PREV_SHA=1111111111111111111111111111111111111111")
expect_deploy true "基线不在本地历史（保守部署）" "$CI" "$TRIGGER_CI" "main" "$C3"
# 12) head 不在本地历史 → 保守部署，不漏。
GATE_ENV=("DEPLOY_DOCS_GATE_PREV_SHA=$C1")
expect_deploy true "head 不在本地历史（保守部署）" "$CI" "$TRIGGER_CI" "main" "2222222222222222222222222222222222222222"
# 13) workflow 文件自身改动在区间内 → 部署。
echo "# x" >> "$FIXTURE/.github/workflows/deploy-docs.yml"
git -C "$FIXTURE" add -A && git -C "$FIXTURE" commit -qm "c5 workflow"
C5="$(git -C "$FIXTURE" rev-parse HEAD)"
GATE_ENV=("DEPLOY_DOCS_GATE_PREV_SHA=$C4")
expect_deploy true "区间内 workflow 文件改动" "$CI" "$TRIGGER_CI" "main" "$C5"
# 14) GITHUB_OUTPUT 接线：decide 须把 deploy= 写进该文件。
OUT_FILE="$TMP/github-output"
GATE_ENV=("DEPLOY_DOCS_GATE_PREV_SHA=$C1" "GITHUB_OUTPUT=$OUT_FILE")
out=$(cd "$FIXTURE" && env "${GATE_ENV[@]}" bash "$GATE" "$CI" "$TRIGGER_CI" "main" "$C3" 2>&1)
if [[ "$(cat "$OUT_FILE" 2>/dev/null)" == "deploy=true" ]]; then
  PASS=$((PASS + 1)); echo "OK: GITHUB_OUTPUT 接线 -> deploy=true"
else
  FAIL=$((FAIL + 1)); echo "FAIL: GITHUB_OUTPUT 接线：want deploy=true, got $(cat "$OUT_FILE" 2>/dev/null || echo '（无文件）')"
fi

echo "deploy-docs-gate-selftest: $PASS passed, $FAIL failed"
if [[ "$FAIL" -gt 0 ]]; then
  echo "RESULT: FAIL"
  exit 1
fi
echo "RESULT: PASS"
