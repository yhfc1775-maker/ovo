#!/usr/bin/env bash
# deploy-docs-gate.sh — deploy-docs 的 decide 逻辑（A-39-01，自
# .github/workflows/deploy-docs.yml 的 gate job decide 步骤抽出；
# 见 A-39-02 的抽取要求）。
#
# 背景（A-39-01）：旧门控只比 head_sha 与其第一父提交（git diff
# SHA^1 SHA），一次直推含多个提交时，文档改动落在非 tip 提交即
# 判 deploy=false 漏部署（本仓惯例是直接推 main）。现改为与上一
# 次成功部署的提交比对（选项 a，保留“只在文档变了才部署”的意图）：
# 取上一次 deploy-docs 成功运行的 head sha 为基线，diff 该区间；
# 取不到基线（首跑 / API 不可用 / 基线不在本地历史 / head 自身
# 不在本地历史）时保守部署，不漏。选项 b（main 上 CI 变绿即部署）
# 未取：Pages 构建成本虽低，但会丢掉“无文档变动不重建 demo”的
# 节流意图，且每次 CI 绿都重建会放大 Pages 部署竞态。
#
# 用法（workflow 内）：
#   bash scripts/deploy-docs-gate.sh <事件名> <触发工作流名> <分支> <head sha>
# 环境：GITHUB_REPOSITORY（查上一次成功部署用）、GH_TOKEN 或
# GITHUB_TOKEN（同上，gh 读取）。自测/运维覆盖：
#   DEPLOY_DOCS_GATE_PREV_SHA：设置后跳过 API——非空＝上次成功
#     部署的 head sha；空串＝无上次成功部署（保守部署）。
#   DEPLOY_DOCS_GATE_API_FAIL=1：模拟 API 不可用（保守部署）。
# 出口：stdout 末行 `deploy=true|false`（另有人类可读原因行）；
# 若 GITHUB_OUTPUT 在位，同时追加 `deploy=<bool>` 供 workflow
# 读取。返回码恒 0——decide 本身永不炸掉 workflow；取不到依据时
# 保守部署。
# 判定表（与自测 scripts/deploy-docs-gate-selftest.sh 一一对应）：
#   workflow_dispatch → true；"Build and Push Images" 成功触发 → true；
#   CI Build Check 且分支非 main → false；CI Build Check 且 main：
#   区间内含 doc/、vite-frontend/ 或本 workflow 文件改动 → true，
#   否则 false；基线不可得 → true；基线等于 head（已部署过）→ false。
set -u

decide() {
  # $1=true|false $2=原因行。
  echo "$2"
  echo "deploy=$1"
  if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
    echo "deploy=$1" >> "$GITHUB_OUTPUT"
  fi
}

event_name="${1:-}"
trigger_name="${2:-}"
head_branch="${3:-}"
head_sha="${4:-}"

if [[ "$event_name" == "workflow_dispatch" ]]; then
  decide true "manual dispatch: deploying"
  exit 0
fi
if [[ "$trigger_name" == "Build and Push Images" ]]; then
  decide true "release build succeeded: deploying to realign demo version"
  exit 0
fi
# CI Build Check：只有 main 分支的运行才能部署，PR 运行永不部署。
if [[ "$head_branch" != "main" ]]; then
  decide false "CI run was not on main (branch: ${head_branch:-未知}): skipping"
  exit 0
fi

# A-39-01：基线＝上一次 deploy-docs 成功运行的 head sha（不是
# head 的第一父提交）。当前运行本身尚未成功，不会成为自己的基
# 线；重跑一次已成功部署的运行则基线等于 head，diff 为空而跳过，
# 正是“已部署过”的正确结论。
prev_sha=""
if [[ -v DEPLOY_DOCS_GATE_PREV_SHA ]]; then
  prev_sha="$DEPLOY_DOCS_GATE_PREV_SHA"
elif [[ "${DEPLOY_DOCS_GATE_API_FAIL:-}" != "1" ]] \
  && command -v gh >/dev/null 2>&1 \
  && [[ -n "${GITHUB_REPOSITORY:-}" ]]; then
  # runs 按时间倒序返回，取结论为 success 的第一条即最近一次成功部署。
  prev_sha=$(gh api "repos/${GITHUB_REPOSITORY}/actions/workflows/deploy-docs.yml/runs?per_page=10" \
    --jq '.workflow_runs | map(select(.conclusion == "success")) | .[0].head_sha // empty' 2>/dev/null || true)
fi
if [[ -z "$prev_sha" ]]; then
  decide true "no previous successful deploy-docs run found (or lookup failed): deploying conservatively"
  exit 0
fi
if ! git cat-file -e "$prev_sha^{commit}" 2>/dev/null; then
  decide true "previous deploy base $prev_sha not present in checkout: deploying conservatively"
  exit 0
fi
if ! git cat-file -e "$head_sha^{commit}" 2>/dev/null; then
  decide true "head $head_sha not present in checkout: deploying conservatively"
  exit 0
fi
if [[ "$prev_sha" == "$head_sha" ]]; then
  decide false "head $head_sha was already deployed (last successful deploy): skipping"
  exit 0
fi
changed="$(git diff --name-only "$prev_sha" "$head_sha" 2>/dev/null || true)"
if printf '%s\n' "$changed" | grep -qE '^(doc/|vite-frontend/|\.github/workflows/deploy-docs\.yml)'; then
  decide true "CI green on main and docs/demo paths changed since last deploy ($prev_sha): deploying"
else
  decide false "CI green on main but no docs/demo paths changed since last deploy ($prev_sha): skipping"
fi
exit 0
