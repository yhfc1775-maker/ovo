#!/usr/bin/env bash
# cleanup-managed-swap-selftest.sh — install.sh / panel_install.sh 的
# cleanup_managed_swap 夹具自测（A-1 / A-39-03；CI 的 gate-selftests
# job 跑本自检）。以 test-install-scripts-proxy.sh 同款
# 「截断到 main 之前 + source」方式加载两脚本，用临时目录伪造
# swapfile / fstab / meminfo / /proc/swaps / 归属标记与 swapoff 桩，
# 不触真实 swap、不改系统文件、不需 root。两脚本的清理函数体逐字
# 相同（自检内另做 diff 断言），行为用例在 install.sh 副本上全量
# 跑、panel_install.sh 副本上抽查三例。
set -u
export LC_ALL=C
ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
PASS=0
FAIL=0
CASE_LABEL=""

assert() {
  # assert <标签> <bash -c 片段>：片段以 (( )) / [[ ]] / 命令写断言。
  local label="$1" snippet="$2"
  if ( eval "$snippet" ) 2>/dev/null; then
    PASS=$((PASS + 1))
    echo "OK: $CASE_LABEL: $label"
  else
    FAIL=$((FAIL + 1))
    echo "FAIL: $CASE_LABEL: $label"
  fi
}

# load_script_without_main <脚本>：与 test-install-scripts-proxy.sh
# 同款截断加载（删掉「# 执行主函数」起的尾部再 source）。
load_script_without_main() {
  # 注意：local 的多重赋值在同一条语句里先展开全部右值再赋值，
  # $(basename "$script_path") 会读到尚未赋值的本地变量（set -u
  # 下报错）；分两条写。
  local script_path="$1"
  local temp_file="$TMP/nomain-$(basename "$script_path")"
  sed '/^# 执行主函数$/,$d' "$script_path" > "$temp_file"
  # shellcheck disable=SC1090
  source "$temp_file"
  set +e
}

# swap_case_setup <目录> <swaps 已用 KiB（空＝未启用）> <MemAvailable KiB（空＝缺失）>
#   <标记模式 owned|other|broken|none> <fstab 模式 managed|none|noncanonical>
# 建好夹具并把 OVO_* 指过去；调用方另行决定是否放陈旧备份与容器标记。
swap_case_setup() {
  local dir="$1" used_kib="$2" memavail_kib="$3" sidecar_mode="$4" fstab_mode="$5"
  mkdir -p "$dir/bin" "$dir/etc"
  cat > "$dir/bin/swapoff" <<'EOF'
#!/bin/sh
echo "$@" >> "$SWAPOFF_LOG"
exit "${SWAPOFF_RC:-0}"
EOF
  chmod +x "$dir/bin/swapoff"
  export SWAPOFF_LOG="$dir/swapoff.log"
  export SWAPOFF_RC=0
  export OVO_SWAP_FILE="$dir/swapfile"
  export OVO_FSTAB_FILE="$dir/fstab"
  export OVO_MEMINFO_FILE="$dir/meminfo"
  export OVO_PROC_SWAPS_FILE="$dir/swaps"
  export OVO_CONTAINER_MARKER_FILE="$dir/no-such-marker"
  export OVO_CGROUP_FILE="$dir/cgroup"
  export PATH="$dir/bin:$PATH"
  printf 'MemTotal:        409600 kB\n' > "$dir/meminfo"
  if [[ -n "$memavail_kib" ]]; then
    printf 'MemAvailable:   %s kB\n' "$memavail_kib" >> "$dir/meminfo"
  fi
  printf 'SwapTotal:      1048576 kB\n' >> "$dir/meminfo"
  printf 'Filename\t\t\tType\t\tSize\tUsed\tPriority\n' > "$dir/swaps"
  if [[ -n "$used_kib" ]]; then
    printf '%s file 1048576 %s 0\n' "$OVO_SWAP_FILE" "$used_kib" >> "$dir/swaps"
  fi
  printf '0::/\n' > "$dir/cgroup"
  truncate -s 1073741824 "$dir/swapfile"
  printf '# test fstab\nUUID=xxx / ext4 defaults 0 1\n' > "$dir/fstab"
  case "$fstab_mode" in
    managed) printf '%s none swap sw 0 0\n' "$OVO_SWAP_FILE" >> "$dir/fstab" ;;
    noncanonical) printf '%s none swap defaults 0 0\n' "$OVO_SWAP_FILE" >> "$dir/fstab" ;;
  esac
  chmod 640 "$dir/fstab"
  case "$sidecar_mode" in
    owned) printf '{"installName":"ovo_agent","swapFile":"%s","sizeGB":1,"createdAt":"2026-12-02T00:00:00Z"}\n' "$OVO_SWAP_FILE" > "$dir/managed-swap.json" ;;
    other) printf '{"installName":"other","swapFile":"/swapfile-other","sizeGB":1,"createdAt":"2026-12-02T00:00:00Z"}\n' > "$dir/managed-swap.json" ;;
    broken) printf 'not json{\n' > "$dir/managed-swap.json" ;;
  esac
  export CASE_SIDECAR="$dir/managed-swap.json"
  export CASE_DIR="$dir"
}

# ---- install.sh 副本：全量用例 ----
load_script_without_main "$ROOT/install.sh"
if ! command -v cleanup_managed_swap >/dev/null 2>&1; then
  echo "FAIL: install.sh 加载后无 cleanup_managed_swap"
  exit 1
fi

CASE_LABEL="install: 归属托管 swap 在用且安全"
D="$TMP/i1"; swap_case_setup "$D" 102400 307200 owned managed
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out.log" 2>&1; RC=$?
assert "返回 0" '[[ "$RC" -eq 0 ]]'
assert "MANAGED_SWAP_REMOVED=1" '[[ "$MANAGED_SWAP_REMOVED" == "1" ]]'
assert "swapoff 被调一次且参数为 swapfile" '[[ "$(cat "$SWAPOFF_LOG" 2>/dev/null)" == "$OVO_SWAP_FILE" ]]'
assert "swapfile 已删" '[[ ! -e "$OVO_SWAP_FILE" ]]'
assert "fstab 规范行已删" '! managed_swap_fstab_line_present'
assert "fstab 其余行逐字保留" 'grep -qx "UUID=xxx / ext4 defaults 0 1" "$OVO_FSTAB_FILE" && grep -qx "# test fstab" "$OVO_FSTAB_FILE"'
assert "fstab 权限保持 640" '[[ "$(stat -c %a "$OVO_FSTAB_FILE")" == "640" ]]'
assert "归属标记已删" '[[ ! -e "$CASE_SIDECAR" ]]'

CASE_LABEL="install: 无归属标记"
D="$TMP/i2"; swap_case_setup "$D" 102400 307200 none managed
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out.log" 2>&1; RC=$?
assert "返回 0（保留不阻塞卸载）" '[[ "$RC" -eq 0 ]]'
assert "MANAGED_SWAP_RETAINED 非空" '[[ -n "$MANAGED_SWAP_RETAINED" ]]'
assert "swapfile 保留" '[[ -e "$OVO_SWAP_FILE" ]]'
assert "fstab 行保留" 'managed_swap_fstab_line_present'
assert "swapoff 未被调用" '[[ ! -s "$SWAPOFF_LOG" ]]'
assert "输出含人工清理命令" 'grep -q "人工清理" "$D/out.log"'

CASE_LABEL="install: 标记指向他方文件"
D="$TMP/i3"; swap_case_setup "$D" 102400 307200 other managed
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out.log" 2>&1; RC=$?
assert "返回 0（保留）" '[[ "$RC" -eq 0 ]]'
assert "保留原因含他方" '[[ "$MANAGED_SWAP_RETAINED" == *他方* ]]'
assert "swapfile 与 fstab 行保留" '[[ -e "$OVO_SWAP_FILE" ]] && managed_swap_fstab_line_present'

CASE_LABEL="install: 标记损坏"
D="$TMP/i4"; swap_case_setup "$D" 102400 307200 broken managed
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out.log" 2>&1; RC=$?
assert "返回 0（保留）" '[[ "$RC" -eq 0 ]]'
assert "保留原因含无法解析" '[[ "$MANAGED_SWAP_RETAINED" == *无法解析* ]]'
assert "swapfile 与 fstab 行保留" '[[ -e "$OVO_SWAP_FILE" ]] && managed_swap_fstab_line_present'

CASE_LABEL="install: 无托管 fstab 行"
D="$TMP/i5"; swap_case_setup "$D" 102400 307200 owned none
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out.log" 2>&1; RC=$?
assert "返回 0（保留）" '[[ "$RC" -eq 0 ]]'
assert "保留原因含无托管 fstab 行" '[[ "$MANAGED_SWAP_RETAINED" == *无托管* ]]'
assert "swapfile 保留" '[[ -e "$OVO_SWAP_FILE" ]]'

CASE_LABEL="install: 非规范 fstab 行"
D="$TMP/i6"; swap_case_setup "$D" 102400 307200 owned noncanonical
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out.log" 2>&1; RC=$?
assert "返回 0（保留：defaults 行不算托管）" '[[ "$RC" -eq 0 ]]'
assert "保留原因含无托管 fstab 行" '[[ "$MANAGED_SWAP_RETAINED" == *无托管* ]]'
assert "swapfile 保留" '[[ -e "$OVO_SWAP_FILE" ]]'

CASE_LABEL="install: swapoff 不安全（已用 > 可用）"
D="$TMP/i7"; swap_case_setup "$D" 400000 307200 owned managed
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out.log" 2>&1; RC=$?
assert "返回 0（保留）" '[[ "$RC" -eq 0 ]]'
assert "保留原因含不安全" '[[ "$MANAGED_SWAP_RETAINED" == *不安全* ]]'
assert "swapfile 与 fstab 行保留" '[[ -e "$OVO_SWAP_FILE" ]] && managed_swap_fstab_line_present'
assert "swapoff 未被调用" '[[ ! -s "$SWAPOFF_LOG" ]]'

CASE_LABEL="install: MemAvailable 缺失"
D="$TMP/i8"; swap_case_setup "$D" 102400 "" owned managed
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out.log" 2>&1; RC=$?
assert "返回 0（保留）" '[[ "$RC" -eq 0 ]]'
assert "保留原因含可用内存" '[[ "$MANAGED_SWAP_RETAINED" == *可用内存* ]]'
assert "swapfile 与 fstab 行保留" '[[ -e "$OVO_SWAP_FILE" ]] && managed_swap_fstab_line_present'

CASE_LABEL="install: 无托管 swap（空转）"
D="$TMP/i9"; swap_case_setup "$D" "" 307200 none none
rm -f "$D/swapfile"
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out.log" 2>&1; RC=$?
assert "返回 0" '[[ "$RC" -eq 0 ]]'
assert "既未删也未保留" '[[ -z "$MANAGED_SWAP_REMOVED" && -z "$MANAGED_SWAP_RETAINED" ]]'
assert "swapoff 未被调用" '[[ ! -s "$SWAPOFF_LOG" ]]'

CASE_LABEL="install: 容器形态"
D="$TMP/i10"; swap_case_setup "$D" 102400 307200 owned managed
touch "$D/no-such-marker"
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out.log" 2>&1; RC=$?
assert "返回 0（跳过）" '[[ "$RC" -eq 0 ]]'
assert "保留原因含容器形态" '[[ "$MANAGED_SWAP_RETAINED" == *容器* ]]'
assert "swapfile 与 fstab 行保留" '[[ -e "$OVO_SWAP_FILE" ]] && managed_swap_fstab_line_present'

CASE_LABEL="install: swapoff 失败"
D="$TMP/i11"; swap_case_setup "$D" 102400 307200 owned managed
export SWAPOFF_RC=1
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out.log" 2>&1; RC=$?
assert "返回 1" '[[ "$RC" -eq 1 ]]'
assert "fstab 行仍保留（P2-4：先 swapoff，后删行）" 'managed_swap_fstab_line_present'
assert "文件保留（失败即停）" '[[ -e "$OVO_SWAP_FILE" ]]'
assert "标记保留" '[[ -e "$CASE_SIDECAR" ]]'
assert "输出点名重试" 'grep -q "重试卸载" "$D/out.log"'

CASE_LABEL="install: swapoff 第一次失败、第二次成功（P2-4）"
D="$TMP/i11b"; swap_case_setup "$D" 102400 307200 owned managed
export SWAPOFF_FAIL_ONCE_DONE="$D/swapoff-failed-once"
cat > "$D/bin/swapoff" <<'EOF'
#!/bin/sh
echo "$@" >> "$SWAPOFF_LOG"
if [ ! -e "$SWAPOFF_FAIL_ONCE_DONE" ]; then touch "$SWAPOFF_FAIL_ONCE_DONE"; exit 1; fi
exit 0
EOF
chmod +x "$D/bin/swapoff"
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out1.log" 2>&1; RC=$?
assert "第一次返回 1" '[[ "$RC" -eq 1 ]]'
assert "第一次失败后 fstab 行仍在" 'managed_swap_fstab_line_present'
assert "第一次失败后文件与标记保留" '[[ -e "$OVO_SWAP_FILE" ]] && [[ -e "$CASE_SIDECAR" ]]'
assert "第一次失败后 swapoff 只调一次" '[[ "$(wc -l < "$SWAPOFF_LOG")" -eq 1 ]]'
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out2.log" 2>&1; RC=$?
assert "第二次返回 0" '[[ "$RC" -eq 0 ]]'
assert "第二次 MANAGED_SWAP_REMOVED=1" '[[ "$MANAGED_SWAP_REMOVED" == "1" ]]'
assert "两次跑完 swapoff 共调两次" '[[ "$(wc -l < "$SWAPOFF_LOG")" -eq 2 ]]'
assert "两次跑完 swapfile 已删" '[[ ! -e "$OVO_SWAP_FILE" ]]'
assert "两次跑完 fstab 行已删" '! managed_swap_fstab_line_present'
assert "两次跑完归属标记已删" '[[ ! -e "$CASE_SIDECAR" ]]'

CASE_LABEL="install: 陈旧备份一并清理"
D="$TMP/i12"; swap_case_setup "$D" 102400 307200 owned managed
touch "$D/swapfile.ovo-bak"
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out.log" 2>&1; RC=$?
assert "返回 0" '[[ "$RC" -eq 0 ]]'
assert "备份已删" '[[ ! -e "$D/swapfile.ovo-bak" ]]'
assert "swapfile 已删" '[[ ! -e "$OVO_SWAP_FILE" ]]'

CASE_LABEL="install: 未启用托管 swap（只删文件，不 swapoff）"
D="$TMP/i13"; swap_case_setup "$D" "" 307200 owned managed
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out.log" 2>&1; RC=$?
assert "返回 0" '[[ "$RC" -eq 0 ]]'
assert "MANAGED_SWAP_REMOVED=1" '[[ "$MANAGED_SWAP_REMOVED" == "1" ]]'
assert "swapoff 未被调用" '[[ ! -s "$SWAPOFF_LOG" ]]'
assert "swapfile 已删" '[[ ! -e "$OVO_SWAP_FILE" ]]'

CASE_LABEL="install: 归属判定（owned_present）"
D="$TMP/i14"; swap_case_setup "$D" 102400 307200 owned managed
assert "多标记按序认领（缺失在前也认）" 'managed_swap_owned_present "$D/nope.json" "$CASE_SIDECAR"'
assert "清理后不再认领" 'cleanup_managed_swap "$CASE_SIDECAR" >/dev/null 2>&1; ! managed_swap_owned_present "$CASE_SIDECAR"'
D="$TMP/i15"; swap_case_setup "$D" 102400 307200 none managed
assert "无标记不认领" '! managed_swap_owned_present "$CASE_SIDECAR"'

# ---- 两脚本清理函数体逐字一致 ----
CASE_LABEL="install/panel: 清理函数体一致"
sed -n "/^# A-1 \/ A-39-03：托管 Swap 清理/,/^# ---- 内置 GitHub/p" "$ROOT/install.sh" | head -n -1 > "$TMP/block-install.txt"
sed -n "/^# A-1 \/ A-39-03：托管 Swap 清理/,/^route_mode/p" "$ROOT/panel_install.sh" | head -n -1 > "$TMP/block-panel.txt"
assert "两脚本 cleanup 相关函数体逐字相同" 'cmp -s "$TMP/block-install.txt" "$TMP/block-panel.txt"'

# ---- panel_install.sh 副本：抽查三例（同函数体） ----
load_script_without_main "$ROOT/panel_install.sh"
if ! command -v cleanup_managed_swap >/dev/null 2>&1; then
  echo "FAIL: panel_install.sh 加载后无 cleanup_managed_swap"
  exit 1
fi
CASE_LABEL="panel: 归属托管 swap 在用且安全"
D="$TMP/p1"; swap_case_setup "$D" 102400 307200 owned managed
printf '{"installName":"ovo-panel","swapFile":"%s","sizeGB":1,"createdAt":"2026-12-02T00:00:00Z"}\n' "$OVO_SWAP_FILE" > "$D/panel-managed-swap.json"
cleanup_managed_swap "$D/panel-managed-swap.json" > "$D/out.log" 2>&1; RC=$?
assert "返回 0" '[[ "$RC" -eq 0 ]]'
assert "MANAGED_SWAP_REMOVED=1" '[[ "$MANAGED_SWAP_REMOVED" == "1" ]]'
assert "swapoff 被调一次" '[[ "$(cat "$SWAPOFF_LOG" 2>/dev/null)" == "$OVO_SWAP_FILE" ]]'
assert "swapfile 与 fstab 行与标记已删" '[[ ! -e "$OVO_SWAP_FILE" ]] && ! managed_swap_fstab_line_present && [[ ! -e "$D/panel-managed-swap.json" ]]'

CASE_LABEL="panel: 无归属标记（历史已建 swap）"
D="$TMP/p2"; swap_case_setup "$D" 102400 307200 none managed
cleanup_managed_swap "$D/panel-managed-swap.json" > "$D/out.log" 2>&1; RC=$?
assert "返回 0（保留）" '[[ "$RC" -eq 0 ]]'
assert "保留且输出含人工清理命令" '[[ -n "$MANAGED_SWAP_RETAINED" ]] && grep -q "人工清理" "$D/out.log"'
assert "swapfile 与 fstab 行保留" '[[ -e "$OVO_SWAP_FILE" ]] && managed_swap_fstab_line_present'

CASE_LABEL="panel: swapoff 不安全"
D="$TMP/p3"; swap_case_setup "$D" 400000 307200 owned managed
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out.log" 2>&1; RC=$?
assert "返回 0（保留）" '[[ "$RC" -eq 0 ]]'
assert "保留原因含不安全" '[[ "$MANAGED_SWAP_RETAINED" == *不安全* ]]'

CASE_LABEL="panel: swapoff 第一次失败、第二次成功（P2-4）"
D="$TMP/p4"; swap_case_setup "$D" 102400 307200 owned managed
export SWAPOFF_FAIL_ONCE_DONE="$D/swapoff-failed-once"
cat > "$D/bin/swapoff" <<'EOF'
#!/bin/sh
echo "$@" >> "$SWAPOFF_LOG"
if [ ! -e "$SWAPOFF_FAIL_ONCE_DONE" ]; then touch "$SWAPOFF_FAIL_ONCE_DONE"; exit 1; fi
exit 0
EOF
chmod +x "$D/bin/swapoff"
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out1.log" 2>&1; RC=$?
assert "第一次返回 1" '[[ "$RC" -eq 1 ]]'
assert "第一次失败后 fstab 行仍在" 'managed_swap_fstab_line_present'
cleanup_managed_swap "$CASE_SIDECAR" > "$D/out2.log" 2>&1; RC=$?
assert "第二次返回 0 且 swap 干净" '[[ "$RC" -eq 0 ]] && [[ ! -e "$OVO_SWAP_FILE" ]] && ! managed_swap_fstab_line_present && [[ ! -e "$CASE_SIDECAR" ]]'
assert "swapoff 共调两次" '[[ "$(wc -l < "$SWAPOFF_LOG")" -eq 2 ]]'

# ---- 静态接线：标记写入与卸载调用在场 ----
CASE_LABEL="静态接线"
assert "install.sh ensure 写标记" 'grep -q "managed-swap.json" "$ROOT/install.sh"'
assert "panel_install.sh ensure 写面板标记" 'grep -q "OVO_PANEL_SWAP_SIDECAR" "$ROOT/panel_install.sh"'
assert "panel_install.sh 卸载调 cleanup_managed_swap" 'grep -q "cleanup_managed_swap \"\$OVO_PANEL_SWAP_SIDECAR\"" "$ROOT/panel_install.sh"'
assert "install.sh 卸载调 cleanup_managed_swap" 'grep -q "cleanup_managed_swap \"\$INSTALL_DIR/managed-swap.json\"" "$ROOT/install.sh"'

echo "cleanup-managed-swap-selftest: $PASS passed, $FAIL failed"
if [[ "$FAIL" -gt 0 ]]; then
  echo "RESULT: FAIL"
  exit 1
fi
echo "RESULT: PASS"
