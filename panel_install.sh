#!/bin/bash
set -e

# 解决 macOS 下 tr 可能出现的非法字节序列问题
export LANG=en_US.UTF-8
export LC_ALL=C



# Previous-generation environment keys remain readable; current keys win even when empty.
while IFS= read -r legacy_key; do
  case "$legacy_key" in
    FLMX_GITHUB_TOKEN) continue ;;
    FLMX_*) current_key="OVO_${legacy_key#FLMX_}"
      if ! [[ -v "$current_key" ]]; then printf -v "$current_key" '%s' "${!legacy_key}"; export "$current_key"; fi ;;
  esac
done < <(compgen -e)
unset legacy_key current_key

# H1-05: ≤512MB 小内存机无 swap 时装机自动建 1G swap 的常量（组网
# 定式⑤的代码面落地，与 install.sh 同口径）。三个路径/阈值变量做
# 成可覆盖仅为测试夹具改指临时目录与伪造内存面，生产缺省值即注释
# 所列；退出开关沿用脚本既有 OVO_* 命名族。
OVO_SWAP_FILE="${OVO_SWAP_FILE:-/swapfile}"
OVO_FSTAB_FILE="${OVO_FSTAB_FILE:-/etc/fstab}"
OVO_MEMINFO_FILE="${OVO_MEMINFO_FILE:-/proc/meminfo}"
# A-1/A-39-03：托管 Swap 清理的读面与面板归属标记路径（与上三者
# 同模式，仅为测试夹具改指临时路径/伪造状态；生产缺省值即注释
# 所列）。面板标记落固定路径 /etc/ovo-panel/managed-swap.json，
# 不在部署目录内，卸载删配置时不会先删标记。
OVO_PROC_SWAPS_FILE="${OVO_PROC_SWAPS_FILE:-/proc/swaps}"
OVO_CONTAINER_MARKER_FILE="${OVO_CONTAINER_MARKER_FILE:-/.dockerenv}"
OVO_CGROUP_FILE="${OVO_CGROUP_FILE:-/proc/1/cgroup}"
OVO_PANEL_SWAP_SIDECAR="${OVO_PANEL_SWAP_SIDECAR:-/etc/ovo-panel/managed-swap.json}"

# GitHub repo used for release downloads
REPO="yhfc1775-maker/ovo"

# Public release assets are fetched anonymously on every route.
gh_curl() {
  local prefix="$1"
  shift
  curl "$@"
}

# github_api_release_json <前缀> <版本|latest> <max-time>：经指定路
# 线取 Release JSON（tags/<版本> 或 latest）。直连腿由 gh_curl 带
# 由调用方按路线失败处理。失败（curl 非 0）时无输出并返回 1。
github_api_release_json() {
  local prefix="$1" version="$2" max_time="$3"
  local api_url
  if [[ "$version" == "latest" ]]; then
    api_url="https://api.github.com/repos/${REPO}/releases/latest"
  else
    api_url="https://api.github.com/repos/${REPO}/releases/tags/${version}"
  fi
  # P2-01: 不再用 -f + 2>/dev/null 把 401/403/404 折成“空”——
  # 经 -o 临时文件 + -w '%{http_code}' 取回状态码，成功（200）
  # 才输出 body；失败时把状态记进进程专属文件（见
  # GH_API_STATUS_FILE 头注），供 github_download_failure_hint 分流
  # 提示。调用方契约不变：成功输出 body 返回 0，失败无输出返回 1。
  local body_file http_code curl_rc
  body_file=$(mktemp) || return 1
  http_code=$(gh_curl "$prefix" -sSL --connect-timeout 5 --max-time "$max_time" -H 'Accept: application/vnd.github+json' -o "$body_file" -w '%{http_code}' "$(route_url "$prefix" "$api_url")" 2>/dev/null)
  curl_rc=$?
  if [[ "$curl_rc" != "0" || "$http_code" != "200" ]]; then
    # 直连腿与代理腿分开记：只有直连腿的 401/403/404 才能归因到
    if [[ -z "$prefix" ]]; then
      printf 'direct:%s\n' "$http_code" >> "$GH_API_STATUS_FILE"
    else
      printf 'proxy:%s\n' "$http_code" >> "$GH_API_STATUS_FILE"
    fi
    rm -f "$body_file"
    return 1
  fi
  cat "$body_file"
  rm -f "$body_file"
}

# github_api_asset_id <Release JSON> <资产名>：从 API 的 pretty
# JSON 里取指定资产的数字 id（20321e20 同款 tr/awk 取法，mawk
# 1.3.4 可用）。"id" 键行首锚定——资产对象里的 "node_id" 与
# "uploader.id" 不会误认；资产名经 ENVIRON 传入、点号转义为
# [.]，不走 awk -v（转义语义随实现漂移）。取不到回空（不报错，
# 由调用方判）。
github_api_asset_id() {
  local json="$1" name="$2"
  local name_re="${name//./[.]}"
  printf '%s' "$json" | tr ',' '\n' | OVO_API_ASSET_NAME="$name_re" awk '
    /^[[:space:]]*"id":/ { gsub(/[^0-9]/, ""); a = $0 }
    $0 ~ "\"name\": *\"" ENVIRON["OVO_API_ASSET_NAME"] "\"" { print a; exit }
  '
}

# api_fetch_sha256_for_url <canonical URL> <dest> <max-time>：经
# 不被 github.com 的直链下载端点接受，直连腿的 .sha256 直取会
# corroborate_download_anchor 改走本函数取同一资产。URL 解析与
# download_verified_via_api 同款 case 守卫（含
# panel_validate_explicit_version）；JSON 取数预算为
# max_time/2（夹在 [2,10]），余量留给资产下载。失败返回 1（由
# 调用方按路线失败处理）。
api_fetch_sha256_for_url() {
  local url="$1" dest="$2" max_time="$3"
  local rest version file
  case "$url" in
    "https://github.com/${REPO}/releases/download/"*/*) ;;
    *) return 1 ;;
  esac
  rest="${url#https://github.com/${REPO}/releases/download/}"
  version="${rest%%/*}"
  file="${rest#*/}"
  case "$file" in
    ""|*/*|*..*) return 1 ;;
  esac
  if ! panel_validate_explicit_version "$version"; then
    return 1
  fi
  local json_time=$(( max_time / 2 ))
  if (( json_time < 2 )); then json_time=2; fi
  if (( json_time > 10 )); then json_time=10; fi
  local json sha_id
  json=$(github_api_release_json "" "$version" "$json_time" 2>/dev/null) || return 1
  [[ -n "$json" ]] || return 1
  sha_id=$(github_api_asset_id "$json" "$file.sha256") || return 1
  [[ -n "$sha_id" ]] || return 1
  gh_curl "" -fsSL --connect-timeout 5 --max-time "$max_time" -H 'Accept: application/octet-stream' -o "$dest" "https://api.github.com/repos/${REPO}/releases/assets/${sha_id}" 2>/dev/null
}

# P2-01 状态文件：github_api_release_json 常被包在命令替换里调用
# （子 shell），函数内对全局变量的赋值传不回父 shell；失败状态
# 改记进程专属文件（按 $$ 命名，父子 shell 同值），由
# github_download_failure_hint 读取。文件只含“direct:401”这类状态
# （单次运行至多几十行），/tmp 由系统轮换。
GH_API_STATUS_FILE="${TMPDIR:-/tmp}/ovo-gh-api-status.$$.txt"

# github_download_failure_hint：终局下载失败时按最近一次 API 状态
# 但过期/吊销/缺权限时，运维看到的与“断网”毫无区别。状态来自
# GH_API_STATUS_FILE 的直连腿记录；代理腿不进该归因（其失败不是
github_download_failure_hint() {
  echo "提示：公开 Release 下载失败，请检查网络、版本及资产是否已发布。" >&2
}

# 脚本版本号：每次修改脚本后递增，确保用户拉到最新版
# 自更新检查会比对仓库中的最新版本，不一致时自动重拉
SCRIPT_VERSION="20261206.02"

# --- 自更新检查 ---
# F-006：旧实现从 main 分支 raw 拉脚本、仅比对 SCRIPT_VERSION 字符串就
# 覆写自身以 root 重执行，无任何完整性校验，绕过同文件 download_verified
# 的 fail-closed 标准与 PINNED_VERSION 定版语义。现改为只走 Release 资产：
#   目标版本由 resolve_version() 解析（VERSION > OVO_VERSION >
#   PINNED_VERSION > 最新 Release）。Release 副本带 PINNED_VERSION 时目标
#   恒为其自身版本，定版脚本不会被自更新带跑偏到更新的版本。
#   新脚本经 download_verified 拉取同版本资产的 .sha256 校验，通过才覆写。
# 缓存与校验如何兼得：旧实现用 cache-buster 是因为 main 分支 raw 内容
# 可变、CDN 可能发回旧副本。版本号资产 URL 不可变——新版本必然是新 URL；
# 缓存最多发回「该版本自己的脚本 + 该版本自己的 .sha256」，二者自洽且
# 仍须过 sha256 校验，不存在新旧混杂，无需 cache-buster。
# 校验被显式关闭（OVO_VERIFY_DOWNLOADS!=1）时跳过自更新：绝不执行
# 未校验的新脚本，继续使用当前版本（fail-closed）。
# LANE1（2026-10-21 横跳事故复盘）：sha256 只能证明「下载的脚本与它的
# .sha256 自洽」，证明不了「这份资产就是目标 Release 的定版脚本」；
# 且旧比对只判字符串不等、无方向。镜像缓存混杂/定版注入失效时，
# 未定版副本 + latest 逐次翻转可让两个版本互相「更新」无限横跳，
# latest 回退时还会把脚本静默降级。三条不变量收口（任一不过即跳过
# 本次自更新、继续用当前脚本，fail-closed）：
#   1) 定版一致：下载副本的 PINNED_VERSION 必须等于本次解析的目标
#      版本——资产不是该 Release 的定版脚本就不接管；
#   2) 方向单调：仅当下载副本 SCRIPT_VERSION（YYYYMMDD.NN 定宽格式，
#      字典序即时间序）严格大于当前版才换；格式不可辨认同样拒绝
#      （无法确认方向就不动）；
#   3) 单跳上限：换版 exec 时置 OVO_SELF_UPDATE_HOPS=1，新进程据此
#      不再自更新——任何未知翻转模式下至多跳一次。
# 注：调用点在 main() 入口（见文件末尾 main 头注 F-006）——此处
# 仅定义函数，因为 resolve_version / 路由助手 / download_verified
# 定义在后面；放 main 内也是刻意为之：测试夹具以「截断到 main 之
# 前 + source」方式加载函数，顶层调用会误入夹具，切勿移回顶层。
self_update_check() {
  # 通过进程替换 bash <(...) 执行时 $0 不是常规文件，跳过自更新；
  # 被 source 加载（测试夹具）时 BASH_SOURCE 与 $0 不一致，同样跳过。
  if [ ! -f "$0" ] || [ "${BASH_SOURCE[0]}" != "$0" ]; then
    return 0
  fi
  if [ "${OVO_SELF_UPDATE_HOPS:-0}" != "0" ]; then
    return 0
  fi
  if [ "${OVO_VERIFY_DOWNLOADS:-1}" != "1" ]; then
    echo "⚠️ 下载校验未开启，跳过脚本自更新（不执行未校验的新脚本）"
    return 0
  fi
  local version tmp_script latest_version pinned_version
  version=$(resolve_version 2>/dev/null) || {
    echo "⚠️ 无法解析目标版本，跳过脚本自更新"
    return 0
  }
  tmp_script=$(mktemp) || return 0
  # 1.7.7：自更新下载同样走内置路线直选（download_verified_routed），
  # F-006 三不变量（定版一致/方向单调/单跳）不变。
  if ! download_verified_routed "https://github.com/${REPO}/releases/download/${version}/panel_install.sh" "$tmp_script"; then
    rm -f "$tmp_script"
    echo "⚠️ 新版脚本下载或校验失败，继续使用当前版本"
    return 0
  fi
  latest_version=$(grep -m1 '^SCRIPT_VERSION=' "$tmp_script" | cut -d'"' -f2 || true)
  if [ -z "$latest_version" ] || [ "$latest_version" = "$SCRIPT_VERSION" ]; then
    rm -f "$tmp_script"
    return 0
  fi
  pinned_version=$(grep -m1 '^PINNED_VERSION=' "$tmp_script" | cut -d'"' -f2 || true)
  if [ "$pinned_version" != "$version" ]; then
    rm -f "$tmp_script"
    echo "⚠️ 下载的脚本未定版到 v$version（PINNED_VERSION=${pinned_version:-空}），跳过脚本自更新"
    return 0
  fi
  if ! [[ "$SCRIPT_VERSION" =~ ^[0-9]{8}\.[0-9]{2}$ && "$latest_version" =~ ^[0-9]{8}\.[0-9]{2}$ ]]; then
    rm -f "$tmp_script"
    echo "⚠️ 脚本版本号格式不可辨认（当前 v$SCRIPT_VERSION / 目标 v$latest_version），无法确认更新方向，跳过脚本自更新"
    return 0
  fi
  if [[ ! "$latest_version" > "$SCRIPT_VERSION" ]]; then
    rm -f "$tmp_script"
    echo "⚠️ 目标脚本 v$latest_version 不高于当前 v$SCRIPT_VERSION，跳过脚本自更新（防降级）"
    return 0
  fi
  echo "🔄 检测到新版本脚本 (v$latest_version，当前 v$SCRIPT_VERSION)，正在更新..."
  # R9-04: 覆写改原子——旧实现 cat 直写 $0，重定向在写出任何字节
  # 前先截断，覆写失败/中断（ENOSPC、写错、掉电）即把当前脚本清
  # 零，回执的「继续使用当前版本」与事实相悖。现先写同目录临时
  # 文件、与已校验的下载副本逐字比对（cmp）、再 rename 换名；任
  # 一步失败 $0 逐字不动，回执才成立。临时文件与 $0 同目录，保证
  # rename 同文件系统原子生效。
  local self_tmp=""
  self_tmp=$(mktemp "$(dirname "$0")/.panel_install.sh.selfupdate.XXXXXX" 2>/dev/null) || self_tmp=""
  if [[ -n "$self_tmp" ]] \
    && cat "$tmp_script" > "$self_tmp" \
    && cmp -s "$tmp_script" "$self_tmp" \
    && { chmod --reference="$0" "$self_tmp" 2>/dev/null || chmod +x "$self_tmp"; } \
    && mv -f "$self_tmp" "$0"; then
    rm -f "$tmp_script"
    echo "✅ 已更新到 v$latest_version，重新执行..."
    OVO_SELF_UPDATE_HOPS=1 exec bash "$0" "$@"
  fi
  rm -f "$tmp_script"
  if [[ -n "$self_tmp" ]]; then
    rm -f "$self_tmp"
  fi
  echo "⚠️ 自动更新失败，继续使用当前版本"
}

# 固定版本号（Release 构建时自动填充，留空则获取最新版）
PINNED_VERSION=""

# R18-A2-02：迁移全程拉取的镜像钉到 digest——tag 可变（仓库改写/
# 入侵、中间人替换）时，未钉选的 alpine:latest 与
# dimitri/pgloader:latest 会让被污染的镜像在迁移容器内读/改全库
# 与 .env 密钥。下文 6 处 docker run 只引用这两常量、不再写字面
# 镜像名；scripts/check-doc-consistency.sh 第 31 项对账“docker
# run 镜像必须带 digest（字面 @sha256: 或本常量）”防漂移。轮换
# 版本时按下法重取 digest 后同改两处（常量值＋本注的版本号），
# 不得只改 tag 不改 digest：
#     https://registry-1.docker.io/v2/library/alpine/manifests/3.22 | grep -i docker-content-digest
# （pgloader 同理，仓库 dimitri/pgloader、tag v3.6.7。）
# 取值核验（2026-11-20，registry 权威 digest）：alpine:3.22 为多架
# 构清单 digest（含 linux/amd64 与 linux/arm64）；
# dimitri/pgloader:v3.6.7 为单 manifest digest（该 tag 即迁移验证
# 过的版本，原 latest≈3.6.7~devel；上游仅提供 latest / ccl.latest /
# v3.6.7 三个 tag，无 3.6.9）。
OVO_MIGRATE_ALPINE_IMAGE="alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f"
OVO_MIGRATE_PGLOADER_IMAGE="dimitri/pgloader:v3.6.7@sha256:d29ea680cf1aaaf7269690a922dd69167567b91b35e9c48a0b54a99cef96c0ed"

# GitHub 下载路线配置（1.7.7）：默认走内置候选测速直选（见下方
# PROXY_CANDIDATES 与 ensure_download_routes），不再交互询问、不再
# 读面板的「GitHub 加速」设置（该设置已整体移除）。环境变量仅作
# 运维逃生口：PROXY_ENABLED=false 强制直连；PROXY_URL=<前缀> 为
# 手动覆盖，固定单条代理前缀路线。
PROXY_ENABLED="${PROXY_ENABLED:-}"
PROXY_URL="${PROXY_URL:-}"
# 现行缺省容器名：与 compose 模板的回退默认逐字一致
# （${PANEL_*_CONTAINER:-ovo-panel-*}），新装与升级改名后的部署同名。
DEFAULT_PANEL_BACKEND_CONTAINER="ovo-panel-backend"
DEFAULT_PANEL_POSTGRES_CONTAINER="ovo-panel-postgres"
# 旧名识别集（改名过渡期保留，只加不删、最后退场）：改名前的缺省名，
# 仅用于探测/归属判定/存量同代推导与升级改名的触发判定，绝不再作
# 为新装或新状态的赋值来源。存量部署在升级流内默认改名为现行名
# （见 apply_panel_identity_rename），改名只动容器名、不动卷/网络/数据。
LEGACY_PANEL_BACKEND_CONTAINER="flux-panel-backend"
LEGACY_PANEL_POSTGRES_CONTAINER="flux-panel-postgres"
LEGACY_PANEL_FRONTEND_CONTAINER="vite-frontend"
# flmx names are the defaults used by 2.1.32 and earlier; new deployments use ovo.
LEGACY2_PANEL_BACKEND_CONTAINER="flmx-panel-backend"
LEGACY2_PANEL_POSTGRES_CONTAINER="flmx-panel-postgres"
LEGACY2_PANEL_FRONTEND_CONTAINER="flmx-panel-frontend"
# 共存身份（C2-01/C2-06）：新装使用本面板专属资源名，不再与同机其他
# 面板的缺省名相撞；专属名同时是实例派生名的基名（-<实例 id>）。
NEW_PANEL_BACKEND_CONTAINER="ovo-panel-backend"
NEW_PANEL_FRONTEND_CONTAINER="ovo-panel-frontend"
NEW_PANEL_POSTGRES_CONTAINER="ovo-panel-postgres"
PANEL_SCRIPT_PATH="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")"

# ---- 内置 GitHub 下载候选与测速直选（1.7.7）----
# 候选清单全产品统一（面板后端 github_routes.go、agent 侧、
# install.sh 同表同序，改一处须同步其余）：9 个代理前缀 + 直连
# （""）。路线选择口径（与面板侧一致）：
#   1) 先单独探测直连（真实目标、~3-5s）：通 → 只用直连，不测代理；
#   2) 直连不通 → 并行探测 9 个代理按延迟排名，未判活的按清单原
#      序殿后，直连排最末兜底；已选路线下载失败时逐个续切；
#   3) 仅直连已定（阶段 1）而下载全败时，补测代理排名续切
#      （extend_download_routes）。
# 判活只认真实目标可解析：探测 releases/latest 的最终重定向末段
# 必须长得像版本号，任意 HTTP 200 落地页不算活。
PROXY_CANDIDATES=(
  "https://ghfast.top"
  "https://gcode.hostcentral.cc"
  "https://gh-proxy.com"
  "https://ghproxy.net"
  "https://hub.gitmirror.com"
  "https://ghps.cc"
  "https://gh.llkk.cc"
  "https://ghp.ci"
  "https://ghproxy.cc"
)

# H1-05: 小内存机 swap 装机防线（组网定式⑤「内存 ≤512MB 装机即加
# 1G swap 并 fstab 持久化」的代码面落地，与 install.sh 的
# ensure_small_host_swap 同口径同实现）。背景：ECS1686（464MB＋
# Swap=0）上 agent 长活驻留会话累积、夜间被 oom-killer 反复杀死；
# 面板机同理——面板跑 Docker 栈（后端＋数据库容器）同样吃内存，
# ≤512MB 无 swap 的面板机在内存尖峰时一样会被 oom-killer 杀容器，
# 此前装机/更新流程对 swap 零动作、零提示。本步口径（裁定：自动
# 建＋幂等＋可退出）：
#   - 判定只认 /proc/meminfo 实读：MemTotal ≤512MB 且 SwapTotal=0
#     才动手；内存 >512MB 跳过并说明；已有 swap（任意量，含
#     zram/分区）不动并输出现状。
#   - 动作：fallocate 建 1G（不可用时退 dd）→ chmod 600 → mkswap →
#     swapon → 按文件路径判重写 /etc/fstab 持久化；全序任一步失败
#     即回滚半成品（已启用先 swapoff、半成品文件删除、未生效不写
#     fstab），点名「swap 未建、OOM 风险在」并 return 1——全部调用
#     方（新装 install_panel / 更新 update_panel 两函数头，菜单
#     1/2 均经这两函数汇入）一律只告警续行，装机/更新主流程不因
#     本步半途死。调用点全集＝本函数定义＋上述两函数头各一处，
#     不在别处散挂（与 install.sh 同纪律）。
#   - 幂等：swapfile 已在 fstab 且已启用＝已建形态，二跑零改动；
#     仅缺 fstab 行时只补行、不重建。
#   - 退出开关：OVO_SKIP_SWAP=1 跳过并明示（大小写不敏感，与
#     PROXY_ENABLED 的 L2-33 同口径）。
# 每次运行都输出实读内存值、判定结果与自检法（free -h /
# swapon --show）。set -e 纪律：本函数全程显式 return、内部命令失
# 败均显式处理或以 || true 兜住，调用方以 `|| echo` 承接。
ensure_small_host_swap() {
  local meminfo_file="$OVO_MEMINFO_FILE"
  local swap_file="$OVO_SWAP_FILE"
  local fstab_file="$OVO_FSTAB_FILE"

  # 实读先行：退出开关分支也要带实读值与自检法输出（读失败时后续
  # 统一判定分支同样会跳过，不在此重复处理）。
  local mem_kb="" swap_kb=""
  mem_kb=$(awk '/^MemTotal:/ {print $2}' "$meminfo_file" 2>/dev/null || true)
  swap_kb=$(awk '/^SwapTotal:/ {print $2}' "$meminfo_file" 2>/dev/null || true)

  case "${OVO_SKIP_SWAP:-}" in
    1|[Tt][Rr][Uu][Ee]|[Yy][Ee][Ss])
      if [[ -n "$mem_kb" ]]; then
        echo "⏭️ OVO_SKIP_SWAP 已设置，跳过小内存机 swap 检查（本机内存实读 $(( mem_kb / 1024 ))MiB、当前 SwapTotal $(( ${swap_kb:-0} / 1024 ))MiB；本机若 ≤512MB 且无 swap，OOM 风险自担；自检: free -h; swapon --show）"
      else
        echo "⏭️ OVO_SKIP_SWAP 已设置，跳过小内存机 swap 检查（本机若 ≤512MB 且无 swap，OOM 风险自担；自检: free -h; swapon --show）"
      fi
      return 0
      ;;
  esac
  if [[ -z "$mem_kb" ]]; then
    echo "⚠️ 无法实读 $meminfo_file 的 MemTotal，跳过小内存机 swap 检查（请人工自检: free -h; swapon --show）"
    return 0
  fi
  swap_kb="${swap_kb:-0}"
  local mem_mib=$(( mem_kb / 1024 ))
  local swap_mib=$(( swap_kb / 1024 ))

  if [[ "$mem_kb" -gt 524288 ]]; then
    echo "ℹ️ 本机内存实读 ${mem_mib}MiB（>512MiB），无需装机自动建 swap（当前 SwapTotal ${swap_mib}MiB；自检: swapon --show）"
    return 0
  fi
  if [[ "$swap_kb" -gt 0 ]]; then
    echo "ℹ️ 本机内存实读 ${mem_mib}MiB（≤512MiB），已有 swap ${swap_mib}MiB，保持现状不新建（自检: swapon --show）"
    if [[ -f "$swap_file" ]] && ! swapon --show 2>/dev/null | grep -q "^${swap_file} "; then
      echo "⚠️ 注意: $swap_file 文件在位但当前未启用（swapon --show 未见），重启后是否自动启用取决于 $fstab_file 是否有对应行，请人工核对"
    fi
    return 0
  fi

  echo "🧩 本机内存实读 ${mem_mib}MiB（≤512MiB）且无 swap，按组网定式⑤自动建 1G swap: $swap_file"

  # fstab 在位判定（按文件路径判重，幂等二跑的依据）：fstab 中以
  # 本路径为第一字段、类型为 swap 的行。
  local in_fstab=""
  if [[ -f "$fstab_file" ]] && awk -v f="$swap_file" '$1 == f && $3 == "swap" {found=1} END {exit !found}' "$fstab_file"; then
    in_fstab="1"
  fi

  # 已启用判定读 OVO_PROC_SWAPS_FILE（缺省 /proc/swaps，即 swapon
  # --show 的数据源），不依赖 util-linux 的输出格式。
  local active=""
  if grep -q "^${swap_file} " "${OVO_PROC_SWAPS_FILE:-/proc/swaps}" 2>/dev/null; then
    active="1"
  fi

  if [[ -n "$active" && -n "$in_fstab" ]]; then
    echo "✅ 1G swap 已在位且已持久化（$swap_file，先前装机已建），本次不重复建（自检: swapon --show）"
    return 0
  fi

  # 回滚闭包：只有本步刚 swapon 成功的才 swapoff（active 判定在进
  # 入时已存量在位的形态不进建流程、不会走到这里）。文件删除只对
  # 本步新建的：进入时已在位且大小恰为 1G 的文件是复用形态（上次
  # 中断的半成品或人工预建），回滚不删它。
  local swapped_on="" created_here=""
  swap_step_abort() {
    echo "❌ swap 未建、OOM 风险在: $1" >&2
    echo "   本步已回滚半成品；请处理后（查 df -h / 的可用空间与文件系统支持）重跑装机，或人工建: fallocate -l 1G $swap_file && chmod 600 $swap_file && mkswap $swap_file && swapon $swap_file，并把「$swap_file none swap sw 0 0」写入 $fstab_file" >&2
    echo "   自检: free -h; swapon --show" >&2
    if [[ -n "$swapped_on" ]]; then
      swapoff "$swap_file" 2>/dev/null || true
    fi
    if [[ -n "$created_here" ]]; then
      rm -f "$swap_file" 2>/dev/null || true
    fi
    return 1
  }

  if [[ -z "$active" ]]; then
    # 建文件：已存在且大小恰为 1G 的文件可复用（上次中断的半成品
    # 或人工预建），其余形态一律先删后建，不在未知内容上 mkswap。
    # 大小判定用 stat 表观大小：稀疏文件 du 读 0、会把可复用文
    # 件误判成残缺；fallocate/dd 建的都是表观 1G。
    local existing_bytes=""
    if [[ -f "$swap_file" ]]; then
      existing_bytes=$(stat -c %s "$swap_file" 2>/dev/null || true)
    fi
    if [[ "$existing_bytes" != "1073741824" ]]; then
      rm -f "$swap_file" || { swap_step_abort "旧 swapfile 残留删除失败: $swap_file"; return 1; }
      created_here="1"
      if ! fallocate -l 1G "$swap_file" 2>/dev/null; then
        # fallocate 不可用或文件系统不支持时退 dd（慢但通用）。
        rm -f "$swap_file"
        dd if=/dev/zero of="$swap_file" bs=1M count=1024 2>/dev/null || { swap_step_abort "创建 1G swapfile 失败（磁盘空间不足或文件系统不支持）: $swap_file"; return 1; }
      fi
    fi
    chmod 600 "$swap_file" || { swap_step_abort "设置 swapfile 权限 600 失败: $swap_file"; return 1; }
    # 权限回读复核：chmod 成功不等于形态正确（如被 ACL/挂载选项改
    # 写），以 stat 实读回断言 600，不符按失败回滚。
    local perm_now=""
    perm_now=$(stat -c %a "$swap_file" 2>/dev/null || true)
    if [[ "$perm_now" != "600" ]]; then
      swap_step_abort "swapfile 权限回读为 ${perm_now:-未知}、不是 600: $swap_file"
      return 1
    fi
    mkswap "$swap_file" >/dev/null 2>&1 || { swap_step_abort "mkswap 失败: $swap_file"; return 1; }
    swapon "$swap_file" 2>/dev/null || { swap_step_abort "swapon 启用失败: $swap_file"; return 1; }
    swapped_on="1"
  fi

  if [[ -z "$in_fstab" ]]; then
    printf '%s none swap sw 0 0\n' "$swap_file" >> "$fstab_file" || { swap_step_abort "写入 fstab 持久化失败: $fstab_file"; return 1; }
  fi

  # 落账复核：刚写完必须回读在位——fstab 行回读断言（按路径＋类
  # 型双字段，比写入时判重同口径），不在位即本步未完成、点名报
  # 错（不回滚已启用的 swap：运行时保护已生效，只是持久化缺失、
  # 重启后会丢，人工补行即可，不必拆已生效面）。
  if [[ -f "$fstab_file" ]] && awk -v f="$swap_file" '$1 == f && $3 == "swap" {found=1} END {exit !found}' "$fstab_file"; then
    echo "   持久化复核: $fstab_file 已含 $swap_file 的 swap 行，重启后自动启用"
  else
    echo "❌ swap 已启用，但持久化复核失败: $fstab_file 未见 $swap_file 的 swap 行——重启后 swap 不会自动启用，请人工补行「$swap_file none swap sw 0 0」" >&2
    echo "   自检: grep swap $fstab_file; swapon --show" >&2
    return 1
  fi

  # A-39-03 归属标记：本步新建的 swap 归本面板安装所有，落 sidecar
  # （install.sh 侧 $INSTALL_DIR/managed-swap.json 同口径：四字段
  # installName / swapFile / sizeGB / createdAt）供日后卸载认领。
  # 只认本步新建的文件（created_here）：复用在位 1G 文件或接管已启
  # 用 swap 时不认领——那不是本步创建的，日后卸载保留并披露。
  # 标记落固定路径 $OVO_PANEL_SWAP_SIDECAR（缺省 /etc/ovo-panel/
  # managed-swap.json）：不在部署目录内，卸载删配置时不会先删标
  # 记。写失败只告警、不阻断安装（swap 已生效，最坏是日后卸载
  # 保留它、人工处理）。本脚本无 json_escape，值域只含固定名与
  # 文件路径，行内转义反斜杠与引号即够用。
  if [[ -n "$created_here" ]]; then
    local sidecar_path="$OVO_PANEL_SWAP_SIDECAR"
    local sidecar_swap="${swap_file//\\/\\\\}"
    sidecar_swap="${sidecar_swap//\"/\\\"}"
    if mkdir -p "$(dirname "$sidecar_path")" 2>/dev/null && printf '{"installName":"ovo-panel","swapFile":"%s","sizeGB":1,"createdAt":"%s"}\n' \
        "$sidecar_swap" \
        "$(date -u +%Y-%m-%dT%H:%M:%SZ)" > "$sidecar_path" 2>/dev/null; then
      chmod 600 "$sidecar_path" 2>/dev/null || true
    else
      echo "⚠️ Swap 归属标记写入失败: $sidecar_path（swap 已生效；日后卸载将保留本 Swap，请人工处理）"
    fi
  fi

  echo "✅ 已建 1G swap 并启用: $swap_file（权限 600，已写入 $fstab_file 持久化）"
  echo "   自检: free -h 应见 Swap 约 1.0Gi; swapon --show 应见 $swap_file"
  return 0
}

# A-1 / A-39-03：托管 Swap 清理（与 agent 侧 cleanupManagedSwap
# 同口径，见 go-gost/x/socket/swap.go 的 cleanupManagedSwap；
# 卸载认领只认本安装创建的 swap）。
#   - 托管认定：/etc/fstab 须含规范行「<swapfile> none swap sw 0 0」
#     （六字段逐字相等，agent 侧 isCanonicalManagedFstabLine 同口径）；
#     无规范行但在用/在盘的 swapfile 疑似人工或他方创建，一律保留。
#   - 归属认定：任一归属标记 managed-swap.json 须指认本 swap 文件
#     （标记落在创建方的安装目录里本身就是归属证明；agent 侧
#     readOwnership 只比对 SwapFile，同口径）。无标记、标记损坏、
#     标记指向他方文件时一律保留并披露。
#   - 安全校验：swapoff 前比照 agent 侧 swapoffUnsafe——已用量大于
#     当前可用内存（MemAvailable 缺失时同样）不 swapoff，保留。
#   - 顺序：swapoff（如在用）→ 删陈旧备份（.ovo-bak，SwapSet
#     崩溃残留）→ 断持久化（删 fstab 规范行）→ 删文件 → 删归属标
#     记。任一步失败即停，失败文案写明当前实际状态与人工补法。
#     swapoff 必须在删 fstab 行之前（P2-4）：swapoff 失败时 fstab
#     行还在，重跑可重试；反过来先删行、swapoff 再失败，重跑就
#     因无托管行判“疑似人工创建”永久保留。swapoff 成功后删行失
#     败时，重启会重新启用 swap（可重试态），比“行没了、swap 还
#     在跑、谁也不认”的死态好。
#   - 容器形态不管理宿主机 Swap（agent 侧同口径），直接跳过。
#   - 调用顺序：必须在 rm -rf 安装目录之前调用——标记在安装目录
#     里，目录先删就认领不到（install.sh 侧；panel 侧标记在 /etc，
#     不在部署目录内，仍放删配置之前）。
# 入参：归属标记路径（可多个，按序认领；install.sh 侧传现行与两代
# 存量安装目录的标记，panel 侧传面板固定标记）。环境覆盖见文件头
# OVO_PROC_SWAPS_FILE / OVO_CONTAINER_MARKER_FILE / OVO_CGROUP_FILE
# （仅为测试夹具改指临时路径/伪造状态）。
# 出口：MANAGED_SWAP_RETAINED（保留原因，空＝未保留）、MANAGED_SWAP_REMOVED
# （"1"＝本次删了托管 swap）。返回 0＝已删 / 无托管 swap / 已保留
# （保留不阻塞卸载，agent 侧 Skipped 同口径）；返回 1＝已动手但某
# 步失败，残留由调用方的卸载复核清单捕获。
MANAGED_SWAP_RETAINED=""
MANAGED_SWAP_REMOVED=""

# managed_swap_fstab_line_present：fstab 是否含本 swapfile 的规范托管行。
managed_swap_fstab_line_present() {
  local fstab_file="$OVO_FSTAB_FILE" swap_file="$OVO_SWAP_FILE"
  [[ -f "$fstab_file" ]] || return 1
  awk -v f="$swap_file" '$1 == f && $2 == "none" && $3 == "swap" && $4 == "sw" && $5 == "0" && $6 == "0" {found=1} END {exit !found}' "$fstab_file" 2>/dev/null
}

# managed_swap_sidecar_claims <标记路径>：该标记是否指认本 swap 文件。
managed_swap_sidecar_claims() {
  local sidecar="$1" swap_file="$OVO_SWAP_FILE" claimed=""
  [[ -f "$sidecar" ]] || return 1
  claimed=$(sed -n 's/.*"swapFile"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$sidecar" 2>/dev/null | head -n 1 || true)
  [[ -n "$claimed" && "$claimed" == "$swap_file" ]]
}

# managed_swap_owned_present <标记路径...>：规范托管行在位且任一标记
# 指认本文件（卸载确认提示用，只读、无输出）。
managed_swap_owned_present() {
  local sidecar=""
  managed_swap_fstab_line_present || return 1
  for sidecar in "$@"; do
    if managed_swap_sidecar_claims "$sidecar"; then
      return 0
    fi
  done
  return 1
}

# host_is_container：容器形态判定（/.dockerenv 或 cgroup 含容器标记）。
host_is_container() {
  local marker="${OVO_CONTAINER_MARKER_FILE:-/.dockerenv}"
  local cgroup="${OVO_CGROUP_FILE:-/proc/1/cgroup}"
  if [[ -e "$marker" ]]; then
    return 0
  fi
  if [[ -f "$cgroup" ]]; then
    grep -qE 'docker|kubepods|lxc' "$cgroup" 2>/dev/null
  else
    return 1
  fi
}

# cleanup_managed_swap <标记路径...>：见本节头注。
cleanup_managed_swap() {
  local swap_file="$OVO_SWAP_FILE" fstab_file="$OVO_FSTAB_FILE"
  local meminfo_file="$OVO_MEMINFO_FILE" swaps_file="${OVO_PROC_SWAPS_FILE:-/proc/swaps}"
  local backup_file="${swap_file}.ovo-bak"
  MANAGED_SWAP_RETAINED=""
  MANAGED_SWAP_REMOVED=""
  local manual_file="人工清理：swapoff $swap_file（如在用）; rm -f $swap_file"
  local manual_managed="人工清理：swapoff $swap_file（如在用）; rm -f $swap_file; 并从 $fstab_file 删除「$swap_file none swap sw 0 0」行"
  # 容器形态不管理宿主机 Swap。
  if host_is_container; then
    echo "ℹ️ 容器形态不管理宿主机 Swap，$swap_file 与 fstab 行保留"
    MANAGED_SWAP_RETAINED="容器形态不管理宿主机 Swap"
    return 0
  fi
  # 现状实读：/proc/swaps（在用与否、已用量）、fstab 规范行、文件在盘。
  local swaps_readable=""
  [[ -r "$swaps_file" ]] && swaps_readable="1"
  local swaps_used_kb="" active="" used_mb=0
  if [[ -n "$swaps_readable" ]]; then
    swaps_used_kb=$(awk -v f="$swap_file" '$1 == f {print $4; found=1} END {if (!found) exit 1}' "$swaps_file" 2>/dev/null || true)
    case "$swaps_used_kb" in
      ''|*[!0-9]*) swaps_used_kb="" ;;
      *) active="1"; used_mb=$(( swaps_used_kb / 1024 )) ;;
    esac
  fi
  local file_present=""
  [[ -f "$swap_file" ]] && file_present="1"
  local file_mb=""
  if [[ -n "$file_present" ]]; then
    local file_bytes=""
    file_bytes=$(stat -c %s "$swap_file" 2>/dev/null || true)
    case "$file_bytes" in
      ''|*[!0-9]*) ;;
      *) file_mb=$(( file_bytes / 1048576 )) ;;
    esac
  fi
  # 无规范托管行：疑似人工或他方创建，一律保留并披露。
  if ! managed_swap_fstab_line_present; then
    if [[ -n "$active" || -n "$file_present" ]]; then
      echo "⚠️ 检测到 $swap_file 在用或在盘（在盘约 ${file_mb:-未知} MB），但 $fstab_file 无托管行（$swap_file none swap sw 0 0），疑似人工或他方创建，卸载将保留，请人工处理"
      echo "   $manual_file"
      MANAGED_SWAP_RETAINED="无托管 fstab 行，疑似人工或他方创建"
    fi
    return 0
  fi
  # 有托管行但 Swap 状态读不到：不能确认 swapoff 安全，保留。
  if [[ -z "$swaps_readable" ]]; then
    echo "⚠️ 无法读取 $swaps_file，不能确认 swapoff 是否安全，托管 Swap 与 fstab 行保留，请人工处理"
    echo "   $manual_managed"
    MANAGED_SWAP_RETAINED="无法读取 Swap 状态，不能确认 swapoff 安全"
    return 0
  fi
  # 归属门：任一标记指认本文件才删。
  local owned="" sidecar="" claim_note="无归属标记（非本安装创建，或创建于归属标记引入之前）"
  for sidecar in "$@"; do
    [[ -f "$sidecar" ]] || continue
    if managed_swap_sidecar_claims "$sidecar"; then
      owned="1"
      break
    fi
    local claimed_other=""
    claimed_other=$(sed -n 's/.*"swapFile"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$sidecar" 2>/dev/null | head -n 1 || true)
    if [[ -z "$claimed_other" ]]; then
      claim_note="归属标记无法解析: $sidecar"
    else
      claim_note="归属标记指向他方 Swap 文件（$claimed_other）: $sidecar"
    fi
  done
  if [[ -z "$owned" ]]; then
    echo "⚠️ 检测到托管 Swap $swap_file（在盘约 ${file_mb:-未知} MB），但归属无法确认归本安装（$claim_note），卸载将保留 $swap_file（如在盘）与 fstab 托管行，请人工处理"
    echo "   $manual_managed"
    MANAGED_SWAP_RETAINED="归属无法确认归本安装（$claim_note）"
    return 0
  fi
  # swapoff 安全校验（agent 侧 swapoffUnsafe 同口径）。
  if [[ -n "$active" && "$used_mb" -gt 0 ]]; then
    local mem_avail_kb=""
    mem_avail_kb=$(awk '/^MemAvailable:/ {print $2}' "$meminfo_file" 2>/dev/null || true)
    case "$mem_avail_kb" in
      ''|*[!0-9]*)
        echo "⚠️ 托管 Swap $swap_file 已用 ${used_mb} MB，但无法读取当前可用内存（MemAvailable 缺失），不能确认 swapoff 是否安全，卸载将保留 $swap_file 与 fstab 行，请人工处理"
        echo "   $manual_managed"
        MANAGED_SWAP_RETAINED="无法读取可用内存，不能确认 swapoff 安全"
        return 0
        ;;
    esac
    local mem_avail_mb=$(( mem_avail_kb / 1024 ))
    if [[ "$used_mb" -gt "$mem_avail_mb" ]]; then
      echo "⚠️ 托管 Swap $swap_file 已用 ${used_mb} MB，超过当前可用内存 ${mem_avail_mb} MB，此时 swapoff 会把换出页压回内存，卸载将保留 $swap_file 与 fstab 行，请先降低内存占用或在低峰期重试"
      echo "   $manual_managed"
      MANAGED_SWAP_RETAINED="swapoff 不安全（已用 ${used_mb} MB > 可用 ${mem_avail_mb} MB）"
      return 0
    fi
  fi
  # 1) 在用则先 swapoff（P2-4：必须在删 fstab 行之前）：失败即
  # 停，fstab 行与文件一字未动，重跑可重试；文件不动（删启用中
  # 的文件是未定义行为，绝不能越过失败继续）。
  if [[ -n "$active" ]]; then
    if ! swapoff "$swap_file" 2>/dev/null; then
      echo "⚠️ 关闭 Swap 失败；fstab 托管行与 $swap_file 均保留（仍在启用中），请人工执行 swapoff $swap_file 后重试卸载"
      return 1
    fi
  fi
  # 2) 陈旧备份（SwapSet 崩溃残留，从不启用）：一并清理。
  if [[ -e "$backup_file" ]]; then
    if ! rm -f "$backup_file" 2>/dev/null; then
      echo "⚠️ 删除旧 Swap 备份 $backup_file 失败；Swap 已关闭（如之前在用）、fstab 托管行与文件仍在盘，请人工处理"
      return 1
    fi
    echo "🧹 已删除旧 Swap 备份: $backup_file"
  fi
  # 3) 再断持久化：删 fstab 规范行，其他行逐字保留。失败即停，
  # Swap 已关闭（如之前在用）、文件仍在盘，重启会重新启用 swap，
  # 重跑可重试。经临时文件原子替换，并保持原文件权限。
  local fstab_mode="644"
  fstab_mode=$(stat -c %a "$fstab_file" 2>/dev/null || true)
  case "$fstab_mode" in
    ''|*[!0-9]*) fstab_mode="644" ;;
  esac
  local fstab_tmp=""
  fstab_tmp=$(mktemp "${fstab_file}.ovo-uninstall.XXXXXX" 2>/dev/null || true)
  if [[ -z "$fstab_tmp" ]] || ! awk -v f="$swap_file" '!($1 == f && $2 == "none" && $3 == "swap" && $4 == "sw" && $5 == "0" && $6 == "0")' "$fstab_file" > "$fstab_tmp" 2>/dev/null; then
    rm -f "$fstab_tmp" 2>/dev/null || true
    echo "⚠️ 删除 $fstab_file 托管行失败；Swap 已关闭（如之前在用）、$swap_file 文件仍在盘，重启会重新启用，请人工删除该行后重试卸载"
    return 1
  fi
  if ! mv "$fstab_tmp" "$fstab_file" 2>/dev/null; then
    rm -f "$fstab_tmp" 2>/dev/null || true
    echo "⚠️ 删除 $fstab_file 托管行失败；Swap 已关闭（如之前在用）、$swap_file 文件仍在盘，重启会重新启用，请人工删除该行后重试卸载"
    return 1
  fi
  chmod "$fstab_mode" "$fstab_file" 2>/dev/null || true
  echo "🧹 已删除 $fstab_file 中的托管 Swap 行（$swap_file none swap sw 0 0）"
  # 4) 删文件。
  if [[ -f "$swap_file" ]]; then
    if ! rm -f "$swap_file" 2>/dev/null; then
      echo "⚠️ 删除 Swap 文件 $swap_file 失败；Swap 已关闭、fstab 托管行已删，请人工删除该文件"
      return 1
    fi
    echo "🧹 已删除托管 Swap 文件: $swap_file"
  fi
  # 5) 归属标记随之失效：尽力清理，失败只记日志（标记指向已不存
  # 在的文件，残留无害，不判失败；agent 侧同口径）。
  for sidecar in "$@"; do
    if [[ -f "$sidecar" ]] && managed_swap_sidecar_claims "$sidecar"; then
      if rm -f "$sidecar" 2>/dev/null; then
        echo "🧹 已删除 Swap 归属标记: $sidecar"
      fi
    fi
  done
  MANAGED_SWAP_REMOVED="1"
  return 0
}

route_mode() {
  # L2-33（R5-FD）：PROXY_ENABLED 改大小写不敏感——False/FALSE/0 与
  # false 同义。旧实现仅精确匹配小写 "false"，运维逃生口误写大小写
  # 时静默落入内置选路且无任何告警；无法识别的非空值在 stderr 点名
  # 后按启用处理，不静默吞掉。
  local proxy_enabled_lc
  proxy_enabled_lc=$(printf '%s' "${PROXY_ENABLED:-}" | tr 'A-Z' 'a-z')
  if [[ "$proxy_enabled_lc" == "false" || "$proxy_enabled_lc" == "0" ]]; then
    echo "direct"
  elif [[ -n "$PROXY_URL" ]]; then
    echo "override"
  else
    if [[ -n "$proxy_enabled_lc" && "$proxy_enabled_lc" != "true" && "$proxy_enabled_lc" != "1" ]]; then
      echo "⚠️ PROXY_ENABLED 取值无法识别（\"${PROXY_ENABLED:-}\"），按启用内置选路处理（仅 false/0 可关闭）" >&2
    fi
    echo "builtin"
  fi
}

normalize_proxy_prefix() {
  local proxy="$1"
  if [[ "$proxy" != https://* && "$proxy" != http://* ]]; then
    proxy="https://$proxy"
  fi
  # A1-05：去掉全部尾斜杠——旧实现 ${proxy%/} 只去一个，
  # https://host// 归一后仍带一个尾斜杠，route_url 拼接后成
  # 双斜杠路径。循环下限守住 scheme 本身（https:// 不得被吃
  # 成 https:）。
  while [[ "$proxy" == */ && "$proxy" != *:// ]]; do
    proxy="${proxy%/}"
  done
  echo "$proxy"
}

route_url() {
  local prefix="$1" url="$2"
  if [[ -z "$prefix" ]]; then
    echo "$url"
  else
    echo "${prefix}/${url}"
  fi
}

# probe_route <前缀>：探测单条路线，活则回显耗时秒数、死则失败。
# 渠道 tag 文法的唯一出处（J-02）：稳定渠道只接受纯数字点分
# tag；OVO_RELEASE_CHANNEL=dev|beta 时接受任意数字开头 tag。
# resolve_latest_release_tag 与 probe_route 共用——A1-04 前探测
# 侧写死宽文法，稳定渠道下会把重定向落到预发布 tag 的路线判
# 活，与解析器随后按渠道文法拒绝该 tag 的口径漂移；对齐后两
# 处同松同紧、永不各自演化。
release_tag_pattern() {
  case "${OVO_RELEASE_CHANNEL:-stable}" in
    dev|beta) printf '%s' '^[0-9][0-9A-Za-z.\-]*$' ;;
    *) printf '%s' '^[0-9]+(\.[0-9]+)+$' ;;
  esac
}

probe_route() {
  local prefix="$1"
  local body tag tag_pattern latency
  tag_pattern=$(release_tag_pattern)
  # 回显最后一行是 -w 追加的耗时，前面的 JSON 体里取 tag_name。
  body=$(gh_curl "$prefix" -fsSL --connect-timeout 3 --max-time 5 -w '\n%{time_total}' "$(route_url "$prefix" "https://api.github.com/repos/${REPO}/releases/latest")" 2>/dev/null) || body=""
  if [[ -n "$body" ]]; then
    latency="${body##*$'\n'}"
    tag=$(printf '%s' "$body" | grep -m1 '"tag_name"' | sed -E 's/.*"tag_name"[[:space:]]*:[[:space:]]*"([^"]+)".*/\1/' || true)
    if [[ "$tag" =~ $tag_pattern ]]; then
      printf '%s' "$latency"
      return 0
    fi
  fi
  local out effective
  out=$(gh_curl "$prefix" -fsSL -o /dev/null --connect-timeout 3 --max-time 5 -w '%{time_total} %{url_effective}' "$(route_url "$prefix" "https://github.com/${REPO}/releases/latest")" 2>/dev/null) || return 1
  effective="${out#* }"
  tag="${effective##*/}"
  [[ "$tag" =~ $tag_pattern ]] || return 1
  printf '%s' "${out%% *}"
}

PROXY_RANKED=()
PROXY_RANKED_LATENCY=()

# rank_proxy_routes：并行探测全部代理候选（单候选超时 ~5s、一轮
# 总界有界），活者按延迟升序、未判活者按清单原序殿后，结果写入
# PROXY_RANKED（只含代理，不含直连）；PROXY_RANKED_LATENCY 与之
# 并行记录实测延迟（未判活者为空串），供慢直连按延迟并入排名。
rank_proxy_routes() {
  PROXY_RANKED=()
  PROXY_RANKED_LATENCY=()
  local tmpdir i prefix
  tmpdir=$(mktemp -d) || return 1
  for i in "${!PROXY_CANDIDATES[@]}"; do
    prefix="${PROXY_CANDIDATES[$i]}"
    (
      t=$(probe_route "$prefix") && printf '%s %s\n' "$t" "$i" > "$tmpdir/$i"
    ) &
  done
  wait
  local line idx
  while IFS= read -r line; do
    idx="${line##* }"
    PROXY_RANKED+=("${PROXY_CANDIDATES[$idx]}")
    PROXY_RANKED_LATENCY+=("${line% *}")
  done < <(cat "$tmpdir"/* 2>/dev/null | sort -n)
  rm -rf "$tmpdir"
  local seen=" ${PROXY_RANKED[*]} "
  for prefix in "${PROXY_CANDIDATES[@]}"; do
    case "$seen" in
      *" $prefix "*) ;;
      *) PROXY_RANKED+=("$prefix"); PROXY_RANKED_LATENCY+=("") ;;
    esac
  done
}

# direct_latency_within_gate <秒>：与 agent 侧 go-gost/x/internal/util/download/routes.go 同口径——直连
# 探测延迟 ≤800ms 才配短路独占；shell 浮点比较走 awk。
direct_latency_within_gate() {
  awk -v t="$1" 'BEGIN { exit !(t + 0 <= 0.8) }'
}

# probe_throughput_rate_ok <curl -w '%{http_code} %{size_download}
# %{time_total}' 输出>：吞吐短测速的共用判门（F1-01）：200/206 且
# 实测速率 ≥256KB/s。端点忽略 Range 回 200 全体时以实际落盘字节
# 为准（>256KB 时 curl 达样本量即止）；回 416（本体小于样本量）
# 按失败处理——release 本体恒为 MB 级，416 视为异常。
probe_throughput_rate_ok() {
  local metrics="$1" code size_download time_total rate
  code="${metrics%% *}"
  metrics="${metrics#* }"
  size_download="${metrics%% *}"
  time_total="${metrics##* }"
  [[ "$code" == "200" || "$code" == "206" ]] || return 1
  rate=$(awk -v s="$size_download" -v t="$time_total" 'BEGIN { if (t + 0 <= 0) exit 1; printf "%.1f", s / t / 1024 }') || return 1
  awk -v r="$rate" 'BEGIN { exit !(r + 0 >= 256) }'
}

# probe_route_throughput <路线前缀>：独占前的吞吐短测速（F1-01，
# 与 install.sh 面板源独占的 probe_panel_throughput 逐项同口径）。
# 经该路线对样本 URL 拉前 256KB（Range bytes=0-262143），
# --max-time 10 硬顶、计时求实际字节速率（KB/s）；达门槛 256KB/s
# 返回 0，否则（测速失败 / 样本不足 / 速率不达标）返回 1，调用方
# 不独占、并入排名——fail-safe 方向：测不出来就不许独占。
# 本会 404、直连永无独占；样本须是真实资产字节，JSON 本身太小
probe_route_throughput() {
  local prefix="$1"
  local sample_file metrics
  sample_file=$(mktemp) || return 1
  metrics=$(gh_curl "$prefix" -fsL -o "$sample_file" -w '%{http_code} %{size_download} %{time_total}' \
    --connect-timeout 5 --max-time 10 \
    -H 'Range: bytes=0-262143' \
    "$(route_url "$prefix" "https://github.com/${REPO}/releases/latest")" 2>/dev/null) || { rm -f "$sample_file"; return 1; }
  rm -f "$sample_file"
  probe_throughput_rate_ok "$metrics"
}

# routes_insert_slow_direct <直连实测延迟秒>：须在 rank_proxy_routes
# 之后调用。把慢直连按实测延迟插入已排名路线表（与 Go 侧口径一
# 致：慢直连不丢弃、按延迟参与排序；未判活代理无延迟值，直连排在
# 已判活段末尾、未判活段之前）。结果写入 DOWNLOAD_ROUTES，
# ROUTES_STAGE 置 2。
routes_insert_slow_direct() {
  local direct_latency="$1"
  DOWNLOAD_ROUTES=()
  local i lat inserted=0
  for i in "${!PROXY_RANKED[@]}"; do
    lat="${PROXY_RANKED_LATENCY[$i]:-}"
    if [[ "$inserted" == "0" ]] && { [[ -z "$lat" ]] || awk -v a="$direct_latency" -v b="$lat" 'BEGIN { exit !(a + 0 <= b + 0) }'; }; then
      DOWNLOAD_ROUTES+=("")
      inserted=1
    fi
    DOWNLOAD_ROUTES+=("${PROXY_RANKED[$i]}")
  done
  if [[ "$inserted" == "0" ]]; then
    DOWNLOAD_ROUTES+=("")
  fi
  ROUTES_STAGE=2
}

DOWNLOAD_ROUTES=()
ROUTES_STAGE=0

# ensure_download_routes：懒初始化路线表（只在真正下载/解析版本时
# 触发，纯本地操作不触网）。状态行走 stderr，避免污染 $(...) 捕获。
ensure_download_routes() {
  if [[ ${#DOWNLOAD_ROUTES[@]} -gt 0 ]]; then
    return 0
  fi
  case "$(route_mode)" in
    direct)
      DOWNLOAD_ROUTES=("")
      ROUTES_STAGE=2
      ;;
    override)
      DOWNLOAD_ROUTES=("$(normalize_proxy_prefix "$PROXY_URL")")
      ROUTES_STAGE=2
      ;;
    *)
      local direct_latency=""
      if direct_latency=$(probe_route ""); then
        if ! direct_latency_within_gate "$direct_latency"; then
          # L2-35（R5-FD，与 install.sh 的 L2-06 同族）：慢直连不得
          # 短路独占——按实测延迟并入代理排名，与 agent 侧 go-gost/x/internal/util/download/routes.go
          # 的 800ms 门同口径。旧实现对面板侧直连只判成败，一条
          # 「探针 2.9s」的慢直连也会被恒排首位。
          rank_proxy_routes
          routes_insert_slow_direct "$direct_latency"
          echo "🌐 GitHub 直连较慢（${direct_latency}s 超过 0.8s 门限），按测速排名选路（首选: ${DOWNLOAD_ROUTES[0]:-直连}）" >&2
        elif probe_route_throughput ""; then
          DOWNLOAD_ROUTES=("")
          ROUTES_STAGE=1
          echo "🌐 GitHub 下载路线: 直连" >&2
        else
          # F1-01：吞吐门（与 install.sh 面板源独占的 FIX2/D-01 同
          # 口径）——重定向延迟达标但本体吞吐 <256KB/s 的慢直连同
          # 样不得短路独占：面板资产在总预算内会被 10KB/s 级线路
          # 耗尽预算才改道。按实测延迟并入代理排名（与慢直连同
          # 法、不丢弃）。
          rank_proxy_routes
          routes_insert_slow_direct "$direct_latency"
          echo "🌐 GitHub 直连吞吐未达 256KB/s 独占门（延迟 ${direct_latency}s），按测速排名选路（首选: ${DOWNLOAD_ROUTES[0]:-直连}）" >&2
        fi
      else
        rank_proxy_routes
        DOWNLOAD_ROUTES=("${PROXY_RANKED[@]}" "")
        ROUTES_STAGE=2
        echo "🌐 GitHub 直连不通，按测速排名选用代理路线（首选: ${DOWNLOAD_ROUTES[0]}）" >&2
      fi
      ;;
  esac
}

# extend_download_routes：阶段 1（仅直连）路线全败时补测代理排名
# 并追加；有新增路线返回 0，否则返回 1。
extend_download_routes() {
  if [[ "$(route_mode)" == "builtin" && "$ROUTES_STAGE" == "1" ]]; then
    rank_proxy_routes
    DOWNLOAD_ROUTES+=("${PROXY_RANKED[@]}")
    ROUTES_STAGE=2
    return 0
  fi
  return 1
}

# R18-A1-09：预算 env 校验。${OVO_RESOLVE_BUDGET_SECONDS} /
# ${OVO_DOWNLOAD_BUDGET_SECONDS} 直接算进 $(( )) 时，写成 240s
# 会让算术求值报错、set -e 杀死整个安装脚本且无点名。本函数前置
# 校验、非法即点名失败（fail-closed），不静默回落缺省——回落会掩
# 盖运维的显式配置错误；缺省值由调用方 :- 给出。返回值以 10#
# 归一化（"0120" 按十进制 120 计，不掉进 $(( )) 的八进制陷阱）；
# 超过 18 位数字同样拒收（int64 算术已不可靠，当天写成这值本就
# 会在算术处炸掉，点名失败只比裸炸多一句根因）。0 合法——按 A1-01
# 口径 0 即预算耗尽（deadline 即现在，下载入口随即以“下载总预算”
# 点名失败），不得当非法拒掉。
panel_budget_seconds() {
  local raw="$1" name="$2"
  case "$raw" in
    ''|*[!0-9]*)
      echo "❌ $name 取值非法：\"${raw}\"，须为非负整数秒" >&2
      return 1
      ;;
  esac
  if (( ${#raw} > 18 )); then
    echo "❌ $name 取值非法：\"${raw}\"，位数超出算术安全范围" >&2
    return 1
  fi
  printf '%s' "$((10#$raw))"
}

resolve_latest_release_tag() {
  local effective_url tag api_tag latest_url tag_pattern

  # J-02: 渠道分流（与 Go 侧 releaseChannelFromTag / stableVersionPattern
  # 同口径），文法取自 release_tag_pattern（与 probe_route 共用同
  # 一出处，A1-04）。默认稳定渠道，永不解析出 beta；beta 须显式
  # VERSION 指定或切 dev/beta 渠道安装。
  tag_pattern=$(release_tag_pattern)

  latest_url="https://github.com/${REPO}/releases/latest"

  # 1.7.7：逐路线尝试（每条路线内先 API 法、后重定向法），首个解析
  # 出合格 tag 的路线即用；路线全败时按直选口径补测/续切一次。
  # L2-06③（R5-FD）：整轮总量上限（默认 120s，OVO_RESOLVE_BUDGET_SECONDS
  # 可调）——旧实现每路线重定向法 30s＋API 法 30s 串行，11 线路＋
  # extend 一轮可达 11 分钟以上且无上限。逐次尝试按剩余预算收紧
  # --max-time，耗尽即整轮失败返回。
  local resolve_budget
  resolve_budget=$(panel_budget_seconds "${OVO_RESOLVE_BUDGET_SECONDS:-120}" "OVO_RESOLVE_BUDGET_SECONDS") || return 1
  local resolve_deadline=$(( $(date +%s) + resolve_budget ))
  ensure_download_routes
  local prefix remain max_time
  while :; do
    for prefix in "${DOWNLOAD_ROUTES[@]}"; do
      remain=$(( resolve_deadline - $(date +%s) ))
      if (( remain <= 0 )); then
        echo "❌ 解析最新版本超时（总预算 ${OVO_RESOLVE_BUDGET_SECONDS:-120}s 已耗尽）" >&2
        return 1
      fi
      max_time=30
      if (( remain < max_time )); then max_time=$remain; fi
      api_tag=$(github_api_release_json "$prefix" latest "$max_time" 2>/dev/null | grep -m1 '"tag_name"' | sed -E 's/.*"tag_name"[[:space:]]*:[[:space:]]*"([^"]+)".*/\1/' || true)
      if [[ "$api_tag" =~ $tag_pattern ]]; then
        echo "$api_tag"
        return 0
      fi

      remain=$(( resolve_deadline - $(date +%s) ))
      if (( remain <= 0 )); then
        echo "❌ 解析最新版本超时（总预算 ${OVO_RESOLVE_BUDGET_SECONDS:-120}s 已耗尽）" >&2
        return 1
      fi
      max_time=30
      if (( remain < max_time )); then max_time=$remain; fi
      effective_url=$(gh_curl "$prefix" -fsSL -o /dev/null -w '%{url_effective}' -L --connect-timeout 5 --max-time "$max_time" "$(route_url "$prefix" "$latest_url")" 2>/dev/null || true)
      tag="${effective_url##*/}"
      # H-24: 无 Release 时 /releases/latest 会 302 到 /releases 索引页，
      # 此时解析出的是垃圾值 "releases" 而非版本号，必须按版本格式校验。
      if [[ "$tag" =~ $tag_pattern ]]; then
        echo "$tag"
        return 0
      fi
    done
    extend_download_routes || break
  done

  github_download_failure_hint
  return 1
}

# A1-03：显式版本格式校验——版本值随后被拼进下载 URL、镜像
# tag 与 compose 插值，未校验的 env 值可携路径穿越、空白或
# shell 片段进入全部拼接面。本校验守的是注入面，不是版本语
# 义：首字符须为字母或数字，其余仅含字母/数字/点/连字符——
# 穿越（../）、空白、;、$()、引号等形态一律拒绝；稳定版、显
# 式预发布（-rc/-beta，J-02 既定支持面）、带 v 前缀与开发哨
# 兵值（套件定版夹具的 v-test 为既定输入）都放行；v+数字在
# resolve_version / update_panel 归一化为裸 tag（M-2，仓库 tag
# 无 v 前缀），其余值原样通过，版本是否存在由下载/拉取环节
# fail-closed 回答。API 解析出的 tag 由
# 解析侧的渠道文法把关（release_tag_pattern），不在此列。
panel_validate_explicit_version() {
  [[ "$1" =~ ^[0-9A-Za-z][0-9A-Za-z.-]*$ ]] || return 1
  # R2-P2-11：边缘按规范文法（后端 kernelVersionPattern）对齐——
  # 禁 ".."、总长 ≤40；首字符与字符集本已与规范一致。install.sh
  # 的 version_value_format_ok 同律（其 ".." 本已在拒绝集内）。
  [[ "$1" != *".."* ]] || return 1
  (( ${#1} <= 40 )) || return 1
  return 0
}

# M-2：显式版本归一化——仓库 tag 全为裸数字，v 前缀只是写法习
# 惯；原样拼 URL 会得到 releases/download/v2.1.18/... 必然 404。
# 只剥 v+数字（如 v2.1.18 → 2.1.18），其余值（v-test 等哨兵值、
# 预发布后缀）原样通过。调用方在格式校验通过后、拼 URL 或镜像
# tag 前调用；resolve_version 与 update_panel 两入口同律。
panel_normalize_explicit_version() {
  if [[ "$1" =~ ^v[0-9] ]]; then
    echo "${1#v}"
  else
    echo "$1"
  fi
}

resolve_version() {
  local explicit="" explicit_source=""
  if [[ -n "${VERSION:-}" ]]; then
    explicit="$VERSION"
    explicit_source="VERSION"
  elif [[ -n "${OVO_VERSION:-}" ]]; then
    explicit="$OVO_VERSION"
    explicit_source="OVO_VERSION"
  elif [[ -n "${PINNED_VERSION:-}" ]]; then
    explicit="$PINNED_VERSION"
    explicit_source="PINNED_VERSION"
  fi
  if [[ -n "$explicit_source" ]]; then
    if ! panel_validate_explicit_version "$explicit"; then
      echo "❌ 环境变量 $explicit_source 指定的版本号格式非法：$explicit（须以字母或数字开头、仅含字母/数字/点/连字符，如 1.9.9 或 1.9.9-rc.1）" >&2
      return 1
    fi
    # M-2：显式值归一化（与 update_panel 第二入口同律），见
    # panel_normalize_explicit_version 头注。
    explicit="$(panel_normalize_explicit_version "$explicit")"
    echo "$explicit"
    return 0
  fi

  if resolve_latest_release_tag; then
    return 0
  fi

  echo "❌ 无法获取最新版本号。你可以手动指定版本，例如：VERSION=<版本号> ./panel_install.sh" >&2
  return 1
}

# A11-132-03: 点分数字版本比较（与 self_update_check 的防降级口径对齐）。
# 回显 -1/0/1 表示 a 小于/等于/大于 b；任一侧为空或含非数字段时不可比，
# 回显空并返回 1。防降级门不得直接据「不可比」放行（带粘连后缀的低版
# 本如 2.1.1-rc1 即由此绕过），一律经 panel_version_gate_cmp 判定。
panel_version_cmp() {
  local a="${1#v}" b="${2#v}"
  local -a pa pb
  local i n x y
  if [[ -z "$a" || -z "$b" ]]; then
    return 1
  fi
  IFS='.' read -ra pa <<< "$a"
  IFS='.' read -ra pb <<< "$b"
  n=${#pa[@]}
  if (( ${#pb[@]} > n )); then
    n=${#pb[@]}
  fi
  for (( i = 0; i < n; i++ )); do
    x="${pa[i]:-0}"
    y="${pb[i]:-0}"
    if ! [[ "$x" =~ ^[0-9]+$ && "$y" =~ ^[0-9]+$ ]]; then
      return 1
    fi
    if (( 10#$x < 10#$y )); then
      echo -1
      return 0
    fi
    if (( 10#$x > 10#$y )); then
      echo 1
      return 0
    fi
  done
  echo 0
}

# 防降级门判定（两脚本同实现，与 Go 面 compareVersions 对齐，
# A11-132-06）：在 panel_version_cmp 之外补 "dev" 定序——dev 为
# 最低版本（两侧同为 dev 判等、目标为 dev 判低、现行为 dev 判
# 高）；其余情形回显 panel_version_cmp 的结果，不可比时回显空。
# 调用方口径：两侧皆非空而回显空＝不可比，必须 fail-closed 拒
# 绝（旧 V-19 放行口径使带后缀的低版本可绕过防降级、与 Go 面
# 的严格口径分家，已废止）；现行版本为空（无从读到）时无从判
# 定降级，维持放行。
panel_version_gate_cmp() {
  local target="$1" current="$2"
  if [[ "$target" == "dev" && "$current" == "dev" ]]; then
    echo 0
    return 0
  fi
  if [[ "$target" == "dev" && -n "$current" ]]; then
    echo -1
    return 0
  fi
  if [[ "$current" == "dev" && -n "$target" ]]; then
    echo 1
    return 0
  fi
  panel_version_cmp "$target" "$current"
}

# 根据版本号设置 compose 下载地址（1.7.7：只存 canonical 地址，
# 路线前缀在 download_verified_routed 实际下载时按路线表拼）
set_compose_urls_by_version() {
  local version="$1"
  DOCKER_COMPOSEV4_URL="https://github.com/${REPO}/releases/download/${version}/docker-compose-v4.yml"
  DOCKER_COMPOSEV6_URL="https://github.com/${REPO}/releases/download/${version}/docker-compose-v6.yml"
}

ensure_compose_urls_initialized() {
  if [[ -n "${DOCKER_COMPOSEV4_URL:-}" && -n "${DOCKER_COMPOSEV6_URL:-}" ]]; then
    return 0
  fi

  RESOLVED_VERSION=$(resolve_version) || return 1
  set_compose_urls_by_version "$RESOLVED_VERSION"
}



# 根据IPv6支持情况选择docker-compose URL
get_docker_compose_url() {
  if check_ipv6_support > /dev/null 2>&1; then
    echo "$DOCKER_COMPOSEV6_URL"
  else
    echo "$DOCKER_COMPOSEV4_URL"
  fi
}

# 检查 docker-compose 或 docker compose 命令。
# 默认（安装路径）：未安装则自动安装；且命令在场之外还要验守护进程
# 可达（R7-02，见函数尾）。
# noinstall（更新/迁移/卸载路径）：未检测到 Docker 时直接返回失败——没有
# Docker 就不可能有容器化的面板部署，绝不为这些操作反向安装 Docker。
check_docker() {
  local noinstall="${1:-}"
  # OPEN-14（与 R18-A1-01 同根的 v1 偏好）：docker compose v2（插件
  # 形态）优先于已 EOL 的 docker-compose v1——两者都在场时旧实现先
  # 认 v1；v1 只作 v2 不可用时的回退（v2 插件缺失但 v1 二进制在场）。
  if command -v docker &> /dev/null && docker compose version &> /dev/null; then
    DOCKER_CMD="docker compose"
  elif command -v docker-compose &> /dev/null; then
    DOCKER_CMD="docker-compose"
  elif command -v docker &> /dev/null; then
    echo "错误：检测到 docker，但不支持 'docker compose' 命令。请安装 docker-compose 或更新 docker 版本。"
    exit 1
  elif [[ "$noinstall" == "noinstall" ]]; then
    return 1
  else
    echo "⚠️  未检测到 Docker，正在自动安装..."
    install_docker || {
      echo "错误：Docker 自动安装失败，请手动安装后重试。"
      echo "  手动安装（与自动安装同口径：先下载、校验 sha256 再执行；pin 值为当前生效值，切勿直接 curl|sh）："
      echo "    curl -fsSL https://get.docker.com -o /tmp/get-docker.sh && echo \"${OVO_DOCKER_INSTALL_SHA256:-$DOCKER_INSTALL_SCRIPT_SHA256}  /tmp/get-docker.sh\" | sha256sum -c - && sh /tmp/get-docker.sh"
      exit 1
    }
    # 安装后重新检测
    if command -v docker &> /dev/null && docker compose version &> /dev/null; then
      DOCKER_CMD="docker compose"
    elif command -v docker-compose &> /dev/null; then
      DOCKER_CMD="docker-compose"
    else
      echo "错误：Docker 安装后仍无法使用，请检查安装日志。"
      exit 1
    fi
  fi
  # R7-02: 安装路径上「检测到命令」不等于 Docker 可用——CLI 与 compose
  # 子命令在场时守护进程可能根本没起（兜底装后未启 daemon、或存量安
  # 装的 daemon 被停）。在此以 docker info（与 docker_ipv6_usable 同
  # 一探活口径）判 daemon 可达，不可达即点名失败，不许以「已安装」
  # 放行到 install_panel 的 up＋90 秒健康等待、以误导性根因收场。
  # noinstall 路径不查：其 compose 操作会在首个命令处直接吃到 docker
  # 自己的 daemon 报错、根因不被掩盖，卸载也不应被 daemon 状态卡死。
  if [[ "$noinstall" != "noinstall" ]] && command -v docker &> /dev/null; then
    if ! docker info &> /dev/null; then
      echo "错误：Docker 已安装但守护进程（daemon）不可达，容器操作无法执行。"
      echo "  请先启动 Docker 服务后重试：systemd 发行版执行 systemctl enable --now docker；Alpine 执行 rc-service docker start。"
      exit 1
    fi
  fi
  echo "检测到 Docker 命令：$DOCKER_CMD"
}

# F-050: Docker 官方安装脚本的 pin 校验值（get.docker.com 脚本，
# 2026-12-06 实测抓取计算；官方脚本变更后须人工更新此值，或等
# 每周定时 CI（docker-pin-freshness.yml）报红后更新）。旧实现
# curl|sh 不经任何校验以 root 执行，与本文件对自家资产的 fail-closed
# 标准双标。现改为：下载到临时文件 → sha256 与 pin 值比对 → 通过才
# 执行；校验不过/无校验值/缺 sha256sum 一律不执行，回退系统包管理器
# 签名通道。阿里云镜像脚本暂无可信 pin 值（其 URL 2026-10-21 实测
# 404），默认不执行；确需使用时经 OVO_DOCKER_INSTALL_SHA256 显式
# 提供该来源脚本的 sha256（该变量对两个来源都可覆盖 pin 值）。
DOCKER_INSTALL_SCRIPT_SHA256="c9e2607b313b7a208027fa225b9d0454e72c9ff4cd0e2c5f7a9edd8eb6a890e4"

run_verified_installer_script() {
  local url="$1"
  local expected="$2"
  # A-R1-02：第三参为值来源（builtin | override，缺省 builtin）。
  # 失配提示须按来源分别指路——覆盖值生效时再称“内置 pin 过期、
  # 更新脚本中的 DOCKER_INSTALL_SCRIPT_SHA256”，用户改了内置 pin
  # 也救不了下次运行（覆盖值照旧失配）。只改措辞与参数传递，
  # 校验逻辑不变。
  local pin_source="${3:-builtin}"
  if [[ -z "$expected" ]]; then
    echo "⚠️ 未配置该来源的脚本校验值，跳过脚本安装: $url"
    return 1
  fi
  if ! command -v sha256sum >/dev/null 2>&1; then
    echo "⚠️ 缺少 sha256sum，无法校验安装脚本，跳过脚本安装: $url"
    return 1
  fi
  local tmp actual rc
  tmp=$(mktemp) || return 1
  # R18-A1-03：与 download_verified 同套看门狗（L2-11 口径）——旧实
  # 现 --max-time 120 只管单次尝试，--retry 2 可把一腿拖到约 364s，
  # 注释「总界取 120s」与实现不符。现拼 panel_retry_max_args 120
  # 生成的 --retry-max-time 120（curl <7.66 时自动回退为空组），
  # 单次 120s、重试总计 120s。
  local -a retry_max_args=()
  mapfile -t retry_max_args < <(panel_retry_max_args 120)
  if ! curl -fsSL --retry 2 --retry-delay 2 --connect-timeout 10 --speed-limit 1024 --speed-time 30 --max-time 120 "${retry_max_args[@]}" "$url" -o "$tmp"; then
    rm -f "$tmp"
    echo "⚠️ 安装脚本下载失败: $url"
    return 1
  fi
  actual=$(sha256sum "$tmp" | awk '{print $1}')
  if [[ "$actual" != "$expected" ]]; then
    rm -f "$tmp"
    if [[ "$pin_source" == "override" ]]; then
      echo "❌ 安装脚本校验失败（期望 $expected（覆盖值，来自 OVO_DOCKER_INSTALL_SHA256），实际 $actual），拒绝执行: $url"
      echo "   可能原因：官方脚本已更新、覆盖值过期（上游随时可变）。请重新抓取最新 pin 值并更新 OVO_DOCKER_INSTALL_SHA256："
    else
      echo "❌ 安装脚本校验失败（期望 $expected（内置 pin），实际 $actual），拒绝执行: $url"
      echo "   可能原因：官方脚本已更新、内置 pin 值过期（上游随时可变）。请重新抓取最新 pin 值并更新脚本中的 DOCKER_INSTALL_SCRIPT_SHA256："
    fi
    echo "   curl -fsSL $url | sha256sum"
    return 1
  fi
  echo "✅ 安装脚本校验通过: $url"
  sh "$tmp"
  rc=$?
  rm -f "$tmp"
  return $rc
}

# R7-02: 「装好」的口径是守护进程可用、不只是包装上。包管理器兜底
# 三支此前装完即返回成功：dnf/yum、apk 按发行惯例装包不自启服务，
# 装后复检又只验 CLI，daemon 不在的「成功」一路走到面板首装的健康
# 检查、空等 90 秒才以误导性根因收场。启动动作在此单点收口，官方
# 脚本路径与兜底三支共用：systemd 发行版 enable --now（已在运行时
# 幂等无副作用；Debian 的 docker.io 本由包脚本在 systemd 下自启，
# 显式再启同属无害）；Alpine 传 openrc——rc-update 入默认运行级＋
# rc-service 启动（与 install.sh 的 OpenRC 服务惯例一致）。
start_docker_daemon() {
  if [ "${1:-}" = "openrc" ]; then
    rc-update add docker default 2>/dev/null || true
    rc-service docker start 2>/dev/null || true
  else
    systemctl enable --now docker 2>/dev/null || service docker start 2>/dev/null || true
  fi
}

# 自动安装 Docker（支持 Debian/Ubuntu、RHEL 系、Alpine）
install_docker() {
  echo "🔧 正在安装 Docker..."

  # 优先使用官方一键脚本（自动识别发行版，经 F-050 pin 校验后才执行）
  # 国内服务器可设置 DOCKER_MIRROR=aliyun 使用阿里云镜像加速
  local docker_url="https://get.docker.com"
  local docker_script_sha="$DOCKER_INSTALL_SCRIPT_SHA256"
  local docker_script_sha_source="builtin"
  if [ "${DOCKER_MIRROR:-}" = "aliyun" ]; then
    docker_url="https://mirrors.aliyun.com/docker-ce/linux/docker-install.sh"
    docker_script_sha=""
  fi
  # A-R1-02：覆盖值生效时把来源一并传给校验函数，失配提示按来源
  # 分别指路（值本身仍是同一条赋值，校验逻辑不变）。
  if [ -n "${OVO_DOCKER_INSTALL_SHA256:-}" ]; then
    docker_script_sha="$OVO_DOCKER_INSTALL_SHA256"
    docker_script_sha_source="override"
  fi

  if command -v curl &> /dev/null; then
    if run_verified_installer_script "$docker_url" "$docker_script_sha" "$docker_script_sha_source"; then
      echo "✅ Docker 安装完成"
      # 启动并设置开机自启
      start_docker_daemon
      return 0
    fi
  fi

  echo "官方脚本安装失败或未通过校验，尝试系统包管理器..."
  # R6-01: 兜底包名必须真实可得。旧实现 Debian 支装 docker-compose-
  # plugin、RHEL 支装 docker＋docker-compose-plugin——这些包名只在
  # Docker 官方源里、发行版默认源不提供，apt/dnf 对无法定位的包整
  # 条命令失败，连同支的引擎本体也装不上，兜底必然失败。现口径：
  # Debian/Ubuntu 用发行源内的 docker.io＋docker-compose-v2（旧发
  # 行版只有 v1 包名 docker-compose 时退到它；两个包名提供的都是
  # docker-compose 二进制，check_docker 先认 docker compose 子命令、
  # 再认 docker-compose（OPEN-14），两形态都可被检出）；RHEL 系默认源既无
  # 引擎也无插件，先落 Docker 官方 yum 源（repo 文件自带
  # gpgcheck=1、包经 Docker 发布密钥验签）再装官方包名。装后还须
  # 启动守护进程才算装好，见 start_docker_daemon（R7-02）。
  if [ -f /etc/debian_version ]; then
    apt-get update && { apt-get install -y docker.io docker-compose-v2 || apt-get install -y docker.io docker-compose; } && { start_docker_daemon; return 0; }
  elif [ -f /etc/redhat-release ]; then
    if command -v dnf &> /dev/null; then
      dnf install -y dnf-plugins-core && \
        dnf config-manager --add-repo https://download.docker.com/linux/centos/docker-ce.repo && \
        dnf install -y docker-ce docker-ce-cli containerd.io docker-compose-plugin && { start_docker_daemon; return 0; }
    else
      yum install -y yum-utils && \
        yum-config-manager --add-repo https://download.docker.com/linux/centos/docker-ce.repo && \
        yum install -y docker-ce docker-ce-cli containerd.io docker-compose-plugin && { start_docker_daemon; return 0; }
    fi
  elif [ -f /etc/alpine-release ]; then
    # R18-A1-01: 现行 Alpine 已无 docker-compose（v1）包，旧写法
    # apk 整条事务失败、连 docker 本体都装不上。docker-cli-compose
    #（v2 插件，自 Alpine 3.15 起在 community）优先，旧包名兜底。
    { apk add --no-cache docker docker-cli-compose || apk add --no-cache docker docker-compose; } && { start_docker_daemon openrc; return 0; }
  fi

  return 1
}

# 检测系统是否支持 IPv6
check_ipv6_support() {
  echo "🔍 检测 IPv6 支持..."

  # 检查是否有 IPv6 地址（排除 link-local 地址）
  if ip -6 addr show | grep -v "scope link" | grep -q "inet6"; then
    echo "✅ 检测到系统支持 IPv6"
    return 0
  elif ifconfig 2>/dev/null | grep -v "fe80:" | grep -q "inet6"; then
    echo "✅ 检测到系统支持 IPv6"
    return 0
  else
    echo "⚠️ 未检测到 IPv6 支持"
    return 1
  fi
}



# 配置 Docker 启用 IPv6
configure_docker_ipv6() {
  echo "🔧 配置 Docker IPv6 支持..."

  # 检查操作系统类型
  OS_TYPE=$(uname -s)

  if [[ "$OS_TYPE" == "Darwin" ]]; then
    # R2-C4-01：macOS 上 Docker Desktop 不默认启用 IPv6（默认
    # bridge 的 EnableIPv6 为 false），且 daemon.json 不在宿主机
    # 上生效——不得凭平台假定印 ✅。以 docker_ipv6_usable 实测
    # 为准：可用才印 ✅，否则如实点名并返回非 0，由调用方降级 v4。
    if docker_ipv6_usable; then
      echo "✅ macOS Docker Desktop IPv6 已验证可用"
      return 0
    fi
    echo "⚠️ macOS Docker Desktop 未启用 IPv6（默认 bridge 未开启 IPv6），将按 IPv4 部署；如需 IPv6，请在 Docker Desktop 设置中启用后重跑"
    return 1
  fi

  # Docker daemon 配置文件路径
  DOCKER_CONFIG="/etc/docker/daemon.json"

  # 检查是否需要 sudo
  if [[ $EUID -ne 0 ]]; then
    SUDO_CMD="sudo"
  else
    SUDO_CMD=""
  fi

  # 检查 Docker 配置文件
  if [ -f "$DOCKER_CONFIG" ]; then
    # R2-C4-01：只查键名不查值是假回执——"ipv6": false 同样命中。
    # 与写路径同口径查值：true 才算已配置；false/缺失都走更新路径。
    if grep -q '"ipv6"[[:space:]]*:[[:space:]]*true' "$DOCKER_CONFIG"; then
      echo "✅ Docker 已配置 IPv6 支持"
    else
      echo "📝 更新 Docker 配置以启用 IPv6..."
      # 备份原配置
      $SUDO_CMD cp "$DOCKER_CONFIG" "${DOCKER_CONFIG}.backup"

      # 使用 jq 或 sed 添加 IPv6 配置
      if command -v jq &> /dev/null; then
        # A1-06：临时文件用 mktemp 落在目标同目录 /etc/docker——
        # 旧实现写死 /tmp/daemon.json：共享 /tmp 的可预测路径可
        # 被预植符号链接/抢占（mv 以 root 跟随写入任意文件），
        # 且重定向与 mv 的权限面不一致。同目录 mktemp 兼得不可
        # 预测与 rename 原子替换；落盘后先以 jq -e 复验完整
        # JSON 再替换（管道中途失败只会留下截断文件，复验不过
        # 即放弃、原配置不动），失败清临时文件。
        local daemon_tmp=""
        daemon_tmp=$($SUDO_CMD mktemp /etc/docker/.daemon.json.XXXXXX) || return 1
        if $SUDO_CMD jq '. + {"ipv6": true, "fixed-cidr-v6": "fd00::/80"}' "$DOCKER_CONFIG" | $SUDO_CMD tee "$daemon_tmp" > /dev/null \
          && $SUDO_CMD jq -e . "$daemon_tmp" > /dev/null 2>&1 \
          && $SUDO_CMD chmod 644 "$daemon_tmp"; then
          $SUDO_CMD mv "$daemon_tmp" "$DOCKER_CONFIG" || { $SUDO_CMD rm -f "$daemon_tmp"; return 1; }
        else
          $SUDO_CMD rm -f "$daemon_tmp"
          return 1
        fi
      else
        # 如果没有 jq，使用 sed。
        # R2-C4-01：已有 ipv6 键时必须就地改值，不得再插入一个重复
        # 键——JSON 重复键以后值为准，插入式写法会在 "ipv6": false
        # 后留一个 "ipv6": true，骗过下方写后 grep 校验（grep 只看
        # 首个命中），daemon 实际仍读到 false。无键时沿用 { 后插入。
        if grep -q '"ipv6"' "$DOCKER_CONFIG" 2>/dev/null; then
          $SUDO_CMD sed -i -E 's/"ipv6"[[:space:]]*:[[:space:]]*(true|false)/"ipv6": true/' "$DOCKER_CONFIG"
          if ! grep -q '"fixed-cidr-v6"' "$DOCKER_CONFIG" 2>/dev/null; then
            $SUDO_CMD sed -i 's/^{$/{\n  "fixed-cidr-v6": "fd00::\/80",/' "$DOCKER_CONFIG"
          fi
        else
          $SUDO_CMD sed -i 's/^{$/{\n  "ipv6": true,\n  "fixed-cidr-v6": "fd00::\/80",/' "$DOCKER_CONFIG"
        fi
        # AUDIT-R1 (SCR-009): 该正则只匹配"整行仅为 {" 的多行 JSON；单行压缩
        # JSON 无匹配时 sed 静默无操作但退出码为 0。写后由下方统一校验兜底。
      fi

      # F-052: 写后校验（jq 与 sed 两条路径都过这里）：配置里没有
      # "ipv6": true 就算失败并返回非 0，让安装路径据此降级 v4，
      # 不再带着未生效的配置按 v6 继续（旧行为只告警）。
      if ! $SUDO_CMD grep -q '"ipv6"[[:space:]]*:[[:space:]]*true' "$DOCKER_CONFIG" 2>/dev/null; then
        echo "❌ IPv6 配置写入失败，请手动在 $DOCKER_CONFIG 添加 \"ipv6\": true 后重试"
        return 1
      fi

      echo "🔄 重启 Docker 服务..."
      restart_docker_checked || return 1
      sleep 5
    fi
  else
    # 创建新的配置文件
    echo "📝 创建 Docker 配置文件..."
    $SUDO_CMD mkdir -p /etc/docker
    echo '{
  "ipv6": true,
  "fixed-cidr-v6": "fd00::/80"
}' | $SUDO_CMD tee "$DOCKER_CONFIG" > /dev/null

    # R2-C4-01：新建路径与更新路径同口径写后校验（F-052）——落盘
    # 未含 "ipv6": true 即失败，不带着未生效的配置继续。
    if ! $SUDO_CMD grep -q '"ipv6"[[:space:]]*:[[:space:]]*true' "$DOCKER_CONFIG" 2>/dev/null; then
      echo "❌ IPv6 配置写入失败，请手动在 $DOCKER_CONFIG 添加 \"ipv6\": true 后重试"
      return 1
    fi

    echo "🔄 重启 Docker 服务..."
    restart_docker_checked || return 1
    sleep 5
  fi
}

# F-052: 重启 Docker 并检查结果。重启失败/无可用重启方式时返回非 0，
# 让调用方能据此降级，而不是带着未生效的配置继续。
restart_docker_checked() {
  : "${SUDO_CMD:=}"
  if command -v systemctl &> /dev/null; then
    $SUDO_CMD systemctl restart docker
  elif command -v service &> /dev/null; then
    $SUDO_CMD service docker restart
  else
    echo "⚠️ 未找到 systemctl/service，无法自动重启 Docker，请手动重启后重试"
    return 1
  fi
}

# F-052: 验证 Docker IPv6 是否真的可用：daemon 可达且默认 bridge 网络
# 启用了 IPv6。主机有 IPv6 地址不等于 Docker 能建 v6 网络（daemon 未
# 启用、重启失败都会让 v6 compose 在建网一步才炸），选版前先证实。
docker_ipv6_usable() {
  docker info >/dev/null 2>&1 || return 1
  local bridge_v6
  bridge_v6=$(docker network inspect bridge --format '{{.EnableIPv6}}' 2>/dev/null || echo "")
  [[ "$bridge_v6" == "true" ]]
}

# R4B11-001: 抽出 Caddyfile 中「指定域名站点块之外」的全部内容，供菜单 5
# 保留式重写：其他站点块（含菜单 6 追加的订阅前置块）、全局选项块与块外
# 行（注释/import 等）逐字保留，剔除地址命中 domain 的站点块（支持与
# 菜单 6 幂等检查相同的多地址行与 scheme/端口写法）；命中块若与其它地
# 址共享块头，只剔该地址、其余整块保留（A2-05）。按花括号深度切块，
# 结构不完整的尾部内容按保留处理，宁可多留不可误删。
caddyfile_without_site() {
  local file="$1" domain="$2"
  awk -v d="$domain" '
    BEGIN { dl = tolower(d) }
    function flush_block(   line, n, parts, i, cmp, keep, kept, keptn, newheader, bracepos, tail, body) {
      if (buf == "") return
      keep = 1
      if (first != "{") {
        line = first
        # 块头只取首个 { 之前的地址段：单行块（如
        # `a.com { reverse_proxy ... }`）的 { 之后是块体不是地
        # 址——旧实现只剥行尾 { ，单行块的 reverse_proxy/端口/}
        # 被当作保留地址、重建出垃圾块头。
        sub(/\{.*$/, "", line)
        n = split(line, parts, /[[:space:],]+/)
        keptn = 0
        for (i = 1; i <= n; i++) {
          if (parts[i] == "") continue
          cmp = parts[i]
          sub(/^https?:\/\//, "", cmp)
          sub(/:[0-9]+$/, "", cmp)
          # L2-31（R5-FD）：域名比较大小写不敏感（DNS 本就不分大小
          # 写）——旧实现字节比较，已存小写时输入大写会漏判、把同
          # 一站点块再写一份。
          if (tolower(cmp) == dl) keep = 0; else { keptn++; kept[keptn] = parts[i] }
        }
        if (!keep && keptn > 0) {
          # A2-05：共享块只剔目标地址、其余整块保留——旧实现任一
          # 地址命中即丢整块，共享块头里其他域名（如用户手动与面
          # 板域名同块的 sub 子域）的站点被静默删除、回执却称其
          # 他站点已保留。现以剩余地址重建块头（`{` 起的同行尾部
          # 逐字保留，兼容一行块），块体不动，并向 stderr 点名
          # （stdout 是纯内容流，不得混入通告）。
          newheader = kept[1]
          for (i = 2; i <= keptn; i++) newheader = newheader ", " kept[i]
          bracepos = index(first, "{")
          tail = (bracepos > 0) ? substr(first, bracepos) : "{"
          body = substr(buf, length(first) + 2)
          printf "%s %s\n%s", newheader, tail, body
          printf "ℹ️ 站点块与下列地址共享同一块头，已仅剔除 %s 并保留其余地址（%s）的整块配置\n", d, newheader > "/dev/stderr"
          buf = ""
          return
        }
      }
      if (keep) printf "%s", buf
      buf = ""
    }
    {
      line = $0
      tmp = line; opens = gsub(/\{/, "{", tmp)
      tmp = line; closes = gsub(/\}/, "}", tmp)
      if (!inblock) {
        if (opens > 0) {
          first = line; buf = line "\n"; depth = opens - closes
          if (depth <= 0) flush_block(); else inblock = 1
        } else {
          print line
        }
      } else {
        buf = buf line "\n"
        depth += opens - closes
        if (depth <= 0) { flush_block(); inblock = 0 }
      }
    }
    END { if (inblock) printf "%s", buf }
  ' "$file"
}

# KR9-008-GLOBAL：把 Caddyfile 内容按「全局选项块 / 其余内容」切分
# （stdin 读，$1 写全局块、$2 写其余内容）。Caddy 要求无地址键的
# 全局块必须居文件首位；菜单 5 保留式重写时若把含全局块的保留内
# 容整体附在新站点块之后，validate 即报 global configuration
# must be first 而整单回滚。切分口径与 caddyfile_without_site
# 同 brace-depth：顶层块以首行第一个 `{` 之前的地址段判别——
# 地址段为空（首行即 `{` 起）即全局块；块外行（注释/空行）归其
# 余内容。多个全局块（如手写重复）全数归入全局侧，validate 仍
# 会按原规则失败回滚，不静默修掉。
caddyfile_split_global_block() {
  local global_out="$1" rest_out="$2"
  awk -v g="$global_out" -v r="$rest_out" '
    function flush_block(   dest) {
      if (buf == "") return
      dest = (first ~ /^[[:space:]]*\{/) ? g : r
      printf "%s", buf > dest
      buf = ""
    }
    {
      line = $0
      tmp = line; opens = gsub(/\{/, "{", tmp)
      tmp = line; closes = gsub(/\}/, "}", tmp)
      if (!inblock) {
        if (opens > 0) {
          first = line; buf = line "\n"; depth = opens - closes
          if (depth <= 0) flush_block(); else inblock = 1
        } else {
          print line > r
        }
      } else {
        buf = buf line "\n"
        depth += opens - closes
        if (depth <= 0) { flush_block(); inblock = 0 }
      }
    }
    END { if (inblock) flush_block() }
  '
}

# 抽出 Caddyfile 中「不反代到指定本机端口」的全部内容（卸载回收
# 用）：按站点块切分（与 caddyfile_without_site 同 brace-depth 口
# 径），块体内含 reverse_proxy 127.0.0.1:<port> 行的整块剔除、
# 命中块的块头行经 stderr 逐个点名；其余内容（其他站点块、全
# 局块、块外行）逐字保留。结构不完整的尾部内容按保留处理，宁
# 可多留不可误删。归属判据是反代目标端口而非域名：菜单 5/6 写
# 的面板块与订阅前置块都反代到本部署前端端口，同机共存的第二
# 套面板前端端口不同、不受影响。
caddyfile_without_panel_port_blocks() {
  local file="$1" port="$2"
  awk -v port="$port" '
    function flush_block(   i, hit) {
      if (buf == "") return
      hit = 0
      for (i = 1; i <= nlines; i++) {
        if (lines[i] ~ /^[[:space:]]*#/) continue
        if (lines[i] ~ ("(^|[[:space:]\{])reverse_proxy[[:space:]]+127\\.0\\.0\\.1:" port "([[:space:]]|$)")) hit = 1
      }
      if (hit) {
        printf "🧹 摘除站点块（反代 127.0.0.1:%s）: %s\n", port, first > "/dev/stderr"
      } else {
        printf "%s", buf
      }
      buf = ""; nlines = 0
    }
    {
      line = $0
      tmp = line; opens = gsub(/\{/, "{", tmp)
      tmp = line; closes = gsub(/\}/, "}", tmp)
      if (!inblock) {
        if (opens > 0) {
          first = line; buf = line "\n"; nlines = 1; lines[1] = line
          depth = opens - closes
          if (depth <= 0) flush_block(); else inblock = 1
        } else {
          print line
        }
      } else {
        buf = buf line "\n"; nlines++; lines[nlines] = line
        depth += opens - closes
        if (depth <= 0) { flush_block(); inblock = 0 }
      }
    }
    END { if (inblock) printf "%s", buf }
  ' "$file"
}

# 卸载时的 Caddy 回收（R2-P2-05）：菜单 5/6 的站点块此前只有追
# 加、没有移除面，面板卸载后陈旧块仍把域名反代到已删部署的端
# 口（502）。本函数按部署前端端口判归属整块摘除：先备份（沿菜
# 单 5/6 的 .bak.<ts>.<pid> 命名纪律）、候选内容先经 caddy
# validate（不过不落盘）、restart 或重启后未就活则回滚备份——
# 与菜单 5/6 的生效口径一致；任一步失败只告警点名、不阻断卸载
# 本体。摘除后文件为空时留一行注释占位（空文件无法被 caddy 加
# 具覆盖，默认即现行路径。Caddy 本体、官方源与 keyring、历史备
# 份均不在卸载回收集内（保留事项在本函数尾部与卸载回执点名）。
uninstall_caddy_panel_blocks() {
  local port="$1"
  local caddyfile="${CADDYFILE_PATH:-/etc/caddy/Caddyfile}"
  [[ -f "$caddyfile" ]] || return 0
  local stripped=""
  stripped=$(mktemp) || return 0
  if ! caddyfile_without_panel_port_blocks "$caddyfile" "$port" > "$stripped"; then
    rm -f "$stripped"
    echo "⚠️ Caddyfile 解析失败，面板站点块未摘除，请人工检查 $caddyfile 中反代 127.0.0.1:$port 的站点块"
    return 0
  fi
  if cmp -s "$stripped" "$caddyfile"; then
    rm -f "$stripped"
    echo "ℹ️ $caddyfile 中未发现反代到本部署端口 127.0.0.1:$port 的站点块，未做修改（如部署曾改过前端端口，请人工检查该文件）"
    return 0
  fi
  local caddyfile_bak="${caddyfile}.bak.$(date +%s).$$"
  if ! cp "$caddyfile" "$caddyfile_bak"; then
    rm -f "$stripped"
    echo "⚠️ Caddyfile 备份失败，面板站点块未摘除，请人工处理 $caddyfile"
    return 0
  fi
  echo "🗄️  已备份现有 Caddy 配置到 $caddyfile_bak"
  if ! grep -q '[^[:space:]]' "$stripped"; then
    printf '# OVO 面板已卸载：原站点块已随卸载摘除，本文件无剩余站点配置。\n' > "$stripped"
  fi
  if command -v caddy >/dev/null 2>&1; then
    if ! caddy validate --config "$stripped" >/dev/null 2>&1; then
      rm -f "$stripped"
      echo "⚠️ 摘除面板站点块后的 Caddy 配置校验失败，已保留原配置未改动（备份在 $caddyfile_bak），请人工处理 $caddyfile"
      return 0
    fi
  fi
  if ! cat "$stripped" > "$caddyfile"; then
    rm -f "$stripped"
    echo "⚠️ Caddyfile 写回失败，请人工处理（备份在 $caddyfile_bak）"
    return 0
  fi
  rm -f "$stripped"
  echo "🧹 已从 $caddyfile 摘除反代到本部署端口 127.0.0.1:$port 的面板站点块（域名见上）"
  if command -v systemctl >/dev/null 2>&1 && systemctl cat caddy >/dev/null 2>&1; then
    if ! systemctl restart caddy; then
      echo "⚠️ Caddy 重启失败，正在回滚到摘除前的配置..."
      if caddy_restore_backup "$caddyfile" "$caddyfile_bak"; then
        systemctl restart caddy || true
        echo "⚠️ Caddy 站点块摘除未生效（已回滚），请人工处理 $caddyfile"
      else
        echo "⚠️ Caddy 站点块摘除未生效且回滚复制未完成（见上 ⚠️ 行），请人工处理 $caddyfile"
      fi
      return 0
    fi
    if ! systemctl is-active --quiet caddy; then
      echo "⚠️ Caddy 重启后未处于运行状态，正在回滚到摘除前的配置..."
      if caddy_restore_backup "$caddyfile" "$caddyfile_bak"; then
        systemctl restart caddy || true
        echo "⚠️ Caddy 站点块摘除未生效（已回滚），请人工处理 $caddyfile"
      else
        echo "⚠️ Caddy 站点块摘除未生效且回滚复制未完成（见上 ⚠️ 行），请人工处理 $caddyfile"
      fi
      return 0
    fi
    echo "✅ Caddy 已重启，站点块摘除已生效"
  else
    echo "ℹ️ 未检测到 systemd 管理的 Caddy 服务，配置已更新，下次 Caddy 启动/重载时生效"
  fi
  echo "ℹ️ Caddyfile 历史备份（$caddyfile.bak.*，含其他站点的配置历史）未随卸载删除，确认无用后可人工清理"
  return 0
}

# 解析本部署的前端端口（卸载 Caddy 回收的归属判据）：读部署
# .env 的 FRONTEND_PORT，合法（纯数字 1-65535）才采，否则回退
# 菜单 5/6 的既定缺省 6366（与 resolve_caddy_frontend_port 的回
# 退口径一致，但卸载不做部署定位，只读给定 .env）。
panel_uninstall_frontend_port() {
  local env_file="$1" port=""
  if [[ -f "$env_file" ]]; then
    port=$(get_env_var_raw "FRONTEND_PORT" "$env_file" 2>/dev/null | tr -d ' \r\n\t' || true)
  fi
  if [[ "$port" =~ ^[0-9]+$ ]] && (( 10#$port >= 1 && 10#$port <= 65535 )); then
    printf '%s' "$port"
  else
    printf '6366'
  fi
}

# L2-29（R5-FD）：菜单 5/6 的系统前置检查——这两处菜单的 Caddy 安
# 装走 apt 体系、重启/判活硬编码 systemctl，系统兼容面远窄于同脚本
# install_docker 的 Debian/RHEL/Alpine 多发行版支持面。旧实现无任何
# 前置检查、失败点落在流程中段（菜单 6 此时已完成备份与追加，菜单
# 5 还会先动 apt 源）。写任何文件之前先 fail-fast 并点名受限面。
caddy_menu_prereqs() {
  if ! command -v systemctl >/dev/null 2>&1; then
    echo "❌ 本功能依赖 systemd（用 systemctl 重启/判活 Caddy），当前系统不支持，操作未执行（未修改任何文件）"
    echo "   请按 https://yhfc1775-maker.github.io/ovo/manual/index.html 在 Caddy 中手动添加该站点的反向代理配置"
    return 1
  fi
  return 0
}

# 仅菜单 5 在 Caddy 缺失、需要自动安装时调用（apt 体系限定）。
caddy_install_prereqs() {
  if ! command -v caddy >/dev/null 2>&1 && ! command -v apt-get >/dev/null 2>&1; then
    echo "❌ 未检测到 Caddy，且当前系统无 apt-get（本脚本仅支持在 Debian/Ubuntu 上自动安装 Caddy），操作未执行（未修改任何文件）"
    echo "   请先按发行版文档手动安装 Caddy 后重试"
    return 1
  fi
  return 0
}

# R6-03：菜单 5/6 的前端端口解析（原 SCR-003 两处同型候选链循环
# 的统一实现，两菜单共用）。旧实现候选链首项 ${PANEL_DEPLOY_DIR}/.env
# 在新进程中恒为空转（PANEL_DEPLOY_DIR 只有 resolve_panel_deployment
# 会设置、菜单 5/6 从不调用它），实际只剩 ./.env 一条有效候选：操
# 作者不在部署目录运行即全不中、无任何提示地按默认 6366 写
# Caddyfile 并报配置完成——同机共存的第二套面板改过前端端口时必
# 然写错且无从核对。现口径：
#   0) 调用方进程已预置 FRONTEND_PORT（环境变量/同进程前序步
#      骤）时先校验再采：合法（^[0-9]+$ 且 1-65535，与下方 .env
#      分支及安装/更新校验同口径）才直接采用；不合法则告警点名
#      并忽略预置值、续走下述定位＋候选链（R8-16：旧实现对此分
#      支零校验，abc/99999 亦静默采纳，可写出形如
#      reverse_proxy 127.0.0.1:abc 的坏块）；
#   1) 先按菜单 2/3 同口径做部署定位（resolve_panel_deployment 经
#      容器标签/显式目录定位、不依赖 cwd）。定位是只读取向：失败
#      不阻断本菜单，但必须撤销其半成品状态（PANEL_DEPLOY_DIR 与
#      已变更的 cwd），并落到第 3 步的显式告警，绝不带着未证实的
#      定位继续；
#   2) 再按 PANEL_DEPLOY_DIR → ./.env → /opt 两旧路径的候选链读
#      FRONTEND_PORT（合法端口才采，口径与旧循环一致）；
#   3) 仍未命中时显式告警并回退默认 6366（不得静默）；两菜单的
#      完成输出另打印实际反代端口供操作者核对（见各菜单成功块）。
resolve_caddy_frontend_port() {
  if [[ -n "${FRONTEND_PORT:-}" ]]; then
    # R8-16：预置值与其它三条端口来源同口径校验（正则＋范围，算术
    # 前 10# 强制十进制，同 get_config_params 口径）。合法才采；
    # 不合法告警点名后清掉预置、续走部署定位＋候选链，不静默采纳。
    if [[ "$FRONTEND_PORT" =~ ^[0-9]+$ ]] && (( 10#$FRONTEND_PORT >= 1 && 10#$FRONTEND_PORT <= 65535 )); then
      return 0
    fi
    echo "⚠️ 环境预置的 FRONTEND_PORT 不是有效端口（1-65535）：$FRONTEND_PORT，已忽略，改按部署 .env 解析"
    FRONTEND_PORT=""
  fi
  if [[ -z "${PANEL_DEPLOY_DIR:-}" ]]; then
    local _origin_dir="$PWD"
    if ! resolve_panel_deployment; then
      PANEL_DEPLOY_DIR=""
      cd "$_origin_dir" || true
      echo "⚠️ 部署定位未完成（见上方提示），改按候选路径查找部署 .env"
    fi
  fi
  local _env_file _port
  for _env_file in "${PANEL_DEPLOY_DIR:-}/.env" "./.env" "/opt/ovo-panel/.env" "/opt/flvx-panel/.env"; do
    [[ "$_env_file" == "/.env" ]] && continue
    # I-F1-05: 读值只剥空白、不剥引号，与更新面
    # validate_panel_update_environment 的原始读值统一判读——旧实
    # 现在此剥掉引号，引号包裹的 "7366" 被菜单面静默正常化采纳、
    # 却被更新面判「不是有效端口」终止更新，两面分歧。现两面同
    # 口径：引号包裹同为无效（菜单面点名后忽略该候选、更新面终止）。
    # 实现经 get_env_var_raw（R1-01-L2 后 get_env_var 已对齐
    # Compose 语义会剥引号，本严格面靠 raw 读面保住 I-F1-05 口径）。
    _port=$(get_env_var_raw "FRONTEND_PORT" "$_env_file" 2>/dev/null | tr -d ' \r\n\t' || true)
    if [[ "$_port" =~ ^[0-9]+$ ]] && (( 10#$_port >= 1 && 10#$_port <= 65535 )); then
      FRONTEND_PORT="$_port"
      echo "📁 从 $_env_file 读取前端端口：$FRONTEND_PORT"
      return 0
    fi
    if [[ -n "$_port" ]]; then
      echo "⚠️ $_env_file 中的 FRONTEND_PORT 不是有效端口（须为 1-65535 的纯数字，引号包裹同样无效）：$_port，已忽略该值"
    fi
  done
  FRONTEND_PORT=6366
  echo "⚠️ 未定位到部署 .env 或其中无 FRONTEND_PORT，将按默认前端端口 6366 生成反代配置"
  echo "   若本机面板的前端端口不是 6366（如同机共存的第二套面板改过端口），生成的配置会反代到无人监听的端口、站点打不开"
  echo "   修正方法：cd 到部署目录后重跑本菜单，或以 PANEL_DEPLOY_DIR=<部署目录> 指定部署目录后重试（自建镜像部署另需同时指定 PANEL_BACKEND_CONTAINER=<后端容器名>）"
}

# Caddyfile 回滚复制（菜单 5/6 共用）：备份存在则复制恢复、无备
# 份则删本次新写文件。复制失败必须点名并返回非 0——旧实现各失
# 败分支裸 cp 后照印「已回滚」，磁盘异常时坏配置留盘而回执称已
# 恢复，下次 Caddy 重启加载坏文件致站点中断。
caddy_restore_backup() {
  local caddyfile="$1" caddyfile_bak="$2"
  if [ -n "$caddyfile_bak" ]; then
    if cp "$caddyfile_bak" "$caddyfile"; then
      return 0
    fi
    echo "⚠️ 回滚复制失败：无法把 $caddyfile_bak 恢复为 $caddyfile，请手动执行 cp \"$caddyfile_bak\" \"$caddyfile\" 后重启 Caddy"
    return 1
  fi
  rm -f "$caddyfile"
}

# 配置域名反向代理（Caddy 自动 HTTPS）
setup_domain_proxy() {
  echo "🌐 配置域名反向代理"
  echo ""
  caddy_menu_prereqs || return 1
  read -p "请输入域名（如 panel.example.com）: " DOMAIN
  DOMAIN=$(echo "$DOMAIN" | tr -d ' \n\r\t')
  if [ -z "$DOMAIN" ]; then
    echo "❌ 域名不能为空"
    return 1
  fi
  # AUDIT-R1 (SCR-019): 动态证实 DOMAIN 中的 $()/反引号不构成命令注入
  #（heredoc 单遍展开），但非法字符串会原样写入 Caddyfile 导致 caddy
  # 重启失败。写文件前做字符集校验，非法输入直接拒绝。
  if [[ ! "$DOMAIN" =~ ^[A-Za-z0-9.*-]+$ ]]; then
    echo "❌ 域名含非法字符（仅允许字母/数字/./-/*）：$DOMAIN"
    return 1
  fi

  # 检查域名是否解析到本机
  echo "🔍 检查域名解析..."
  local resolved_ip resolved_ips
  resolved_ips=$(getent hosts "$DOMAIN" | awk '{print $1}' || true)
  resolved_ip=${resolved_ips%%$'\n'*}
  if [ -z "$resolved_ip" ]; then
    echo "⚠️  域名 $DOMAIN 未解析到任何 IP，请先配置 DNS 解析后再继续"
    read -p "仍要继续吗? (y/N): " _cont
    [[ "$_cont" =~ ^[Yy]$ ]] || return 1
  else
    # R6-04: 解析成功不等于指向本机。旧实现只要能解析就打 ✅ 并报
    # 配置完成，域名指到他人 IP 时同样绿灯——而 HTTPS 证书签发是
    # 异步的（HTTP-01 验证请求会打到那台机器上），签发失败不在本
    # 流程判据内，操作者拿到假成功信号。现与本机公网 IP 比对：
    # 解析集含本机公网 IP 才算指向本机；取不到本机公网 IP 时只陈
    # 述事实、不下结论；明确不含时按「未解析」同级处理（警告＋
    # 显式确认），不阻断但绝不再打 ✅。
    local _public_ip
    _public_ip=$(get_public_ip)
    if [[ "$_public_ip" == "服务器IP" ]]; then
      echo "ℹ️ 域名解析到: $resolved_ip（未能获取本机公网 IP，未能核对该解析是否指向本机，请自行确认）"
    elif grep -qx "$_public_ip" <<< "$resolved_ips"; then
      echo "✅ 域名解析到: $resolved_ip（已核对：解析指向本机）"
    else
      echo "⚠️  域名 $DOMAIN 解析到 $resolved_ip，与本机公网 IP $_public_ip 不一致——解析未指向本机"
      echo "   若继续，本菜单仍会写完配置并报完成，但 HTTPS 证书签发将失败（验证请求会打到 $resolved_ip 那台机器），本站点打不开"
      echo "   请先把该域名的 DNS 解析改到本机公网 IP $_public_ip 后再继续"
      read -p "仍要继续吗? (y/N): " _cont
      [[ "$_cont" =~ ^[Yy]$ ]] || return 1
    fi
  fi

  # 安装 Caddy（如未安装）。L2-29（R5-FD）：动 apt 源之前先过
  # apt 体系前置检查，非 Debian 系直接拒绝、不留半截源配置。
  caddy_install_prereqs || return 1
  if ! command -v caddy &> /dev/null; then
    echo "🔧 正在安装 Caddy..."
    apt-get install -y debian-keyring debian-archive-keyring apt-transport-https curl 2>/dev/null || true
    # F-050 变体（X1-407）：Caddy 官方源 GPG key 不再直灌 keyring——先落
    # 临时文件核对主指纹（65760C51…EA34，Caddy stable 发布密钥，
    # 2026-10-21 实测），不符即视为官方源不可用、走 Debian 仓库回退，
    # 避免用未核对的 key 当后续 apt 验签的信任锚。
    local caddy_key_tmp caddy_key_fp=""
    caddy_key_tmp=$(mktemp)
    # R2-01-02：官方源两抓取（本处 key 与下方源列表）此前无任何
    # 超时——连接停滞（TCP 已开、零字节）时菜单 5/6 无限挂死，
    # 设计好的 Debian 仓库回退只在「失败」时触发、停滞永不达。
    # 与 A1-02 同口径补看门狗四件，失败即走既有回退。
    if curl -1sLf --connect-timeout 10 --max-time 60 --speed-limit 1024 --speed-time 30 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' -o "$caddy_key_tmp" 2>/dev/null; then
      caddy_key_fp=$(gpg --show-keys --with-colons "$caddy_key_tmp" 2>/dev/null | awk -F: '/^fpr:/{print $10; exit}')
    fi
    if [[ "$caddy_key_fp" == "65760C51EDEA2017CEA2CA15155B6D79CA56EA34" ]] \
      && gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg "$caddy_key_tmp" 2>/dev/null; then
      echo "✅ Caddy 官方源 GPG key 指纹校验通过"
    else
      echo "❌ Caddy 官方源 GPG key 获取失败或指纹不符，尝试 Debian 仓库版本..."
      apt-get update && apt-get install -y caddy || {
        rm -f "$caddy_key_tmp"
        echo "❌ Caddy 安装失败"
        return 1
      }
    fi
    rm -f "$caddy_key_tmp"
    if ! command -v caddy &> /dev/null; then
      # R8-J-D: 源列表先落临时文件，下载成功且非空才移入持久路径——
      # 旧实现未检查结果、吞 stderr 的 curl 直通 tee 写目标文件，
      # 失败/半截内容落盘并在运行结束后留存，持续污染本机后续所有
      # apt 操作（与上方 GPG key 的临时文件处置同形）。
      local caddy_list_tmp
      caddy_list_tmp=$(mktemp)
      # 默认即现行路径。
      local caddy_list_path="${CADDY_LIST_PATH:-/etc/apt/sources.list.d/caddy-stable.list}"
      local caddy_list_written=""
      # R9-05: 落盘前验内容形态——R8-J-D 只收到「非空才落盘」，HTTP
      # 200 的截断体（半截 deb 行）仍照常落盘：apt 从此对全机操作
      # 报 Malformed entry、菜单失败路径又从不清理，坏列表长期污
      # 染宿主。现要求至少含一行完整的 deb 条目（deb [可选项]
      # <uri> <suite> <组件>），不合形态与下载失败同口径：不落盘、
      # 走现有软件源兜底。
      if curl -1sLf --connect-timeout 10 --max-time 60 --speed-limit 1024 --speed-time 30 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' -o "$caddy_list_tmp" 2>/dev/null && [[ -s "$caddy_list_tmp" ]] \
        && grep -Eq '^[[:space:]]*deb[[:space:]]+(\[[^]]*\][[:space:]]+)?[^[:space:]]+[[:space:]]+[^[:space:]]+[[:space:]]+[^[:space:]]+' "$caddy_list_tmp"; then
        if mv -f "$caddy_list_tmp" "$caddy_list_path" && chmod 644 "$caddy_list_path"; then
          caddy_list_written="$caddy_list_path"
        else
          rm -f "$caddy_list_tmp"
          echo "⚠️  Caddy 官方源列表写入 apt 源目录失败，未写入 apt 源文件，尝试使用现有软件源安装..."
        fi
      else
        rm -f "$caddy_list_tmp"
        echo "⚠️  Caddy 官方源列表下载失败或内容不完整（无完整的 deb 源条目），未写入 apt 源文件，尝试使用现有软件源安装..."
      fi
      apt-get update && apt-get install -y caddy || {
        # R9-05: 本次运行落盘的源列表若随即让安装失败，不得留盘
        # 持续污染本机后续全部 apt 操作——删除并点名（同函数
        # Caddyfile 失败路径的回滚口径）。
        if [[ -n "$caddy_list_written" ]]; then
          rm -f "$caddy_list_written"
          echo "❌ Caddy 安装失败，已删除本次写入的官方源列表 $caddy_list_written（避免坏源影响本机后续 apt 操作），请排查后重试"
        else
          echo "❌ Caddy 安装失败"
        fi
        return 1
      }
    fi
    echo "✅ Caddy 安装完成"
  else
    echo "✅ 检测到 Caddy 已安装"
  fi

  # 写 Caddyfile（用 127.0.0.1 避免 docker-proxy IPv6 转发问题）
  echo "📝 配置 Caddy..."
  local caddyfile="${CADDYFILE_PATH:-/etc/caddy/Caddyfile}"
  # AUDIT-R1 (SCR-018): caddy 手动二进制安装时 /etc/caddy 不存在，
  # 此处 cat 会 No such file or directory。先建目录（包管理器安装自带该目录，无害）。
  mkdir -p "$(dirname "$caddyfile")"
  # 备份已有配置（保留备份路径供下方 validate/restart 失败回滚使用）
  local caddyfile_bak=""
  if [ -f "$caddyfile" ]; then
    # A2-07：备份名带进程号唯一后缀——原秒级时间戳同秒再跑即覆
    # 盖前一份回滚源（菜单 6 同型一并改）。
    caddyfile_bak="${caddyfile}.bak.$(date +%s).$$"
    if ! cp "$caddyfile" "$caddyfile_bak"; then
      echo "❌ 备份现有 Caddy 配置失败，未改动 $caddyfile ，请处理后（查 df -h 的可用空间）重试"
      return 1
    fi
    echo "🗄️  已备份现有配置到 $caddyfile_bak"
  fi
  # AUDIT-R1 (SCR-003)＋R6-03: 菜单 5 是独立流程，不经过
  # get_config_params，FRONTEND_PORT 恒未设置。统一走
  # resolve_caddy_frontend_port：先部署定位、再读部署 .env 的实际
  # 前端端口，未命中显式告警后才回退 6366（旧两处同型循环已删除）。
  resolve_caddy_frontend_port
  # R4B11-001: 保留式写入。旧实现整文件覆盖，会静默抹掉菜单 6 已追加的
  # 订阅前置站点块（先 6 后 5 的运维序列下订阅前置随即失效、仅存于 .bak）。
  # 改为按站点块合并：先从刚备份的旧文件中抽出面板域名之外的全部内容，
  # 写完新的面板块后逐字附回，与菜单 6 的追加语义对齐。
  local preserved_blocks=""
  if [ -n "$caddyfile_bak" ]; then
    preserved_blocks=$(caddyfile_without_site "$caddyfile_bak" "$DOMAIN")
  fi
  # KR9-008-GLOBAL：保留内容里的全局选项块必须仍居文件首位——
  # 旧实现先写新站点块、再把保留内容整体附回文件尾，全局块落
  # 在站点块之后，validate 报 global configuration must be
  # first 而整单回滚。先把保留内容切成全局块与余部，写盘顺序改
  # 为全局块 → 新站点块 → 其余保留内容；无全局块时顺序与旧实
  # 现逐字一致。
  local preserved_global="" preserved_rest=""
  if [ -n "$preserved_blocks" ]; then
    local _global_tmp _rest_tmp
    _global_tmp=$(mktemp) || {
      echo "❌ 创建临时文件失败，正在恢复写入前的配置..."
      caddy_restore_backup "$caddyfile" "$caddyfile_bak" || true
      return 1
    }
    _rest_tmp=$(mktemp) || {
      rm -f "$_global_tmp"
      echo "❌ 创建临时文件失败，正在恢复写入前的配置..."
      caddy_restore_backup "$caddyfile" "$caddyfile_bak" || true
      return 1
    }
    printf '%s\n' "$preserved_blocks" | caddyfile_split_global_block "$_global_tmp" "$_rest_tmp"
    preserved_global=$(cat "$_global_tmp")
    preserved_rest=$(cat "$_rest_tmp")
    rm -f "$_global_tmp" "$_rest_tmp"
  fi
  if [ -n "$preserved_global" ]; then
    if ! printf '%s\n' "$preserved_global" > "$caddyfile"; then
      echo "❌ 写入 $caddyfile 失败，正在恢复写入前的配置..."
      caddy_restore_backup "$caddyfile" "$caddyfile_bak" || true
      return 1
    fi
  else
    if ! : > "$caddyfile"; then
      echo "❌ 写入 $caddyfile 失败，正在恢复写入前的配置..."
      caddy_restore_backup "$caddyfile" "$caddyfile_bak" || true
      return 1
    fi
  fi
  if ! cat >> "$caddyfile" <<EOF
$DOMAIN {
    reverse_proxy 127.0.0.1:${FRONTEND_PORT:-6366}
    # ?secret= 查询串里，Caddy 访问日志原样落盘即长效凭据落
    # 盘。站点块内启用过滤型访问日志，把 secret 查询参数从日
    # 志中删除（filter 编码器自 Caddy 2.5 起可用；老版本 Caddy
    # 会在下方 validate 环节明确失败并回滚，不会静默带病生
    # 效）。注：log 指令同时启用该站点的访问日志（JSON 输出
    # 到 Caddy 默认日志目标），这是本缓解的既定形态。
    # R18-B1-02：同删 pwd——sub_store 弃用 GET 窗口的口令走
    # ?pwd= 查询串（Sunset 2027-01-17），只删 secret 时口令
    # 明文进 Caddy 日志。
    log {
        format filter {
            wrap json
            fields {
                request>uri query {
                    delete secret
                    delete pwd
                }
            }
        }
    }
}
EOF
  then
    echo "❌ 写入 $caddyfile 失败，正在恢复写入前的配置..."
    caddy_restore_backup "$caddyfile" "$caddyfile_bak" || true
    return 1
  fi
  if [ -n "$preserved_rest" ]; then
    if ! printf '%s\n' "$preserved_rest" >> "$caddyfile"; then
      echo "❌ 附回原有站点块失败，正在恢复写入前的配置..."
      caddy_restore_backup "$caddyfile" "$caddyfile_bak" || true
      return 1
    fi
    echo "♻️ 已保留原配置中的其他站点块（订阅前置等配置不受本次修改影响）"
  elif [ -n "$preserved_global" ]; then
    echo "♻️ 已保留原配置中的其他站点块（订阅前置等配置不受本次修改影响）"
  fi

  # R4B11-002: 与菜单 6 同口径（SCR-020）先校验后生效：validate 不过即
  # 回滚备份且不 restart；restart 本身失败时不得被 set -e 在下方
  # is-active 检查之前吞掉——用 if 守卫接住返回码，失败即回滚坏文件、
  # 尝试以旧配置恢复服务，并落到日志指引分支。
  if command -v caddy &> /dev/null; then
    if ! caddy validate --config "$caddyfile" > /dev/null 2>&1; then
      if caddy_restore_backup "$caddyfile" "$caddyfile_bak"; then
        echo "❌ Caddy 配置校验失败，已回滚到 ${caddyfile_bak:-（删除本次新写文件）}，未做任何生效变更"
      else
        echo "❌ Caddy 配置校验失败且回滚复制未完成（见上 ⚠️ 行），未做任何生效变更"
      fi
      return 1
    fi
    echo "✅ Caddy 配置校验通过"
  fi

  if ! systemctl restart caddy; then
    echo "❌ Caddy 重启失败，正在回滚到之前的配置..."
    caddy_restore_backup "$caddyfile" "$caddyfile_bak" || true
    systemctl restart caddy || true
    echo "❌ Caddy 启动失败，请检查日志: journalctl -u caddy -n 50"
    return 1
  fi
  sleep 3

  if systemctl is-active --quiet caddy; then
    echo ""
    echo "🎉 域名配置完成"
    echo "🌐 访问地址: https://$DOMAIN"
    echo "🔌 实际反代端口: 127.0.0.1:${FRONTEND_PORT:-6366}（请核对与面板前端端口一致，不一致说明端口解析未命中部署 .env）"
    echo "📜 HTTPS 证书由 Caddy 自动申请和续期"
    echo ""
    echo "⚠️  重要：请在面板 → 网站配置 中将「面板后端地址」改为 https://$DOMAIN"
    echo "   否则节点无法通过域名回连面板"
  else
    # L2-28（R5-FD）：restart 返回 0 但 is-active 失败（服务起来又
    # 死）同样回滚——旧实现此分支只有日志指引，坏配置留盘、下次
    # 重启仍加载、面板站点持续不可用且无人提示文件已被改动。与
    # 上方 validate/restart 失败分支同口径：回滚备份并尝试以旧
    # 配置恢复服务。无备份（此前无 Caddyfile）时删除新写文件。
    echo "❌ Caddy 重启后未处于运行状态，正在回滚到之前的配置..."
    caddy_restore_backup "$caddyfile" "$caddyfile_bak" || true
    systemctl restart caddy || true
    echo "❌ Caddy 启动失败，请检查日志: journalctl -u caddy -n 50"
    return 1
  fi
}

# 配置订阅前置域名（Caddy 自动 HTTPS）：为订阅拉取另设一个前置域名，
# 与面板域名反代到同一前端端口，配合 Cloudflare 橙云承接订阅拉取，
# 绕开部分运营商对面板域名的阻断/烂路由。源站侧只是在现有 Caddyfile
# 上追加一个站点块（手工流程已在生产验证：追加→自动签证书→直连 200）。
# SCR-020: 与菜单 5 的整文件覆盖不同，本函数是追加语义：必须幂等
# （同名站点块已存在即拒绝重复追加）且先校验后生效（caddy validate
# 不过即回滚备份、不 restart），否则重复运行会写出同名站点块、坏配置
# 会在 restart 时连面板域名的反代一起打断。
setup_subscription_front_domain() {
  echo "🌐 配置订阅前置域名"
  echo ""
  caddy_menu_prereqs || return 1
  read -p "请输入订阅前置域名（如 sub.example.com）: " SUB_DOMAIN
  SUB_DOMAIN=$(echo "$SUB_DOMAIN" | tr -d ' \n\r\t')
  if [ -z "$SUB_DOMAIN" ]; then
    echo "❌ 域名不能为空"
    return 1
  fi
  # 字符集校验同 SCR-019：非法字符串会原样写入 Caddyfile 导致 caddy
  # 加载失败，写文件前直接拒绝。
  if [[ ! "$SUB_DOMAIN" =~ ^[A-Za-z0-9.*-]+$ ]]; then
    echo "❌ 域名含非法字符（仅允许字母/数字/./-/*）：$SUB_DOMAIN"
    return 1
  fi

  # 前置检查：前置域名复用面板的 Caddy 与前端端口，要求菜单 5 已跑过
  # 覆盖，默认即现行硬编码路径，菜单 5 与本函数共用同一钩子。
  local caddyfile="${CADDYFILE_PATH:-/etc/caddy/Caddyfile}"
  if [ ! -f "$caddyfile" ]; then
    echo "❌ 未找到 $caddyfile ，请先运行菜单 5「配置域名反向代理（自动 HTTPS）」后再配置订阅前置域名"
    return 1
  fi
  if ! awk '/\{[[:space:]]*$/ { line = $0; sub(/\{[[:space:]]*$/, "", line); if (line ~ /[^[:space:],]/) found = 1 } END { exit(found ? 0 : 1) }' "$caddyfile"; then
    echo "❌ $caddyfile 中未找到任何站点块，请先运行菜单 5「配置域名反向代理（自动 HTTPS）」"
    return 1
  fi
  # 幂等：输入域名已是任一站点块的地址（含面板域名本身、带 scheme/端口
  # 的写法）时拒绝重复追加。
  if awk -v d="$SUB_DOMAIN" 'BEGIN { dl = tolower(d) } /\{[[:space:]]*$/ { line = $0; sub(/\{[[:space:]]*$/, "", line); n = split(line, parts, /[[:space:],]+/); for (i = 1; i <= n; i++) { tok = parts[i]; sub(/^https?:\/\//, "", tok); sub(/:[0-9]+$/, "", tok); if (tolower(tok) == dl) found = 1 } } END { exit(found ? 0 : 1) }' "$caddyfile"; then
    echo "❌ 域名 $SUB_DOMAIN 已存在于 $caddyfile 的站点块中，请勿重复配置"
    return 1
  fi

  # 前端端口解析与菜单 5 完全一致（SCR-003＋R6-03）：统一走
  # resolve_caddy_frontend_port（先部署定位、再读部署 .env，未命
  # 中显式告警后才回退 6366；旧两处同型循环已删除）。
  resolve_caddy_frontend_port

  # 写前备份（命名沿用菜单 5），追加站点块而非整文件覆盖，原有站点
  # 块（面板域名等）逐字保留。
  echo "📝 配置 Caddy..."
  local caddyfile_bak="${caddyfile}.bak.$(date +%s).$$"
  if ! cp "$caddyfile" "$caddyfile_bak"; then
    echo "❌ 备份现有 Caddy 配置失败，未改动 $caddyfile ，请处理后（查 df -h 的可用空间）重试"
    return 1
  fi
  echo "🗄️  已备份现有配置到 $caddyfile_bak"
  if ! cat >> "$caddyfile" <<EOF
$SUB_DOMAIN {
    reverse_proxy 127.0.0.1:${FRONTEND_PORT:-6366}
    # R18-A2-12：与菜单 5 站点块同形（§9.6）——订阅前置域名反代
    # 到同一前端，面板 WS 握手可经该域名到达，secret 查询参数
    # 须同样从访问日志中删除（老版本 Caddy 会在下方 validate
    # 环节明确失败并回滚，不会静默带病生效）。
    # R18-B1-02：同删 pwd（与菜单 5 同口径，sub_store ?pwd=
    # 口令同样经此域名到达）。
    log {
        format filter {
            wrap json
            fields {
                request>uri query {
                    delete secret
                    delete pwd
                }
            }
        }
    }
}
EOF
  then
    echo "❌ 追加站点块到 $caddyfile 失败，正在回滚到之前的配置..."
    caddy_restore_backup "$caddyfile" "$caddyfile_bak" || true
    return 1
  fi
  # 落盘核验：下方 validate 对未追加的旧文件同样会通过，成功判据
  # 必须含新站点块头确实已在文件中——旧实现追加写失败（磁盘满
  # 等）时仍一路走到「🎉 配置完成」，前置域名实际未生效。
  if ! grep -Fxq "$SUB_DOMAIN {" "$caddyfile"; then
    echo "❌ 落盘核验失败：$caddyfile 中未找到新站点块「$SUB_DOMAIN {」，正在回滚到之前的配置..."
    caddy_restore_backup "$caddyfile" "$caddyfile_bak" || true
    return 1
  fi

  # SCR-020: 先校验后生效。validate 不过即回滚备份并退出，此时尚未
  # 时跳过校验，靠下方 restart + is-active 兜底（同菜单 5）。
  if command -v caddy &> /dev/null; then
    if ! caddy validate --config "$caddyfile" > /dev/null 2>&1; then
      if caddy_restore_backup "$caddyfile" "$caddyfile_bak"; then
        echo "❌ Caddy 配置校验失败，已回滚到 $caddyfile_bak ，未做任何生效变更"
      else
        echo "❌ Caddy 配置校验失败且回滚复制未完成（见上 ⚠️ 行），未做任何生效变更"
      fi
      return 1
    fi
    echo "✅ Caddy 配置校验通过"
  fi

  # R4B11-002: restart 失败不得被 set -e 在下方 is-active 检查之前吞掉
  # （原实现的日志指引分支在 restart 返回非 0 时永不可达）。用 if 守卫
  # 接住返回码，失败即回滚到追加前的备份、尝试以旧配置恢复服务，并
  # 落到日志指引分支——与上方 validate 失败回滚同口径。
  if ! systemctl restart caddy; then
    echo "❌ Caddy 重启失败，正在回滚到之前的配置..."
    caddy_restore_backup "$caddyfile" "$caddyfile_bak" || true
    systemctl restart caddy || true
    echo "❌ Caddy 启动失败，请检查日志: journalctl -u caddy -n 50"
    return 1
  fi
  sleep 3

  if systemctl is-active --quiet caddy; then
    echo ""
    echo "🎉 订阅前置域名配置完成"
    echo "🌐 前置地址: https://$SUB_DOMAIN"
    echo "🔌 实际反代端口: 127.0.0.1:${FRONTEND_PORT:-6366}（请核对与面板前端端口一致，不一致说明端口解析未命中部署 .env）"
    echo "📜 HTTPS 证书由 Caddy 自动申请和续期"
    echo ""
    echo "⚠️  后续步骤（缺一不可）："
    echo "   1）Cloudflare 加 A 记录：进入该域名 →「DNS」→「记录」→「添加记录」，类型选 A；"
    echo "      「名称」只填子域名部分（相对于托管区，如托管区为 example.com、前置域名为"
    echo "      sub.example.com 时填 sub）；IPv4 地址填本机公网 IP（与面板域名指向的 IP 相同）；"
    echo "      「代理状态」先关（仅 DNS、灰云），待 Caddy 证书签发完成（https://$SUB_DOMAIN 能打开）"
    echo "      后，再回到此处改为「已代理」（橙云）。"
    echo "      ⚠️ 前置域名必须是一级子域名（如 sub.example.com）：不要用二级子域名"
    echo "      （如 cloud.dy.example.com）——Cloudflare 免费版边缘证书只覆盖一级子域名，"
    echo "      二级子域名开橙云后证书与域名不匹配，客户端会报「证书无效/安全连接失败」。"
    echo "   2）Cloudflare 建缓存绕过规则：进入该域名 →「缓存」→「Cache Rules」→「创建规则」，"
    echo "      名称随意（如「订阅不缓存」）；匹配条件：字段选「URI 路径」，运算符选「通配符」、"
    echo "      值填 /api/v1/open_api/sub/*（或运算符选「以…开头」、值填 /api/v1/open_api/sub/ ，两者等效）；"
    echo "      下方「缓存资格」选「绕过缓存（Bypass cache）」，保存并部署，避免订阅内容被 CDN 缓存。"
    echo "      ⚠️ 千万不要选「URI 完整（完整 URL）」字段填这个路径：它按整条 URL 全串匹配、"
    echo "      永不命中，规则会静默失效。"
    echo "      可选收紧：再用 And 加一个「主机名 等于 $SUB_DOMAIN」的条件，把规则只作用于前置域名。"
    echo "   3）在面板里保存前置地址（以下四步缺一不可，漏了任何一步设置都不会生效）："
    echo "      ① 打开面板 → 左侧菜单进入「网站配置」页 → 找到「订阅前置地址」卡片；"
    echo "      ② 点卡片里的「添加前置地址」按钮——该卡片初始没有任何输入框，"
    echo "         必须先点这个按钮，页面上才会出现一行新的输入框；"
    echo "      ③ 在新出现的输入框中填入 https://$SUB_DOMAIN ：必须带 https:// 、"
    echo "         末尾不要斜杠、不要带任何路径；"
    echo "      ④ 点配置页上的「保存配置」按钮——只在输入框里填了内容、没点保存"
    echo "         是不会落库的，离开页面即丢失。保存成功后，订阅链接旁的地址"
    echo "         选择里应能看到 https://$SUB_DOMAIN ；看不到即未保存成功，请重做 ②–④。"
    echo "      完成后，订阅链接即可按该前置地址复制给用户。"
    echo "   4）自检：规则部署后，用任意可达网络执行"
    echo "      curl -sI <一条前置订阅链接> | grep -i cf-cache-status"
    echo "      显示 BYPASS 即缓存规则已生效；也可在拉不到订阅的网络下实拉一次订阅验证。"
  else
    # L2-28（R5-FD）：restart 返回 0 但 is-active 失败同样回滚追加
    # （同菜单 5 口径）——旧实现此分支只有日志指引，本次追加的坏
    # 配置会留盘、下次重启仍加载且无人提示文件已被改动。
    echo "❌ Caddy 重启后未处于运行状态，正在回滚到之前的配置..."
    caddy_restore_backup "$caddyfile" "$caddyfile_bak" || true
    systemctl restart caddy || true
    echo "❌ Caddy 启动失败，请检查日志: journalctl -u caddy -n 50"
    return 1
  fi
}

# 显示菜单
show_menu() {
  echo "==============================================="
  echo "          面板管理脚本"
  echo "==============================================="
  echo "请选择操作："
  echo "1. 安装面板"
  echo "2. 更新面板"
  echo "3. 卸载面板"
  echo "4. 迁移到 PostgreSQL"
  echo "5. 配置域名反向代理（自动 HTTPS）"
  echo "6. 配置订阅前置域名（自动 HTTPS）"
  echo "7. 退出"
  echo "==============================================="
}

generate_random() {
  # F-120: 16 字符（约 95 bit）对 JWT_SECRET/PG 口令余量偏薄，提升到 32
  # 字符（约 190 bit）。字符集不变（URL 安全，进 DATABASE_URL 无需转义）。
  # INT-01: 不再写 `tr -dc … </dev/urandom | head -c32`——head 收满 32
  # 字节先退、tr 向已关闭的管道继续写吃 SIGPIPE，pipefail 上下文里命令
  # 替换赋值返回 141 被 set -e 带走（套件 #162 确定性复现）。改为定量
  # 取字节：head 只当生产者、tr 读到 EOF 才退出，全程无早退读者；过滤
  # 后不足 32 字符则循环补取。
  local out="" chunk
  while [ "${#out}" -lt 32 ]; do
    chunk=$(head -c 64 /dev/urandom | LC_ALL=C tr -dc 'A-Za-z0-9')
    out="${out}${chunk}"
  done
  printf '%s' "${out:0:32}"
}

upsert_env_var() {
  local file="$1"
  local key="$2"
  local value="$3"
  local tmp_file

  # .env 是单行格式：值含真实换行/回车无从表示，落盘只会注入新行
  # 改写其他键——点名拒绝。旧实现还有第二条注入面：键值经 awk -v
  # 传入，awk 会解释其中的反斜杠转义，字面 \n 被写成真换行、
  # \t 写成真 TAB（读写两面口径分家：parse_env_file_value 对未引
  # 号值不做反斜杠展开，写回不保真，含此序列的口令会被静默改写
  # 并与 PG 卷已固化口令脱钩）。
  case "$value" in
    *$'\n'*|*$'\r'*)
      echo "❌ 写入 .env 失败：键 $key 的值含换行/回车，.env 单行格式无法表示，已拒绝写入" >&2
      return 1
      ;;
  esac

  tmp_file=$(mktemp) || return 1
  if [ -f "$file" ]; then
    # 键/值改经环境变量传入 awk（ENVIRON 不做任何转义处理、逐字
    # 保真）；键匹配与 get_env_var 读面同口径——取首个 = 前段、
    # 两侧空白裁剪后逐字相等（键不再当正则、行首空白键同样命
    # 中）；首个命中行替换、后续同键行丢弃（去重：读面后现胜出
    # 与 Compose 对重复键的取值曾因此分家）；未命中在末尾追加。
    if ! UPSERT_KEY="$key" UPSERT_VALUE="$value" awk '
      BEGIN { k = ENVIRON["UPSERT_KEY"]; v = ENVIRON["UPSERT_VALUE"]; found = 0 }
      {
        eq = index($0, "=")
        if (eq > 0) {
          rawkey = substr($0, 1, eq - 1)
          gsub(/^[ \t]+|[ \t]+$/, "", rawkey)
          if (rawkey == k) {
            if (!found) { print k "=" v; found = 1 }
            next
          }
        }
        print
      }
      END { if (!found) print k "=" v }
    ' "$file" > "$tmp_file"; then
      rm -f "$tmp_file"
      echo "❌ 写入 .env 失败：改写 $file 出错（键 $key），原文件未改动" >&2
      return 1
    fi
    chmod --reference="$file" "$tmp_file" 2>/dev/null || true
  else
    if ! printf '%s=%s\n' "$key" "$value" > "$tmp_file"; then
      rm -f "$tmp_file"
      echo "❌ 写入 .env 失败：无法创建临时文件（键 $key）" >&2
      return 1
    fi
  fi

  if ! mv "$tmp_file" "$file"; then
    rm -f "$tmp_file"
    echo "❌ 写入 .env 失败：无法把新内容移入 $file（键 $key），原文件未改动" >&2
    return 1
  fi
}

# 从不写该键、更新路径也只 upsert 版本键——Compose 透传恒为空，
# 只警告未落盘、不回显内容；写盘失败返回 1（调用方按 .env 写失
# 败中止，与其他落盘失败同口径）。

# P3-04: 与 P1-01 同根——进程环境有 OVO_ADMIN_PASSWORD 时落盘
# 进部署 .env（幂等：已有键不动）。旧实现只靠 up 时刻的进程环
# 境：操作员 export 口令再安装，后端首启能播种，但值从未落盘，
# 此后任何一次无该环境变量的重建/更新，后端读到的都是空。已播
# 种的管理员不受影响；真正的风险是首次播种失败后重试时口令来
# 源不一致，以及“以为写进了配置、其实没有”的误解。
# 口令永不打印：无值时静默跳过；值含换行/回车/$ 时只警告未落
# 盘、不回显内容（$ 会触发 .env 读面的插值守卫，见
# panel_reject_env_dollar_values）；写盘失败返回 1。
panel_persist_admin_password_to_env() {
  local file="$1"
  local existing value="${OVO_ADMIN_PASSWORD:-}"
  if [[ -z "$value" ]]; then
    return 0
  fi
  case "$value" in
    *$'\n'*|*$'\r'*|*'$'*)
      echo "⚠️ 初始管理员口令含 .env 无法表示的字符（换行/回车/\$），未写入 $file（首次播种仍以本次进程环境为准，见安装完成块的一次性口令指引）" >&2
      return 0
      ;;
  esac
  existing=$(get_env_var "OVO_ADMIN_PASSWORD" "$file" || true)
  if [[ -n "$existing" ]]; then
    return 0
  fi
  upsert_env_var "$file" "OVO_ADMIN_PASSWORD" "$value"
}

# .env 单值解析（与 Go 面 parseEnvFileValue 逐字同口径，R1-01-L2
# 对齐）：先 TrimSpace；带引号时取闭合引号内内容（双引号展开
# \n \r \t \\ \" \$ 转义、未知转义保留两字符，单引号不展开），
# 引号未闭合宽容回退原文；未引号时在「# 位于首位或前为空白」处
# 截断注释再 TrimSpace（abc#def 的 # 保留）。两点有意不跟
# Compose：不做 $ 变量展开（与 Go 面同口径）；安全相关键的 $ 由
# panel_reject_env_dollar_values 在读面前 fail-closed 拒绝
# （R18-A2-04），不静默展开。
parse_env_file_value() {
  local v="$1"
  v="${v#"${v%%[![:space:]]*}"}"
  v="${v%"${v##*[![:space:]]}"}"
  if [[ "$v" == \"* || "$v" == \'* ]]; then
    local quote="${v:0:1}" rest="${v:1}" out="" i ch next
    for (( i=0; i<${#rest}; i++ )); do
      ch="${rest:i:1}"
      if [[ "$quote" == '"' && "$ch" == '\' ]]; then
        i=$((i+1))
        if (( i >= ${#rest} )); then
          break
        fi
        next="${rest:i:1}"
        case "$next" in
          n) out+=$'\n' ;;
          r) out+=$'\r' ;;
          t) out+=$'\t' ;;
          '\') out+='\' ;;
          '"') out+='"' ;;
          '$') out+='$' ;;
          *) out+="\\$next" ;;
        esac
        continue
      fi
      if [[ "$ch" == "$quote" ]]; then
        printf '%s' "$out"
        return 0
      fi
      out+="$ch"
    done
    printf '%s' "$v"
    return 0
  fi
  local i ch prev=""
  for (( i=0; i<${#v}; i++ )); do
    ch="${v:i:1}"
    if [[ "$ch" == '#' ]] && { (( i == 0 )) || [[ "$prev" == ' ' || "$prev" == $'\t' ]]; }; then
      v="${v:0:i}"
      v="${v%"${v##*[![:space:]]}"}"
      break
    fi
    prev="$ch"
  done
  printf '%s' "$v"
}

# .env 读取（R1-01-L2 起与 Go 面 parseEnvFileValues 同语义）：
# 逐行扫描、重复键后现胜出、键名两侧空白裁剪、注释/空行跳过、
# 值经 parse_env_file_value 解析。旧实现 grep -m1 首现胜出且不
# 剥引号/注释/空白——手写 .env 的带引号卷键被读成含引号的真值
# （升级后自检恒不等、健康升级恒回滚）、PANEL_IDENTITY_RENAME
# 带引号时与 Go 面判定分家，皆为 RA-1 L-4 在 Go 面修过的同一形
# 态的脚本面镜像残留，本次对齐后两面同一 .env 必得同一读数。
get_env_var() {
  local key="$1" file="${2:-.env}"
  if [[ "$key" == OVO_* && -f "$file" ]] && ! grep -qE "^[[:space:]]*${key}[[:space:]]*=" "$file"; then key="FLMX_${key#OVO_}"; fi
  get_env_var_exact "$key" "$file"
}

get_env_var_exact() {
  local key="$1"
  local file="${2:-.env}"

  if [[ ! -f "$file" ]]; then
    return 0
  fi

  local line trimmed k result="" found=0
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line%$'\r'}"
    trimmed="${line#"${line%%[![:space:]]*}"}"
    if [[ -z "$trimmed" || "$trimmed" == '#'* ]]; then
      continue
    fi
    if [[ "$line" != *"="* ]]; then
      continue
    fi
    k="${line%%=*}"
    k="${k#"${k%%[![:space:]]*}"}"
    k="${k%"${k##*[![:space:]]}"}"
    if [[ "$k" != "$key" ]]; then
      continue
    fi
    result=$(parse_env_file_value "${line#*=}")
    found=1
  done < "$file"

  if [[ "$found" == "1" ]]; then
    printf '%s' "$result"
  fi
}

# 安全相关键的 $ 探测（R18-A2-04，D-4 (b) fail-closed）：Compose
# 对未引号/双引号 .env 值做 $ 插值（${VAR}/$VAR/${VAR:-default}），
# 而脚本与 Go 面按字面读；读面分家会让数据门
# （panel_force_reinstall_data_gate）把展开后的真卷判成「无数据
# 卷有数据」，强制重装可覆写 .env、轮换 PG 口令、晾置真数据卷。
# 探测面是 get_env_var 的解析值（与 Go 面 findEnvDollarValue 同
# 口径）：双引号 \$ 转义已展开为字面 $、单引号字面 $ 同样落在此
# 处——合法的卷/网络/容器/项目名只许 [A-Za-z0-9_.-]、端口只许数
# 字，任一解析值含 $ 即为未展开的插值写法或非法字面量，两面统
# 一在读面前 fail-closed 拒绝并点名改写法，不静默展开（Compose
# 兼容展开放后续，见 D-4 (a)）。OVO_INSTANCE 不在列：其值过白
# 名单正则才进实例后缀，含 $ 的值直接落默认实例、无误读；DB_TYPE
# 不在列：模式键、非资源名，本发现口径之外。非安全键（口令/密钥
# 等）的值含 $ 合法，不探测。
panel_reject_env_dollar_values() {
  local file="${1:-.env}"
  local key value
  for key in OVO_SQLITE_VOLUME OVO_POSTGRES_VOLUME OVO_NETWORK COMPOSE_PROJECT_NAME PANEL_BACKEND_CONTAINER PANEL_FRONTEND_CONTAINER PANEL_POSTGRES_CONTAINER BACKEND_PORT FRONTEND_PORT; do
    value=$(get_env_var "$key" "$file" || true)
    case "$value" in
      *'$'*)
        echo "❌ .env 的 $key 含 \$（值为 $value）：该键不做 \$ 变量展开，请把 $key 改写为字面值（去掉 \${...}/\$VAR 写法，直接写真实的卷/网络/容器名或端口号）后重试" >&2
        return 1
        ;;
    esac
  done
}

# .env 原始读值（严格面专用）：行选择与 get_env_var 同口径（逐
# 行扫描、重复键后现胜出、键名裁剪、注释/空行跳过），但值只剥
# 两端空白，不剥引号、不截行尾注释——供已裁定「引号包裹即无
# 效」的两个端口判读面（I-F1-05：resolve_caddy_frontend_port 与
# validate_panel_update_environment 的端口校验）看原始形态：端
# 口在 .env 里就该是裸数字，引号形是笔误，两面统一点名拒绝而
# 不是静默正常化。其余一切读面走 get_env_var 的 Compose 对齐口
# 径（R1-01-L2），两读面不许混用。
get_env_var_raw() {
  local key="$1"
  local file="${2:-.env}"

  if [[ ! -f "$file" ]]; then
    return 0
  fi

  local line trimmed k result="" found=0
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line%$'\r'}"
    trimmed="${line#"${line%%[![:space:]]*}"}"
    if [[ -z "$trimmed" || "$trimmed" == '#'* ]]; then
      continue
    fi
    if [[ "$line" != *"="* ]]; then
      continue
    fi
    k="${line%%=*}"
    k="${k#"${k%%[![:space:]]*}"}"
    k="${k%"${k##*[![:space:]]}"}"
    if [[ "$k" != "$key" ]]; then
      continue
    fi
    result="${line#*=}"
    result="${result#"${result%%[![:space:]]*}"}"
    result="${result%"${result##*[![:space:]]}"}"
    found=1
  done < "$file"

  if [[ "$found" == "1" ]]; then
    printf '%s' "$result"
  fi
}

# DB_TYPE 归一：与后端接受口径逐字对齐——后端 New 与
# validatePostgresPassword 均先 TrimSpace＋ToLower 再匹配
# ""/sqlite/postgres/postgresql，别名 postgresql 与 postgres 等
# 价。脚本侧一切 DB_TYPE 判定先过本归一，杜绝「后端与文档都接
# 受、脚本更新却拒绝」的三方口径分家（B2-05）。
normalize_db_type() {
  local v="$1"
  v="${v#"${v%%[![:space:]]*}"}"
  v="${v%"${v##*[![:space:]]}"}"
  v=$(printf '%s' "$v" | tr '[:upper:]' '[:lower:]')
  if [[ "$v" == "postgresql" ]]; then
    v="postgres"
  fi
  printf '%s' "$v"
}

get_current_db_type() {
  local db_type database_url

  db_type=$(normalize_db_type "$(get_env_var "DB_TYPE" || true)")
  database_url=$(get_env_var "DATABASE_URL" || true)

  if [[ "$db_type" == "sqlite" ]]; then
    echo "sqlite"
  elif [[ "$db_type" == "postgres" || "$database_url" == postgres://* || "$database_url" == postgresql://* ]]; then
    echo "postgres"
  else
    echo "sqlite"
  fi
}

get_container_compose_label() {
  local container="$1"
  local label="$2"
  local value

  value=$(docker inspect -f "{{ index .Config.Labels \"$label\" }}" "$container" 2>/dev/null || true)
  if [[ "$value" == "<no value>" ]]; then
    value=""
  fi
  printf '%s' "$value"
}

# 本面板镜像统一发布在 ghcr.io/<仓库 owner>/ 下；同机其他面板（同源
# 旧名体系）的镜像不在此前缀下。这是共存判定的根：名字会撞，镜像
# 归属不会。
panel_image_prefix() {
  local owner="${REPO%%/*}"
  printf 'ghcr.io/%s/' "$(printf '%s' "$owner" | tr '[:upper:]' '[:lower:]')"
}

# 容器跑的镜像属于本面板才算自家容器。同名容器跑他人镜像时一律
# 视为不存在/不属于本面板，任何路径不得对其动手。
panel_image_ref_owned() {
  local image="$1" name
  [[ -n "$image" ]] || return 1
  case "$image" in "$(panel_image_prefix)"*) return 0 ;; esac
  case "$image" in
    ghcr.io/iiiiiiiii7125-art/*)
      name="${image#ghcr.io/iiiiiiiii7125-art/}"; name="${name%%@*}"; name="${name%%:*}"
      case "$name" in
        flmx-panel-backend|flmx-panel-postgres|flmx-panel-frontend|flmx-flux-panel-backend|flmx-vite-frontend|flux-panel-backend|flux-panel-postgres|vite-frontend) return 0 ;;
      esac ;;
  esac
  return 1
}

is_own_panel_container() {
  local image
  image=$(docker inspect -f '{{.Config.Image}}' "$1" 2>/dev/null || true)
  panel_image_ref_owned "$image"
}

# A running container is directory-local evidence only when Compose recorded
# the same working directory on that container.  A global probe can find an
# unrelated deployment and must never prove ownership of the caller's cwd.
panel_container_belongs_to_deploy_dir() {
  local dir="$1" container="$2" expected label
  [[ -n "$dir" && -n "$container" && -d "$dir" ]] || return 1
  expected=$(cd "$dir" 2>/dev/null && pwd -P) || return 1
  label=$(get_container_compose_label "$container" "com.docker.compose.project.working_dir")
  [[ -n "$label" && "$label" == "$expected" ]]
}

# 从一行 image: 行文本中提取字段值（去首尾空白、引号与行尾注释）。
panel_compose_image_value() {
  local value="$1"
  value="${value#*image:}"
  value="${value#"${value%%[![:space:]]*}"}"
  value="${value%"${value##*[![:space:]]}"}"
  case "$value" in
    *" #"*) value="${value%% #*}"; value="${value%"${value##*[![:space:]]}"}" ;;
  esac
  if [[ ${#value} -ge 2 ]]; then
    case "$value" in
      \"*\") value="${value:1:${#value}-2}" ;;
      \'*\') value="${value:1:${#value}-2}" ;;
    esac
  fi
  printf '%s' "$value"
}

# 提取 Compose 文件中全部 image: 行的值（一行一个）。归属判定只认
# 这些字段值本身——注释、其他字符串里出现本面板镜像前缀不构成证
# 据（AI-04：旧实现全文 grep 子串，注释即可伪造归属、抹除他人判定）。
panel_compose_images() {
  local file="$1" line value
  [[ -f "$file" ]] || return 0
  while IFS= read -r line; do
    value=$(panel_compose_image_value "$line")
    [[ -n "$value" ]] && printf '%s\n' "$value"
  done < <(grep -E '^[[:space:]]*image:' "$file" 2>/dev/null || true)
}

# 提取 Compose 中指定服务段内的 image: 行值（一行一个）。解析口
# 径：顶层 services: 段内、与首个服务名同缩进的裸键为服务名，其
# 后更深缩进的行归当前服务；services: 之外（volumes/networks 等
# 顶层段）与注释行一律不算。
panel_compose_service_images() {
  local file="$1" want="$2"
  [[ -f "$file" ]] || return 0
  local line stripped indent in_services=0 svc_indent=-1 current="" value
  while IFS= read -r line || [[ -n "$line" ]]; do
    stripped="${line#"${line%%[! ]*}"}"
    [[ -z "$stripped" || "$stripped" == \#* ]] && continue
    indent=$(( ${#line} - ${#stripped} ))
    if (( indent == 0 )); then
      if [[ "$stripped" == "services:"* ]]; then in_services=1; else in_services=0; fi
      current=""
      continue
    fi
    (( in_services )) || continue
    if (( svc_indent < 0 )); then svc_indent=$indent; fi
    if (( indent == svc_indent )) && [[ "$stripped" =~ ^[A-Za-z0-9._-]+:([[:space:]]*#.*)?$ ]]; then
      current="${stripped%%:*}"
      continue
    fi
    if [[ "$current" == "$want" && "$stripped" == image:* ]]; then
      value=$(panel_compose_image_value "$stripped")
      [[ -n "$value" ]] && printf '%s\n' "$value"
    fi
  done < "$file"
}

# Compose 是否写有 image: 行（build: 型 Compose 无此行）。
panel_compose_has_image_refs() {
  [[ -f "$1" ]] && grep -Eq '^[[:space:]]*image:' "$1"
}

# Compose 的 backend 服务段的 image: 行中是否有任一值引用本面板
# 镜像（锚定解析：值逐行提取后做前缀比对——不用管道 grep，避免
# pipefail 下 grep -q 提前退出让写入方吃 SIGPIPE 把命中翻成未
# 命中）。归属证据只认 backend 段：随仓模板与内容校验都把后端
# 服务名钉死为 backend；其他服务（frontend/postgres/工具服务）
# 借用本面板已发布镜像不构成整套部署的归属证据——旧实现「任一
# 服务命中即判自家」会把他人 backend＋附属服务用我方镜像的混合
# Compose 判成自家（B2-02）。
panel_compose_references_own_image() {
  [[ -f "$1" ]] || return 1
  local images prefix line
  images=$(panel_compose_service_images "$1" backend)
  [[ -n "$images" ]] || return 1
  prefix=$(panel_image_prefix)
  while IFS= read -r line; do
    if panel_image_ref_owned "$line"; then return 0; fi
  done <<< "$images"
  return 1
}

# Compose 的 backend 服务段写有 image: 行、且无一引用本面板镜像
# ——镜像证据层面明确属于他人（与 panel_compose_references_own_
# image 同口径）。backend 段无 image: 行（build: 型）时镜像证据
# 不成立、不在此硬判，与 build: 型的既有口径一致。
panel_compose_references_only_foreign_images() {
  [[ -f "$1" ]] || return 1
  local images
  images=$(panel_compose_service_images "$1" backend)
  [[ -n "$images" ]] || return 1
  ! panel_compose_references_own_image "$1"
}

# 本面板后端容器名的已知全集：现行专属名、实例派生名（专属名-<实
# 例 id>）、旧缺省名（识别集）。注意旧缺省名与同机他方旧装的回退
# 值同值：它只能说明「不据此判他人」，单独出现不足以证明归属
# （AI-01）。实例派生名的后缀必须过 panel_instance_id_is_valid：
# 空后缀、非法字符、超 32 的名字任何安装都不可能产生，不计入已
# 知全集（B2-03）。
panel_backend_name_is_known_ours() {
  case "$1" in
    "$NEW_PANEL_BACKEND_CONTAINER"|"$DEFAULT_PANEL_BACKEND_CONTAINER"|"$LEGACY_PANEL_BACKEND_CONTAINER"|"$LEGACY2_PANEL_BACKEND_CONTAINER") return 0 ;;
    "$NEW_PANEL_BACKEND_CONTAINER"-*) panel_instance_id_is_valid "${1#"$NEW_PANEL_BACKEND_CONTAINER"-}" ;;
    *) return 1 ;;
  esac
}

# 专属名与实例派生名只有本面板新装会写，可作独立归属证据；旧缺省
# 名不算（与他方旧装同值，须有镜像证据 corroborate）。派生名后缀
# 的合法性要求同 panel_backend_name_is_known_ours（B2-03）。
panel_backend_name_is_exclusive_ours() {
  case "$1" in
    "$NEW_PANEL_BACKEND_CONTAINER") return 0 ;;
    "$NEW_PANEL_BACKEND_CONTAINER"-*) panel_instance_id_is_valid "${1#"$NEW_PANEL_BACKEND_CONTAINER"-}" ;;
    *) return 1 ;;
  esac
}

# 实例 id（AI-03）：同机多套本面板部署的身份区分因子。取值顺序：
# 环境变量 OVO_INSTANCE > 部署 .env 的 OVO_INSTANCE 键。默认实例
# （空）的一切派生名与历史逐字一致，存量部署无感。
panel_instance_id() {
  local id=""
  if [[ -n "${OVO_INSTANCE:-}" ]]; then
    id="$OVO_INSTANCE"
  else
    id=$(get_env_var OVO_INSTANCE "${PANEL_DEPLOY_DIR:-.}/.env" || true)
  fi
  # 读路径同样过契约白名单（B2-03）：.env 被手写/植入非法值（空
  # 白、非法字符、超 32）时不得把垃圾 id 带进派生名——与后端
  # validPanelInstanceID 的回退口径对齐，视为默认实例（空）并告
  # 警。install 入口对环境变量形态另有硬拒绝，先于一切读路径。
  if [[ -n "$id" ]] && ! panel_instance_id_is_valid "$id"; then
    echo "⚠️ OVO_INSTANCE 取值不合法（$id），已按默认实例处理；合法值须以小写字母或数字开头、仅含小写字母/数字/-/_、全长不超过 32" >&2
    id=""
  fi
  printf '%s' "$id"
}

panel_instance_suffix() {
  local id
  id=$(panel_instance_id)
  if [[ -n "$id" ]]; then
    printf -- '-%s' "$id"
  fi
}

# 实例 id 进入容器/卷/网络/项目名，只允许 Compose/容器命名安全字符。
# 本谓词与后端消费侧的实例 id 白名单（生成节点容器安装命令时校验）
# 是同一契约的两侧：字符集与全长上限（32）必须逐字一致，任一侧放
# 宽而另一侧不跟，脚本派生名与后端派生名即分家。
panel_instance_id_is_valid() {
  [[ ${#1} -le 32 && "$1" =~ ^[a-z0-9][a-z0-9_-]*$ ]]
}

# 变更性入口的实例 id 硬守卫（A2-08）：原始取值（环境变量优先、
# 否则 $1 目录 .env）非法即点名拒绝。读路径 panel_instance_id
# 对非法值回落默认实例的口径（B2-03）只对纯读成立——update/
# uninstall/migrate 若沿回落口径继续，会按默认实例的派生名去
# 操作一套 .env 里写着非法 id 的部署（目标错位且全程无硬错
# 误）；install 此前也只查环境变量形态、.env 形态漏查。现各变
# 更性入口动手前同律硬拒，文案与 install 既有口径一致。
panel_assert_instance_id_valid() {
  local dir="${1:-${PANEL_DEPLOY_DIR:-.}}"
  local raw=""
  if [[ -n "${OVO_INSTANCE:-}" ]]; then
    raw="$OVO_INSTANCE"
  else
    raw=$(get_env_var OVO_INSTANCE "$dir/.env" || true)
  fi
  if [[ -n "$raw" ]] && ! panel_instance_id_is_valid "$raw"; then
    echo "❌ OVO_INSTANCE 不合法：$raw（须以小写字母或数字开头，仅含小写字母、数字、- 与 _，全长不超过 32 个字符），操作终止（未做任何修改）；请修正环境变量或部署 .env 后重试"
    return 1
  fi
  return 0
}

# 部署目录的 Compose（只看 image: 行的值）引用本面板镜像，才认这
# 个目录在文件证据上属于本面板。.env 不作合取条件：只有单文件的
# 残缺部署同样要进入归属判定（AI-05）。
is_own_panel_deploy_dir() {
  panel_compose_references_own_image "$1/docker-compose.yml"
}

# 明确属于他人（任一成立即判；本面板镜像证据优先，Compose 的
# backend 段引用本面板镜像的目录一律不判他人）：
#   1) Compose 的 backend 段 image: 行无一引用本面板镜像（锚定解
#      析，段口径见 panel_compose_references_own_image/B2-02）；或
#   2) .env 声明的后端容器名不属于本面板任何已知命名（专属名/实
#      例派生名/旧缺省名之外），且 Compose 未引用本面板镜像。
# 完全无镜像引用、又无他人身份声明时归属未证，不在此硬判——调用
# 方按「归属未证」口径处理（安装默认拒绝、强制须先备份全部部署
# 文件；迁移与 resolve 按归属证据链不成立即终止）。
is_foreign_panel_deploy_dir() {
  if panel_compose_references_own_image "$1/docker-compose.yml"; then
    return 1
  fi
  if panel_compose_references_only_foreign_images "$1/docker-compose.yml"; then
    return 0
  fi
  local declared
  declared=$(get_env_var PANEL_BACKEND_CONTAINER "$1/.env" || true)
  [[ -n "$declared" ]] && ! panel_backend_name_is_known_ours "$declared"
}

# 同机其他实例的后端容器名（一行一个）：专属名派生形态
# ovo-panel-backend-<合法实例 id>，含已停止的容器（部署仍在、
# 同样构成管理目标歧义）。后缀须过实例 id 白名单——非法后缀的名
# 字不是任何实例的派生名，不计（与 B2-03 同口径）。
panel_other_instance_backend_containers() {
  local names name suffix
  names=$(docker ps -a --format '{{.Names}}' 2>/dev/null || true)
  [[ -n "$names" ]] || return 0
  while IFS= read -r name; do
    case "$name" in
      "${NEW_PANEL_BACKEND_CONTAINER}"-*)
        suffix="${name#"${NEW_PANEL_BACKEND_CONTAINER}"-}"
        if panel_instance_id_is_valid "$suffix"; then
          printf '%s\n' "$name"
        fi
        ;;
    esac
  done <<< "$names"
}

# 判定要管理的后端容器名。显式指定（环境变量或部署 .env 的
# PANEL_BACKEND_CONTAINER）优先，作为非标准镜像来源存量部署的逃生
# 口；未指定时：新名容器与旧名容器（须跑本面板镜像才认）同现则报错
# 让用户指定；只有旧名且属自家时沿用旧名；都没有时返回（按实例派
# 生的）新名（后续定位会以「找不到部署」失败，不会误认他人容器）。
detect_panel_backend_container() {
  local configured="${PANEL_BACKEND_CONTAINER:-}"
  if [[ -z "$configured" ]]; then
    configured=$(get_env_var PANEL_BACKEND_CONTAINER "${PANEL_DEPLOY_DIR:-.}/.env" || true)
  fi
  if [[ -n "$configured" ]]; then
    printf '%s' "$configured"
    return 0
  fi
  # 新装名按实例派生（AI-03）：取到实例 id 时探本实例的专属名，默
  # 认实例即现行专属名、与历史逐字一致。新名属本面板专属命名空
  # 间，按存在性认即可（停机中的自家容器也须能被定位；镜像归属由
  # 后续守卫复核）；旧名与同机他方旧装共用，须再验运行镜像才认。
  local new_name="${NEW_PANEL_BACKEND_CONTAINER}$(panel_instance_suffix)"
  local has_new="" has_legacy="" legacy_name="" candidate old_count=0
  if docker inspect "$new_name" >/dev/null 2>&1; then
    has_new=1
  fi
  # Probe flux first, then flmx. Both paths must remain reachable.
  for candidate in "$LEGACY_PANEL_BACKEND_CONTAINER" "$LEGACY2_PANEL_BACKEND_CONTAINER"; do
    if docker inspect "$candidate" >/dev/null 2>&1 && is_own_panel_container "$candidate"; then
      has_legacy=1; legacy_name="$candidate"; old_count=$((old_count + 1))
    fi
  done
  if (( old_count > 1 )); then
    echo "❌ 同时发现多套旧面板，请显式指定 PANEL_BACKEND_CONTAINER" >&2
    return 1
  fi
  # 多实例歧义（B2-04）：无实例上下文时探到默认实例容器、但同机
  # 另有实例派生名后端存在——从无关目录运行脚本的操作者多半意在
  # 管理某个实例部署，静默定位到默认实例会把 update/uninstall 作
  # 用到错误的一套上。与双名冲突同口径：报错并要求显式指定。
  if [[ -z "$(panel_instance_suffix)" && -n "$has_new" ]]; then
    local other_instances
    other_instances=$(panel_other_instance_backend_containers || true)
    if [[ -n "$other_instances" ]]; then
      echo "❌ 本机同时存在默认实例（$new_name）与其他实例部署（$(printf '%s' "$other_instances" | tr '\n' ' '))，无法自动判定要管理哪一套" >&2
      echo "   请通过环境变量 OVO_INSTANCE 或 PANEL_BACKEND_CONTAINER 指定要管理的实例后重试" >&2
      return 1
    fi
  fi
  if [[ -n "$has_new" && -n "$has_legacy" ]]; then
    echo "❌ 同时发现两套面板后端容器（$new_name 与 $legacy_name），无法自动判定要管理哪一套" >&2
    echo "   请通过环境变量 PANEL_BACKEND_CONTAINER 指定要管理的实例后重试" >&2
    return 1
  fi
  if [[ -n "$has_legacy" ]]; then
    printf '%s' "$legacy_name"
    return 0
  fi
  printf '%s' "$new_name"
}

# 部署目录归属判定（$1=目录，$2=后端容器名）。证据链，任一成立即
# 判自家：
#   1) 该后端容器正运行本面板镜像（实物证据）；
#   2) 目录 Compose 的 backend 段 image: 行引用本面板镜像（文件
#      证据，锚定解析，注释/字符串不算，其他服务的命中只作旁证、
#      不单独成立，B2-02）；
#   3) .env 写有本面板专属后端名或实例派生名，且目录内无矛盾的镜
#      像证据（Compose 写有他人镜像时以镜像证据为准，此项不成立）。
# 旧实现的第一证据是「.env 存在任一非空 PANEL_BACKEND_CONTAINER
# 值」——他方部署每次安装都写这个键（其旧模板回退值甚至与本面板
# 旧缺省名同值），等于对他方全量放行（AI-01）；本面板旧版存量反
# 而不写这个键。现口径下：只验键存在不作数；旧缺省名因与他方旧
# 装同值、不作独立证据，必须有镜像证据 corroborate。自家非标准
# 镜像来源部署仍可经环境变量显式指定后端容器名放行（resolve 的
# backend_explicit 逃生口，不经本判定）。
panel_deploy_dir_is_ours() {
  if [[ -n "${2:-}" ]] && is_own_panel_container "$2" \
    && panel_container_belongs_to_deploy_dir "$1" "$2"; then
    return 0
  fi
  if is_own_panel_deploy_dir "$1"; then
    return 0
  fi
  local declared
  declared=$(get_env_var PANEL_BACKEND_CONTAINER "$1/.env" || true)
  if [[ -n "$declared" ]] && panel_backend_name_is_exclusive_ours "$declared" \
    && ! panel_compose_references_only_foreign_images "$1/docker-compose.yml"; then
    return 0
  fi
  return 1
}

# 新装身份写入：把专属容器/卷/网络名写进 .env 并同步到当前进程变量。
# 实例派生（AI-03）：取到实例 id 时全部派生名统一加后缀 -<id>，同
# 机第二套本面板部署与第一套命名不相交；默认实例（无 id）写值与历
# 史逐字一致，存量与单实例部署无感。实例 id 同时落盘 OVO_INSTANCE，
# 后续 resolve/detect/迁移按同一契约从 .env 读回。
# 落盘的 Compose 若是旧版模板（无 OVO_SQLITE_VOLUME 标记，资源名仍
# 写死旧名），身份必须回退旧名才能与模板对上——装旧版也能跑；该分
# 支命名由旧模板写死，实例后缀不生效（会显式告警，不静默假装隔离）。
# R18-R2-C3-01：为部署补发安装唯一身份 OVO_INSTALL_ID（UUID）
# 落盘 .env；后端据此与实例键一起派生 nft 表名，两套默认实例
# 面板跨机共管同一节点时不再共用 ovo_e3b0c442。键已存在时绝
# 不重写（重写会切表名、旧表成孤儿残留）；生成失败只告警续行
# （本次继续用实例键旧口径派生表名，下次更新再补）。调用方：
# 新装（write_new_panel_identity）与脚本更新（update_panel，
# 备份之前——备份 .env 已含新键，回滚亦保留身份，身份一旦签
# 发永不撤销）；面板内升级的 Go 面同口径钉键，见
# pinLegacyResourceNames。写入失败返回 1（调用方中止）。
ensure_panel_install_id() {
  if [[ -n "$(get_env_var OVO_INSTALL_ID .env || true)" ]]; then
    return 0
  fi
  local install_id=""
  if command -v uuidgen >/dev/null 2>&1; then
    install_id=$(uuidgen | tr 'A-Z' 'a-z' || true)
  elif [[ -r /proc/sys/kernel/random/uuid ]]; then
    install_id=$(cat /proc/sys/kernel/random/uuid || true)
  fi
  if [[ -n "$install_id" ]]; then
    upsert_env_var .env OVO_INSTALL_ID "$install_id" || return 1
    echo "🆔 安装唯一身份 OVO_INSTALL_ID 已写入 .env：升级后首次同步起用隔离表名，旧表规则由同步全量重建、旧表本身保留为残留（清理口径见图文手册）"
  else
    echo "⚠️ 未能生成安装唯一身份 OVO_INSTALL_ID（无 uuidgen 且 /proc/sys/kernel/random/uuid 不可读）：本次继续用实例键旧口径派生 nft 表名；两套默认实例面板共管同一节点时请手工为其一设置 OVO_INSTANCE"
  fi
}

write_new_panel_identity() {
  local suffix legacy_template=""
  suffix=$(panel_instance_suffix)
  local backend frontend postgres sqlite_volume postgres_volume network project_name=""
  if [[ -f docker-compose.yml ]] && ! grep -Fq 'OVO_SQLITE_VOLUME' docker-compose.yml; then
    legacy_template=1
    backend="$LEGACY_PANEL_BACKEND_CONTAINER" frontend="$LEGACY_PANEL_FRONTEND_CONTAINER" postgres="$LEGACY_PANEL_POSTGRES_CONTAINER"
    sqlite_volume="sqlite_data" postgres_volume="postgres_data" network="gost-network"
  else
    backend="${NEW_PANEL_BACKEND_CONTAINER}${suffix}" frontend="${NEW_PANEL_FRONTEND_CONTAINER}${suffix}" postgres="${NEW_PANEL_POSTGRES_CONTAINER}${suffix}"
    sqlite_volume="ovo-sqlite-data${suffix}" postgres_volume="ovo-postgres-data${suffix}" network="ovo-network${suffix}"
    project_name="ovo-panel${suffix}"
  fi
  upsert_env_var .env PANEL_BACKEND_CONTAINER "$backend" || return 1
  upsert_env_var .env PANEL_FRONTEND_CONTAINER "$frontend" || return 1
  upsert_env_var .env PANEL_POSTGRES_CONTAINER "$postgres" || return 1
  upsert_env_var .env OVO_SQLITE_VOLUME "$sqlite_volume" || return 1
  upsert_env_var .env OVO_POSTGRES_VOLUME "$postgres_volume" || return 1
  upsert_env_var .env OVO_NETWORK "$network" || return 1
  # Compose 项目名同样用专属名（仅新模板分支；旧模板回退分支保持与
  # 旧脚本逐字一致的缺省项目名推导，不改动装旧版的行为）。
  if [[ -z "$legacy_template" ]]; then
    upsert_env_var .env COMPOSE_PROJECT_NAME "$project_name" || return 1
  fi
  local instance_id
  instance_id=$(panel_instance_id)
  if [[ -n "$instance_id" ]]; then
    upsert_env_var .env OVO_INSTANCE "$instance_id" || return 1
    if [[ -n "$legacy_template" ]]; then
      echo "⚠️ 目标版本的 Compose 模板使用旧版共享资源名，实例后缀不生效：该实例的容器/卷/网络仍用旧缺省名，同机请勿再并存第二套该版本部署"
    fi
  fi
  # R18-C3-02 / R18-R2-C3-01：新装生成每安装唯一身份
  # OVO_INSTALL_ID（UUID）落盘 .env；存量部署由更新路径
  # （update_panel）与面板内升级同口径补发，见
  # ensure_panel_install_id。
  ensure_panel_install_id || return 1
  PANEL_BACKEND_CONTAINER="$backend"
  PANEL_POSTGRES_CONTAINER="$postgres"
  PANEL_FRONTEND_CONTAINER="$frontend"
  export PANEL_BACKEND_CONTAINER PANEL_POSTGRES_CONTAINER PANEL_FRONTEND_CONTAINER
}

# 资源名读取（迁移路径用）：优先部署 .env 的新装身份，缺省回退旧名，
# 存量部署行为与改名前逐字一致。
panel_sqlite_volume_name() {
  local v
  v=$(get_env_var OVO_SQLITE_VOLUME || true)
  printf '%s' "${v:-sqlite_data}"
}

panel_postgres_volume_name() {
  local v
  v=$(get_env_var OVO_POSTGRES_VOLUME || true)
  printf '%s' "${v:-postgres_data}"
}

# 网络缺省名（.env 无 OVO_NETWORK 键、容器实读也取不到时的回
# 退）：按当前目录 Compose 的模板世代取该模板的实际网络名——旧
# 模板（无 OVO_SQLITE_VOLUME 标记）的网络名写死 gost-network；
# 现行模板的 name 缺省是 ovo-network（docker-compose-v4.yml 的
# networks 段，gost-network 在现行模板里只是键名、不是网络名），
# 实例部署带实例后缀（与 write_new_panel_identity 的写入口径一
# 致）。
panel_network_default_name() {
  if [[ -f docker-compose.yml ]] && ! grep -Fq 'OVO_SQLITE_VOLUME' docker-compose.yml; then
    printf '%s' "gost-network"
  else
    printf 'ovo-network%s' "$(panel_instance_suffix)"
  fi
}

panel_network_name() {
  local v
  v=$(get_env_var OVO_NETWORK || true)
  if [[ -n "$v" ]]; then
    printf '%s' "$v"
    return 0
  fi
  # 实读纠偏（与迁移源卷的 E4 同口径）：后端容器实际接入的网络
  # 恰一个时以实读为准——旧实现恒回退字面 gost-network，现行模
  # 板部署根本不存在该网络，迁移 pgloader 以此入网必败。
  local backend="${PANEL_BACKEND_CONTAINER:-}" nets="" net_count=0
  if [[ -n "$backend" ]] && command -v docker >/dev/null 2>&1; then
    nets=$(docker inspect -f '{{range $k, $v := .NetworkSettings.Networks}}{{$k}}{{"\n"}}{{end}}' "$backend" 2>/dev/null || true)
    net_count=$(printf '%s' "$nets" | grep -c . || true)
    if [[ "$net_count" == "1" ]]; then
      printf '%s' "$nets" | head -n 1
      return 0
    fi
  fi
  panel_network_default_name
}

# 同代缺省推导：.env 缺 PG/前端身份键时，其实际容器名与后端同代
# ——后端已定为旧缺省名（存量旧装）则同取旧缺省，否则取现行缺省。
# 后端名由 detect/显式/.env 先行定谳（resolve 与迁移的填充序均如
# 此），同代推导据此成立；按名取容器的等待/停止面据此不会对存量
# 误用新名空等（F7-01 同族口径的延续）。
panel_sibling_default() {
  if [[ "${PANEL_BACKEND_CONTAINER:-}" == "$LEGACY_PANEL_BACKEND_CONTAINER" ]]; then
    printf '%s' "$1"
  elif [[ "${PANEL_BACKEND_CONTAINER:-}" == "$LEGACY2_PANEL_BACKEND_CONTAINER" ]]; then
    case "$1" in
      "$LEGACY_PANEL_POSTGRES_CONTAINER") printf '%s' "$LEGACY2_PANEL_POSTGRES_CONTAINER" ;;
      "$LEGACY_PANEL_FRONTEND_CONTAINER") printf '%s' "$LEGACY2_PANEL_FRONTEND_CONTAINER" ;;
      *) printf '%s' "$2" ;;
    esac
  else
    printf '%s' "$2"
  fi
}

# ---- 存量身份改名（升级流内默认执行，PANEL_IDENTITY_RENAME=0 可关，.env 与进程环境双通道、.env 优先，见 panel_identity_rename_enabled）----
# 触发面：部署 .env 的三个容器身份键任一缺失、或仍为旧缺省名
# （flux-panel-backend / flux-panel-postgres / vite-frontend）。定制
# 名（非旧非新）与实例派生名不触发；已是现行名的部署零动作。
# 动作序：先从尚存的旧容器实读、把卷/网络/项目缺失键钉为现行有
# 效值（实读依赖容器在册，必须在停删之前，RR4-F7-01）→ 按
# resolve 已定的实际名停并删将被改名的旧容器 → 把身份键写为现
# 行名（实例部署带后缀）→ 进程全局同步新名，交回更新流
# 按新名重建＋健康检查；失败走既有 rollback_panel_update（恢复旧
# .env＋旧 compose），其先行步按本函数记下的新旧名删新名容器、复
# 位全局，再按旧名拉起。钉键口径：卷/网络/项目缺失键钉为现行
# 有效值（容器挂载/网络实读，读不到按旧缺省）；两卷键已有值与
# 实读冲突时点名并以实读为准改写（批 D，见 panel_pin_missing_
# resource_keys 头注），网络/项目键仍只补缺——改名绝不主动换
# 卷、换网、动数据。改名状态经 PANEL_IDENTITY_* 全局传递。
PANEL_IDENTITY_RENAMED=""
PANEL_IDENTITY_OLD_BACKEND=""
PANEL_IDENTITY_OLD_FRONTEND=""
PANEL_IDENTITY_OLD_POSTGRES=""
PANEL_IDENTITY_NEW_BACKEND=""
PANEL_IDENTITY_NEW_FRONTEND=""
PANEL_IDENTITY_NEW_POSTGRES=""
# D-02：改名开始时刻（秒级时间戳，预检通过后、删旧容器前定格）。
# 回滚删新名容器前以此核对归属：创建时间不早于此时刻的才认作本
# 次重建拉起；更早（改名前已存在，即异属容器）或无法核对时只停
# 不删。改名未触发或未到定格点时为空，回滚按无法核对处置。
PANEL_IDENTITY_RENAME_EPOCH=""

# 停并删单个容器（改名/回滚共用）：新旧同名或容器不存在即跳过；
# 删除未成只告警——后续重建的健康检查与回滚会兜底暴露冲突。
panel_stop_remove_container() {
  local target="$1" counterpart="$2"
  [[ -n "$target" && "$target" != "$counterpart" ]] || return 0
  docker inspect "$target" >/dev/null 2>&1 || return 0
  docker stop -t 30 "$target" >/dev/null 2>&1 || true
  docker rm "$target" >/dev/null 2>&1 || true
  if docker inspect "$target" >/dev/null 2>&1; then
    echo "⚠️ 容器 $target 删除未成，后续重建可能与之冲突；更新失败将自动回滚" >&2
  fi
}

# D-02 (1)：身份改名新名占用预检——新名不存在，或即为将被改名的
# 旧容器本身（旧容器早已是新名）时放行；被异属容器占用时在删旧容
# 器之前 fail-closed 中止并点名占用者（镜像/状态），与新装预检
# panel_preflight_install_conflicts 的容器名占用检查同口径。
panel_preflight_identity_rename_target() {
  local new_name="$1" old_name="$2" role="$3"
  [[ -n "$new_name" ]] || return 0
  docker inspect "$new_name" >/dev/null 2>&1 || return 0
  if [[ "$new_name" == "$old_name" ]]; then
    return 0
  fi
  local cimage cstatus
  cimage=$(docker inspect -f '{{.Config.Image}}' "$new_name" 2>/dev/null || true)
  cstatus=$(docker inspect -f '{{.State.Status}}' "$new_name" 2>/dev/null || true)
  echo "❌ 身份改名中止：新容器名 $new_name（$role）已被异属容器占用（镜像：${cimage:-未知}，状态：${cstatus:-未知}），旧容器 ${old_name:-未知} 未动；请先删掉占用容器，或改用不同实例安装（OVO_INSTANCE=<实例 id>），再重试" >&2
  return 1
}

# D-02 (2)：改名回滚删新名容器前核对归属——只删本次重建拉起的容
# 器：创建时间不早于改名开始时刻（PANEL_IDENTITY_RENAME_EPOCH，
# 预检通过后定格；新名当时已验空闲，此后出现的新名容器只可能是
# 本次重建拉起的）。创建时间更早（改名前已存在，即异属容器）或
# 无法核对（时刻未定格/创建时间读不到）时，只停不删并点名人工处
# 理，绝不删掉别人的容器。
panel_rollback_remove_renamed_container() {
  local new_name="$1" old_name="$2" role="$3"
  [[ -n "$new_name" && "$new_name" != "$old_name" ]] || return 0
  docker inspect "$new_name" >/dev/null 2>&1 || return 0
  local created created_epoch
  created=$(docker inspect -f '{{.Created}}' "$new_name" 2>/dev/null || true)
  created_epoch=$(date -d "$created" +%s 2>/dev/null || true)
  if [[ -n "${PANEL_IDENTITY_RENAME_EPOCH:-}" && -n "$created_epoch" && "$created_epoch" -ge "$PANEL_IDENTITY_RENAME_EPOCH" ]]; then
    panel_stop_remove_container "$new_name" "$old_name" || true
    return 0
  fi
  local cimage cstatus
  cimage=$(docker inspect -f '{{.Config.Image}}' "$new_name" 2>/dev/null || true)
  cstatus=$(docker inspect -f '{{.State.Status}}' "$new_name" 2>/dev/null || true)
  echo "⚠️ 回滚保留异属容器 $new_name（$role）：创建时间 ${created:-未知} 早于本次改名开始时刻（或无法核对），非本次重建拉起，只停止、不删除（镜像：${cimage:-未知}，状态：${cstatus:-未知}）；请人工确认其归属后处理" >&2
  docker stop -t 30 "$new_name" >/dev/null 2>&1 || true
  return 0
}

# 卷内文件探测：经卷挂载点在宿主机侧只读查看（脚本以 root 运行、
# 本地卷挂载点恒可读），不为探测拉起容器、不写卷。挂载点读不到
# 时按「无证据」返回 1，不臆断卷内有数据。
panel_volume_file_exists() {
  local volume="$1" relpath="$2" mountpoint=""
  mountpoint=$(docker volume inspect -f '{{.Mountpoint}}' "$volume" 2>/dev/null || true)
  [[ -n "$mountpoint" ]] || return 1
  [[ -f "$mountpoint/$relpath" ]]
}

# 卷内文件三态探测（A2-01 残面）：在上面的二值口径之外区分「确
# 定不在」与「未知」——挂载点取不到（inspect 无 Mountpoint、或挂
# 载点不是目录）时返回 2（未知），不把读不到说成没有。事故态门
# 这类 fail-closed 判定面用本函数：未知与「在」同处置（中止）；
# 其余只问在不在的消费面继续用二值版。返回：0=在，1=确定不在，
# 2=未知。
panel_volume_file_state() {
  local volume="$1" relpath="$2" mountpoint=""
  mountpoint=$(docker volume inspect -f '{{.Mountpoint}}' "$volume" 2>/dev/null || true)
  [[ -n "$mountpoint" && -d "$mountpoint" ]] || return 2
  [[ -f "$mountpoint/$relpath" ]] && return 0
  return 1
}

# 卷内小文件读取：与 panel_volume_file_exists 同通道（卷挂载点、
# 宿主机侧只读），读不到时输出空串、不报错。
panel_volume_file_read() {
  local volume="$1" relpath="$2" mountpoint=""
  mountpoint=$(docker volume inspect -f '{{.Mountpoint}}' "$volume" 2>/dev/null || true)
  [[ -n "$mountpoint" ]] || return 0
  [[ -f "$mountpoint/$relpath" ]] || return 0
  cat "$mountpoint/$relpath" 2>/dev/null || true
}

# FX-D（R1-12-01）：新装播种的管理员初始口令不再是公开字面量——
# 后端播种时随机生成并写入数据卷内一次性文件
# /app/data/initial-admin-password.txt（0600，容器内路径）。这里
# 经后端容器实读其 /app/data 数据卷名、再经卷挂载点读出该文件，
# 在安装完成输出中打印一次；读不到（装机时经环境变量
# OVO_ADMIN_PASSWORD 指定口令——该路径不落文件，或卷读面不可
# 用）时只给文件位置与查法，绝不回退打印旧字面量口令。
print_initial_admin_credentials() {
  local backend_container="${PANEL_BACKEND_CONTAINER:-$DEFAULT_PANEL_BACKEND_CONTAINER}"
  local volume="" initial_password=""
  volume=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/app/data"}}{{.Name}}{{end}}{{end}}' "$backend_container" 2>/dev/null || true)
  if [[ -n "$volume" ]]; then
    initial_password=$(panel_volume_file_read "$volume" "initial-admin-password.txt")
    initial_password=$(printf '%s' "$initial_password" | tr -d '[:space:]')
  fi
  echo "💡 默认管理员账号: admin@user"
  if [[ -n "$initial_password" ]]; then
    echo "🔑 初始管理员密码（随机生成、仅在本次安装输出中明文显示）: $initial_password"
    echo "📄 该密码同时保存在后端数据卷的一次性文件 initial-admin-password.txt（容器内路径 /app/data/initial-admin-password.txt），首次登录修改密码后该文件自动删除、初始密码失效。"
  else
    echo "🔑 初始管理员密码未在此读出：若安装时设置了环境变量 OVO_ADMIN_PASSWORD，初始密码即为该值；否则保存在后端数据卷的一次性文件 initial-admin-password.txt（容器内路径 /app/data/initial-admin-password.txt，后端启动日志会点名该路径，可用 docker logs $backend_container 查看）。"
  fi
  echo "⚠️  首次登录必须修改初始密码（改密完成前账号仅能访问改密页）！"
}

# 改名时把缺失的卷/网络/项目键钉为现行有效值：模板回退默认已翻
# 为新名，无键存量若不钉值，重建时将按新回退挂空卷/建新网（数据
# 还在旧卷、只是不可见）。有效值优先从真实容器实读（后端挂载的
# 数据卷名、所在网络名，F7-01「名字从真实容器推导」同口径），读
# 不到按该部署唯一可能的旧缺省；PG 卷无容器时查卷本身是否存在。
# 调用方须保证旧容器尚在册时调用：实读分支以容器存在为前提，容
# 器删后再调用只剩回退名（RR4-F7-01）。
# 卷键的冲突处置（RA2-S-01／RA-1 L-2，与迁移 E4 的「实读为准」
# 同口径）：键已存在但与在跑容器实读挂载不一致时，逐字信任错键
# 会让钉键与升级后自检同源于错值、挂错卷还报成功——故点名三元
# （键、旧值、实读值）并以实读为准改写；实读不到（容器不在/bind
# 挂载）则保留既有键，不臆断。网络/项目键无「实读胜键」语义（网
# 络名多值、项目名是标签口径），仍只补缺。
# 事故态门（RA2-S-01 变体）：无键＋实读到的后端卷恰为模板新缺
# 省 ovo-sqlite-data、且旧名卷 sqlite_data 存在并含 gost.db——
# 新装恒写身份键（write_new_panel_identity），无键却坐在新缺省
# 卷上、真库还在旧卷，只可能是 1.9.8 式事故后未救援的部署；此
# 时钉键会把事故态正式化、后续自检也以错卷为期望。故 fail-
# closed 中止并点名两卷与人工钉键方法，由人确认数据所在再钉。
# 有键改写事故态门（R18-A2-10）：上门的谓词只覆盖缺键形态；有
# 键＋实读与键不一致时旧实现同样无条件以实挂卷改写——在跑容器
# 本身挂错卷（真库在键卷里，现挂空的新缺省卷）时改写即把事故
# 态正式化。故有键分支加同谓词门：实挂恰为新缺省名、键卷存在
# 且含真实数据（或内容未知）、实挂卷为空（或未知）时中止点名；
# 其余形态仍以实读为准改写。Go 面 planLegacyResourcePins 的
# corrections 分支同谓词同处置。
# PG 格（R1-01-M1 补齐）：同谓词镜像到 PG 卷——无键＋PG 容器实
# 挂 ovo-postgres-data、且旧名卷 postgres_data 存在并含
# PG_VERSION（真实 PG 数据目录标记）→ 同标准中止点名。面×卷
# 四格至此全有门（本函数两格＋Go 面 planLegacyResourcePins 两
# 格，谓词同义、证据文件同构）。
# PG bind 中止（R1-01-L5，仅缺省 scope＋PG 模式）：PG 卷键已有
# 值、PG 容器在场但其数据挂载实读为空（bind 挂载）——键无从与
# 实读核对：旧行为逐字信键、重建落错键空卷还报成功（Go 面同形
# 是事后恒回滚）。统一为钉键前 fail-closed 中止并点名，与 Go
# 面 planLegacyResourcePins 同谓词同处置；缺键维持 postgres_
# data 回退认领的既有口径，scope=live（迁移）不设此中止（迁移
# 的 PG 容器是待建目标面、模式判定亦未切换）。
# 第三参 scope=live（迁移路径专用，RA2-S-02）：只钉两个数据卷
# 键、且只凭实读挂载写值（PG 的 postgres_data 卷存在性回退在
# 此 scope 下亦不写——卷在不等于卷属于本部署），不写回退缺省、
# 不碰网络/项目键。缘由：迁移的 .env 快照兼作回滚源、逐字恢复
# 是既有契约，无实证的写入会污染快照且对迁移的数据面毫无增
# 益；迁移真正需要的是把后端实挂的卷钉进快照，使最终/回滚
# up 不再落模板缺省空卷。更新/改名路径用缺省 scope（全量钉
# 键，含网络/项目键）；卷键在两 scope 下同口径——只凭实读挂
# 载写值，无实读不写（A2-03），缺省 scope 另加点名提示。
panel_pin_missing_resource_keys() {
  # R18-A2-04：脚本面规划入口——安全相关键含 $ 即中止，毒化值不
  # 得进入钉键/改写/期望值（与 Go 面 pinLegacyResourceNames 同门）。
  panel_reject_env_dollar_values || return 1
  local backend_container="$1" postgres_container="$2" pin_scope="${3:-}"
  local sqlite_key sqlite_volume=""
  sqlite_key=$(get_env_var OVO_SQLITE_VOLUME || true)
  sqlite_volume=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/app/data"}}{{.Name}}{{end}}{{end}}' "$backend_container" 2>/dev/null || true)
  if [[ -n "$sqlite_key" ]]; then
    if [[ -n "$sqlite_volume" && "$sqlite_volume" != "$sqlite_key" ]]; then
      # R18-A2-10：有键改写分支的事故态门——无键分支的 A2-01 门
      # 只覆盖缺键形态；有键时旧实现同样无条件以实挂卷改写 .env
      # 键。若在跑容器本身挂错卷（真库在 .env 键所指卷里，现挂
      # 空的新缺省卷），改写即把事故态正式化，且后续自检期望值
      # 同源于刚改的值、必然通过。故与无键门同谓词：实挂恰为新
      # 缺省名、键卷存在且含真实数据（或内容未知）、实挂卷为空
      # （或未知）时 fail-closed 中止点名、请人工确认；其余形态
      # 仍按现行「实读为准」改写。键卷不存在时无数据可护，直接
      # 放行改写（panel_volume_file_state 对不存在卷回 2「未
      # 知」，故先以 docker volume inspect 判存在性，不把「卷
      # 不存在」误作「内容未知」）。
      if [[ "$sqlite_volume" == "ovo-sqlite-data$(panel_instance_suffix)" ]] \
        && docker volume inspect "$sqlite_key" >/dev/null 2>&1; then
        local sqlite_key_state=0 sqlite_mounted_state=0
        panel_volume_file_state "$sqlite_key" gost.db || sqlite_key_state=$?
        panel_volume_file_state "$sqlite_volume" gost.db || sqlite_mounted_state=$?
        if [[ ("$sqlite_key_state" == "0" || "$sqlite_key_state" == "2") && ("$sqlite_mounted_state" == "1" || "$sqlite_mounted_state" == "2") ]]; then
          if [[ "$sqlite_key_state" == "0" && "$sqlite_mounted_state" == "1" ]]; then
            echo "❌ 资源键改写中止：.env 已有 OVO_SQLITE_VOLUME=$sqlite_key，但在跑后端实际挂载的数据卷是新模板缺省名 $sqlite_volume，且键卷 $sqlite_key 含有 gost.db、现行卷内无 gost.db——该部署可能正处在「挂新空卷、真库在旧卷」的事故形态，此时以实读改写会把事故态正式化。"
          else
            echo "❌ 资源键改写中止：.env 已有 OVO_SQLITE_VOLUME=$sqlite_key，但在跑后端实际挂载的数据卷是新模板缺省名 $sqlite_volume，而键卷 $sqlite_key 或现行卷 $sqlite_volume 的挂载点不可读，无法确认其中是否存有真库 gost.db——按未知处理，不冒「无数据」之名改写正式化可能的事故态。"
          fi
          echo "   请人工确认数据所在卷后，在 .env 中显式钉入正确卷名再重跑：数据在键卷 → 保持 OVO_SQLITE_VOLUME=$sqlite_key；数据确在现行卷 → OVO_SQLITE_VOLUME=$sqlite_volume。"
          return 1
        fi
      fi
      echo "⚠️ 资源键冲突：.env 的 OVO_SQLITE_VOLUME=$sqlite_key 与在跑后端 $backend_container 实际挂载的数据卷 $sqlite_volume 不一致；以实读为准改写为 $sqlite_volume（数据以实读为准，旧值不保留）"
      upsert_env_var .env OVO_SQLITE_VOLUME "$sqlite_volume" || return 1
    fi
  else
    if [[ "$sqlite_volume" == "ovo-sqlite-data$(panel_instance_suffix)" ]] \
      && docker volume inspect sqlite_data >/dev/null 2>&1; then
      # A2-01 残面：旧卷内容探测走三态——挂载点不可读是「未知」，
      # 不是「无数据」：未知与确认有数据同处置（中止），不得按
      # 二值探测的 fail-open 越过事故态门把可能的事故态钉键正式化。
      local sqlite_old_state=0
      panel_volume_file_state sqlite_data gost.db || sqlite_old_state=$?
      if [[ "$sqlite_old_state" == "0" ]]; then
        echo "❌ 资源键钉值中止：在跑后端实际挂载的数据卷是新模板缺省名 $sqlite_volume，但部署 .env 没有 OVO_SQLITE_VOLUME 键、且旧名卷 sqlite_data 存在并含有 gost.db——该部署可能正处在「挂新空卷、真库在旧卷」的事故形态，此时钉键会把事故态正式化。"
        echo "   请人工确认数据所在卷后，在 .env 中显式钉入正确卷名再重跑：数据在旧卷 → OVO_SQLITE_VOLUME=sqlite_data；数据确在现行卷 → OVO_SQLITE_VOLUME=$sqlite_volume。"
        return 1
      fi
      if [[ "$sqlite_old_state" == "2" ]]; then
        echo "❌ 资源键钉值中止：在跑后端实际挂载的数据卷是新模板缺省名 $sqlite_volume、部署 .env 又没有 OVO_SQLITE_VOLUME 键，而旧名卷 sqlite_data 虽存在、其挂载点不可读，无法确认其中是否存有真库 gost.db——按未知处理，不冒「无数据」之名钉键正式化可能的事故态。"
        echo "   请先恢复 Docker 卷读面（docker volume inspect sqlite_data 应能给出可读的挂载点），或人工确认数据所在卷后，在 .env 中显式钉入正确卷名再重跑：数据在旧卷 → OVO_SQLITE_VOLUME=sqlite_data；数据确在现行卷 → OVO_SQLITE_VOLUME=$sqlite_volume。"
        return 1
      fi
    fi
    if [[ -n "$sqlite_volume" ]]; then
      upsert_env_var .env OVO_SQLITE_VOLUME "$sqlite_volume" || return 1
    elif [[ "$pin_scope" != "live" ]]; then
      # A2-03：缺省 scope 与 live scope 同口径——实读为空不写卷
      # 键。旧实现写死回退名 sqlite_data：后端以 bind 挂载
      # /app/data 时卷名实读恒空，钉键会把 bind 部署改钉到同名
      # 命名卷（可能为空/陈旧），真数据被晾置，且升级后自检的
      # 期望同源于刚钉的值、必然通过。现点名不钉，留待人工钉
      # 值或后续实读成功时再钉（live scope 维持静默不写，与迁
      # 移快照的逐字恢复契约一致）。
      echo "⚠️ 未能实读后端 $backend_container 在 /app/data 的挂载卷名（容器不在册或为 bind 挂载），本次不钉 OVO_SQLITE_VOLUME 键；重建将按模板缺省选卷——如部署使用命名卷，请先在 .env 中显式钉入实际卷名再重跑"
    fi
  fi
  local postgres_key postgres_volume=""
  postgres_key=$(get_env_var OVO_POSTGRES_VOLUME || true)
  postgres_volume=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/var/lib/postgresql/data"}}{{.Name}}{{end}}{{end}}' "$postgres_container" 2>/dev/null || true)
  # R1-01-L5：PG bind 中止（谓词与处置见函数头注）。docker
  # inspect 本体成功即容器在场；挂载模板读空＝该 destination 无
  # 命名卷（bind 或无挂载），与「容器不在场」分开。
  if [[ -n "$postgres_key" && "$pin_scope" != "live" ]] \
    && [[ "$(get_current_db_type)" == "postgres" ]] \
    && docker inspect "$postgres_container" >/dev/null 2>&1 \
    && [[ -z "$postgres_volume" ]]; then
    echo "❌ 资源键钉值中止：部署为 PostgreSQL 模式且 .env 已有 OVO_POSTGRES_VOLUME=$postgres_key，但 PostgreSQL 容器 $postgres_container 的 /var/lib/postgresql/data 挂载不是命名卷（实读卷名为空，疑似 bind 挂载），键值无从与实际挂载核对；bind 挂载不在随版模板形态内。"
    echo "   请先把 PG 数据改为命名卷挂载，或人工核对 .env 的 OVO_POSTGRES_VOLUME 确为现行数据卷后，再重跑更新。"
    return 1
  fi
  if [[ -n "$postgres_key" ]]; then
    if [[ -n "$postgres_volume" && "$postgres_volume" != "$postgres_key" ]]; then
      # R18-A2-10：PG 格有键改写分支的事故态门，与 SQLite 格同
      # 谓词同处置（实挂恰为新缺省名、键卷存在且含 PG_VERSION
      # 或内容未知、实挂卷为空或未知时中止；其余形态以实读为准
      # 改写）。PG bind 形态（实读为空）已由上文 R1-01-L5 中止
      # 格覆盖，本格只认命名卷实挂。
      if [[ "$postgres_volume" == "ovo-postgres-data$(panel_instance_suffix)" ]] \
        && docker volume inspect "$postgres_key" >/dev/null 2>&1; then
        local postgres_key_state=0 postgres_mounted_state=0
        panel_volume_file_state "$postgres_key" PG_VERSION || postgres_key_state=$?
        panel_volume_file_state "$postgres_volume" PG_VERSION || postgres_mounted_state=$?
        if [[ ("$postgres_key_state" == "0" || "$postgres_key_state" == "2") && ("$postgres_mounted_state" == "1" || "$postgres_mounted_state" == "2") ]]; then
          if [[ "$postgres_key_state" == "0" && "$postgres_mounted_state" == "1" ]]; then
            echo "❌ 资源键改写中止：.env 已有 OVO_POSTGRES_VOLUME=$postgres_key，但在跑 PostgreSQL 容器实际挂载的数据卷是新模板缺省名 $postgres_volume，且键卷 $postgres_key 含有 PG_VERSION（真实 PostgreSQL 数据目录）、现行卷内无 PG_VERSION——该部署可能正处在「挂新空卷、真库在旧卷」的事故形态，此时以实读改写会把事故态正式化。"
          else
            echo "❌ 资源键改写中止：.env 已有 OVO_POSTGRES_VOLUME=$postgres_key，但在跑 PostgreSQL 容器实际挂载的数据卷是新模板缺省名 $postgres_volume，而键卷 $postgres_key 或现行卷 $postgres_volume 的挂载点不可读，无法确认其中是否存有 PG_VERSION（真实 PostgreSQL 数据目录）——按未知处理，不冒「无数据」之名改写正式化可能的事故态。"
          fi
          echo "   请人工确认数据所在卷后，在 .env 中显式钉入正确卷名再重跑：数据在键卷 → 保持 OVO_POSTGRES_VOLUME=$postgres_key；数据确在现行卷 → OVO_POSTGRES_VOLUME=$postgres_volume。"
          return 1
        fi
      fi
      echo "⚠️ 资源键冲突：.env 的 OVO_POSTGRES_VOLUME=$postgres_key 与在跑 PostgreSQL 容器 $postgres_container 实际挂载的数据卷 $postgres_volume 不一致；以实读为准改写为 $postgres_volume（数据以实读为准，旧值不保留）"
      upsert_env_var .env OVO_POSTGRES_VOLUME "$postgres_volume" || return 1
    fi
  else
    # R1-01-M1 事故态门 PG 格（谓词见函数头注）：与 SQLite 格同
    # 形——无键＋实挂新缺省卷＋旧名卷含真实 PG 数据 → 中止。
    if [[ "$postgres_volume" == "ovo-postgres-data$(panel_instance_suffix)" ]] \
      && docker volume inspect postgres_data >/dev/null 2>&1; then
      # A2-01 残面：与 SQLite 格同律走三态探测——挂载点不可读＝
      # 未知，按未知中止，不按无数据放行。
      local postgres_old_state=0
      panel_volume_file_state postgres_data PG_VERSION || postgres_old_state=$?
      if [[ "$postgres_old_state" == "0" ]]; then
        echo "❌ 资源键钉值中止：在跑 PostgreSQL 容器实际挂载的数据卷是新模板缺省名 $postgres_volume，但部署 .env 没有 OVO_POSTGRES_VOLUME 键、且旧名卷 postgres_data 存在并含有 PG_VERSION（真实 PostgreSQL 数据目录）——该部署可能正处在「挂新空卷、真库在旧卷」的事故形态，此时钉键会把事故态正式化。"
        echo "   请人工确认数据所在卷后，在 .env 中显式钉入正确卷名再重跑：数据在旧卷 → OVO_POSTGRES_VOLUME=postgres_data；数据确在现行卷 → OVO_POSTGRES_VOLUME=$postgres_volume。"
        return 1
      fi
      if [[ "$postgres_old_state" == "2" ]]; then
        echo "❌ 资源键钉值中止：在跑 PostgreSQL 容器实际挂载的数据卷是新模板缺省名 $postgres_volume、部署 .env 又没有 OVO_POSTGRES_VOLUME 键，而旧名卷 postgres_data 虽存在、其挂载点不可读，无法确认其中是否存有 PG_VERSION（真实 PostgreSQL 数据目录）——按未知处理，不冒「无数据」之名钉键正式化可能的事故态。"
        echo "   请先恢复 Docker 卷读面（docker volume inspect postgres_data 应能给出可读的挂载点），或人工确认数据所在卷后，在 .env 中显式钉入正确卷名再重跑：数据在旧卷 → OVO_POSTGRES_VOLUME=postgres_data；数据确在现行卷 → OVO_POSTGRES_VOLUME=$postgres_volume。"
        return 1
      fi
    fi
    # A2-03：缺省 scope 删除卷存在性回退，与 live scope 同口
    # 径——postgres_data 存在只证明该卷在，不证明它就是本部署
    # PG 的卷；旧实现凭存在性认领，会把无关卷（共存旧面板/
    # 废弃 PG）写进本部署 .env，后续迁移还会把 pgloader 目标
    # 指向异属卷。实读为空一律不写；仅在 PG 模式、或该卷存在
    # （即旧实现会认领的形态）时点名不钉，纯 SQLite 部署无此
    # 形态时保持静默。迁移的 PG 卷候选由 F7-03/F7-04 的登记口
    # 径处理，与此处无关。
    if [[ -n "$postgres_volume" ]]; then
      upsert_env_var .env OVO_POSTGRES_VOLUME "$postgres_volume" || return 1
    elif [[ "$pin_scope" != "live" ]] && { [[ "$(get_current_db_type)" == "postgres" ]] || docker volume inspect postgres_data >/dev/null 2>&1; }; then
      echo "⚠️ 未能实读 PostgreSQL 容器 $postgres_container 在 /var/lib/postgresql/data 的挂载卷名，本次不钉 OVO_POSTGRES_VOLUME 键（不凭 postgres_data 卷的存在性认领——卷在不等于卷属于本部署）；如本部署确为 PostgreSQL，请在 .env 中显式钉入实际 PG 卷名后再重跑"
    fi
  fi
  if [[ "$pin_scope" != "live" ]]; then
    if [[ -z "$(get_env_var OVO_NETWORK || true)" ]]; then
      local network_name="" network_count=0
      network_name=$(docker inspect -f '{{range $k, $v := .NetworkSettings.Networks}}{{$k}}{{"\n"}}{{end}}' "$backend_container" 2>/dev/null || true)
      # R1-01-L1：逐行实读后恰一个网络才钉实读值。旧模板无分隔
      # 拼接——后端挂 ≥2 个网络时钉入的是全部网络名的拼接废串，
      # 重建后部署落到废名新网络、旧网络上的外挂容器与面板断
      # 联。Go 面 inspectLegacyResourceNames 已按「恰一个才钉」
      # 规避并点名此形态。
      # A2-09 残面：多个网络时与 Go 面同口径——选不出唯一部署网
      # 络就不钉键，并点名告警；旧行为静默钉旧缺省 gost-network，
      # 真实网络为自定义名且另挂第二网络的部署会被改钉失联且无
      # 回执。零个（实读为空）仍按本函数「读不到按旧缺省」的既
      # 有契约回退，但同样点名、不静默。
      network_count=$(printf '%s' "$network_name" | grep -c . || true)
      if [[ "$network_count" == "1" ]]; then
        upsert_env_var .env OVO_NETWORK "$network_name" || return 1
      elif [[ "$network_count" -gt 1 ]]; then
        echo "⚠️ 后端 $backend_container 同时挂在多个网络（$(printf '%s' "$network_name" | tr '\n' ' '))，无法唯一判定部署网络，本次不钉 OVO_NETWORK 键；重建将按 Compose 文件的缺省网络处理——如部署使用自定义网络名，请在 .env 中显式钉入 OVO_NETWORK 后再重跑"
      else
        echo "⚠️ 未能实读后端 $backend_container 的网络，本次按模板缺省钉 OVO_NETWORK=$(panel_network_default_name)；如部署使用自定义网络名，请改 .env 后再重跑"
        upsert_env_var .env OVO_NETWORK "$(panel_network_default_name)" || return 1
      fi
    fi
    if [[ -z "$(get_env_var COMPOSE_PROJECT_NAME || true)" ]]; then
      local project_name="${PANEL_COMPOSE_PROJECT:-}"
      if [[ -z "$project_name" ]]; then
        project_name="ovo-panel$(panel_instance_suffix)"
      fi
      upsert_env_var .env COMPOSE_PROJECT_NAME "$project_name" || return 1
    fi
  fi
}

# 改名开关读取（RA-1 L-3 双面口径对齐）：与 Go 面
# identityRenameEnabled 逐字同序——部署 .env 出现
# PANEL_IDENTITY_RENAME 键即以其值为准（键在即赢，含空值），
# 缺键才回退进程环境；仅值 "0" 关闭，其余（含缺失与空值）开
# 启。旧实现只认进程环境：.env 里写的 =0 对脚本面无效、同一部
# 署在两个升级入口的改名决定可相反（数据安全两侧均由钉键兜
# 底，分家的是改名与否本身）。进程环境单独设 0（.env 无此键）
# 仍照旧关闭。
panel_identity_rename_enabled() {
  local flag=""
  # 键在否的判定与 get_env_var/upsert_env_var 同口径（取首个 = 前
  # 段、两侧空白裁剪后逐字相等）：旧实现以 grep '^PANEL_IDENTITY_
  # RENAME=' 锚定行首，行首带空白的写法不命中、静默回落进程环境
  # （缺省开），运维在 .env 里显式写的 =0 被无视、升级流照常改名。
  if [[ -f .env ]] && awk '
    {
      eq = index($0, "=")
      if (eq > 0) {
        rawkey = substr($0, 1, eq - 1)
        gsub(/^[ \t]+|[ \t]+$/, "", rawkey)
        if (rawkey == "PANEL_IDENTITY_RENAME") { found = 1; exit }
      }
    }
    END { exit(found ? 0 : 1) }
  ' .env; then
    flag=$(get_env_var PANEL_IDENTITY_RENAME || true)
  else
    flag="${PANEL_IDENTITY_RENAME:-}"
  fi
  [[ "$flag" != "0" ]]
}

# Change key names only; raw values (including UUIDs and quotes) are preserved.
migrate_panel_env_keys() {
  local tmp
  tmp=$(mktemp .env.rename.XXXXXX) || return 1
  if ! awk '
    FNR==NR { k=$0; sub(/=.*/, "", k); gsub(/^[ \t]+|[ \t]+$/, "", k); present[k]=1; next }
    { k=$0; sub(/=.*/, "", k); gsub(/^[ \t]+|[ \t]+$/, "", k)
      if (k ~ /^FLMX_/) {
        n=k; sub(/^FLMX_/, "OVO_", n)
        if (k == "FLMX_VERSION") print $0
        if (!present[n]) { sub(/FLMX_/, "OVO_"); print }
      } else print
    }' .env .env > "$tmp"; then rm -f "$tmp"; return 1; fi
  chmod --reference=.env "$tmp" || { rm -f "$tmp"; return 1; }
  mv "$tmp" .env
}

# Read the existing connection URL without ever executing it as shell code.
panel_postgres_url_identity() {
  local value
  value=$(get_env_var DATABASE_URL || true)
  case "$value" in postgres://*|postgresql://*) ;; *) return 0 ;; esac
  value="${value#*://}"
  case "$1" in
    POSTGRES_USER) value="${value%%@*}"; value="${value%%:*}" ;;
    POSTGRES_DB) value="${value#*/}"; value="${value%%\?*}" ;;
    *) return 1 ;;
  esac
  # Decode URL escapes with an environment assignment, never eval.
  local decoded="" char hex
  while [[ "$value" == *%* ]]; do
    decoded+="${value%%\%*}"; value="${value#*%}"; hex="${value:0:2}"
    [[ "$hex" =~ ^[0-9a-fA-F]{2}$ ]] || return 1
    printf -v char '%b' "\\x$hex"; decoded+="$char"; value="${value:2}"
  done
  printf '%s' "$decoded$value"
}

panel_pin_postgres_identity() {
  [[ "$(get_current_db_type)" == postgres ]] || return 0
  local key value
  for key in POSTGRES_USER POSTGRES_DB; do
    value=$(get_env_var "$key" || true)
    if [[ -z "$value" ]]; then value=$(panel_postgres_url_identity "$key") || return 1; fi
    if [[ -z "$value" ]]; then
      value=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$PANEL_POSTGRES_CONTAINER" 2>/dev/null | sed -n "s/^${key}=//p" | head -n 1 || true)
    fi
    [[ "$value" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || { echo "❌ 无法确认存量 PostgreSQL 身份 $key，已在重建前中止" >&2; return 1; }
    upsert_env_var .env "$key" "$value" || return 1
  done
}

apply_panel_identity_rename() {
  [[ -f .env ]] || return 0
  if ! panel_identity_rename_enabled; then
    panel_reject_env_dollar_values || return 1
    panel_pin_postgres_identity || return 1
    migrate_panel_env_keys
    return $?
  fi
  # R18-A2-04：改名读容器键，毒化值不得进入改名判定（与 Go 面
  # applyIdentityRename 同门）。
  panel_reject_env_dollar_values || return 1
  panel_pin_postgres_identity || return 1
  local suffix
  suffix=$(panel_instance_suffix)
  local new_backend="${NEW_PANEL_BACKEND_CONTAINER}${suffix}"
  local new_frontend="${NEW_PANEL_FRONTEND_CONTAINER}${suffix}"
  local new_postgres="${NEW_PANEL_POSTGRES_CONTAINER}${suffix}"
  local key_backend key_frontend key_postgres
  key_backend=$(get_env_var PANEL_BACKEND_CONTAINER || true)
  key_frontend=$(get_env_var PANEL_FRONTEND_CONTAINER || true)
  key_postgres=$(get_env_var PANEL_POSTGRES_CONTAINER || true)
  migrate_panel_env_keys || return 1
  local rename_backend="" rename_frontend="" rename_postgres=""
  if [[ -z "$key_backend" || "$key_backend" == "$LEGACY_PANEL_BACKEND_CONTAINER" || "$key_backend" == "$LEGACY2_PANEL_BACKEND_CONTAINER" ]]; then
    rename_backend=1
  fi
  if [[ -z "$key_frontend" || "$key_frontend" == "$LEGACY_PANEL_FRONTEND_CONTAINER" || "$key_frontend" == "$LEGACY2_PANEL_FRONTEND_CONTAINER" ]]; then
    rename_frontend=1
  fi
  if [[ -z "$key_postgres" || "$key_postgres" == "$LEGACY_PANEL_POSTGRES_CONTAINER" || "$key_postgres" == "$LEGACY2_PANEL_POSTGRES_CONTAINER" ]]; then
    rename_postgres=1
  fi
  if [[ -z "$rename_backend" && -z "$rename_frontend" && -z "$rename_postgres" ]]; then
    return 0
  fi
  # 旧实际名取 resolve 已定的进程全局（显式/.env/探测/同代推导的
  # 结果），不取 .env 字面值：缺键时字面为空、实际名靠推导。
  PANEL_IDENTITY_OLD_BACKEND="${PANEL_BACKEND_CONTAINER:-$key_backend}"
  PANEL_IDENTITY_OLD_FRONTEND="${PANEL_FRONTEND_CONTAINER:-$key_frontend}"
  PANEL_IDENTITY_OLD_POSTGRES="${PANEL_POSTGRES_CONTAINER:-$key_postgres}"
  PANEL_IDENTITY_NEW_BACKEND="$new_backend"
  PANEL_IDENTITY_NEW_FRONTEND="$new_frontend"
  PANEL_IDENTITY_NEW_POSTGRES="$new_postgres"
  echo "🏷️ 存量部署身份改名：容器名由旧缺省（$LEGACY_PANEL_BACKEND_CONTAINER / $LEGACY_PANEL_POSTGRES_CONTAINER / $LEGACY_PANEL_FRONTEND_CONTAINER）切换为现行名（$new_backend / $new_postgres / $new_frontend）"
  echo "   只改容器名：数据卷、网络与数据库一律不动；重建后健康检查不过将自动回滚为旧名。"
  # 1) 卷/网络/项目缺失键先钉现行有效值——有效值优先从真实旧容器
  #    实读，必须赶在停删之前：旧实现先删容器后钉键，inspect 对已
  #    删容器恒失败、实读分支在改名主路径上成死代码，钉值恒落回
  #    退名，自定义卷/网络名的无键存量升级后挂空卷却报成功
  #    （RR4-F7-01）。钉键失败也须在删容器之前中止，不留半改名态。
  panel_pin_missing_resource_keys "$PANEL_IDENTITY_OLD_BACKEND" "$PANEL_IDENTITY_OLD_POSTGRES" || return 1
  # D-02 (1)：步骤 2 删旧容器之前，先对将被改用的三个新名做占用预
  # 检——新名须不存在，或即为将被改名的旧容器本身；被异属容器占用
  # 时在删旧容器之前 fail-closed 中止并点名占用者（与新装预检
  # panel_preflight_install_conflicts 的容器名占用检查同口径）。
  # 只检本次真正改名的分量：不改名的分量不启用新名，检它会误报
  # 拦住正常升级。预检通过后定格改名开始时刻，供回滚核对新名容
  # 器归属（见 panel_rollback_remove_renamed_container）。
  if [[ -n "$rename_backend" ]]; then
    panel_preflight_identity_rename_target "$new_backend" "$PANEL_IDENTITY_OLD_BACKEND" "后端" || return 1
  fi
  if [[ -n "$rename_frontend" ]]; then
    panel_preflight_identity_rename_target "$new_frontend" "$PANEL_IDENTITY_OLD_FRONTEND" "前端" || return 1
  fi
  if [[ -n "$rename_postgres" ]]; then
    panel_preflight_identity_rename_target "$new_postgres" "$PANEL_IDENTITY_OLD_POSTGRES" "数据库" || return 1
  fi
  PANEL_IDENTITY_RENAME_EPOCH=$(date +%s)
  # 2) 停并删将被改名的旧容器（先于重建腾空端口与卷挂载）。
  if [[ -n "$rename_backend" ]]; then
    panel_stop_remove_container "$PANEL_IDENTITY_OLD_BACKEND" "$new_backend"
  fi
  if [[ -n "$rename_frontend" ]]; then
    panel_stop_remove_container "$PANEL_IDENTITY_OLD_FRONTEND" "$new_frontend"
  fi
  if [[ -n "$rename_postgres" ]]; then
    panel_stop_remove_container "$PANEL_IDENTITY_OLD_POSTGRES" "$new_postgres"
  fi
  # 3) 身份键写入现行名。
  if [[ -n "$rename_backend" ]]; then
    upsert_env_var .env PANEL_BACKEND_CONTAINER "$new_backend" || return 1
  fi
  if [[ -n "$rename_frontend" ]]; then
    upsert_env_var .env PANEL_FRONTEND_CONTAINER "$new_frontend" || return 1
  fi
  if [[ -n "$rename_postgres" ]]; then
    upsert_env_var .env PANEL_POSTGRES_CONTAINER "$new_postgres" || return 1
  fi
  # 4) 进程全局同步新名，后续重建与健康等待按新名取容器。
  if [[ -n "$rename_backend" ]]; then
    PANEL_BACKEND_CONTAINER="$new_backend"
  fi
  if [[ -n "$rename_frontend" ]]; then
    PANEL_FRONTEND_CONTAINER="$new_frontend"
  fi
  if [[ -n "$rename_postgres" ]]; then
    PANEL_POSTGRES_CONTAINER="$new_postgres"
  fi
  export PANEL_BACKEND_CONTAINER PANEL_FRONTEND_CONTAINER PANEL_POSTGRES_CONTAINER
  PANEL_IDENTITY_RENAMED=1
  echo "✅ 身份改名已写入 .env（回滚点为更新前备份，健康检查不过自动恢复旧名）"
}

resolve_panel_deployment() {
  local backend_explicit=""
  if [[ -n "${PANEL_BACKEND_CONTAINER:-}" ]]; then
    backend_explicit=1
  fi
  local backend_container
  backend_container=$(detect_panel_backend_container) || return 1
  local requested_dir="${PANEL_DEPLOY_DIR:-}"
  local label_dir label_project deploy_dir project_name

  label_dir=$(get_container_compose_label "$backend_container" "com.docker.compose.project.working_dir")
  label_project=$(get_container_compose_label "$backend_container" "com.docker.compose.project")

  # Older in-panel upgrades ran Compose inside a helper container, which left
  # the label pointing at the container path (/opt/ovo-panel) instead of the
  # real deployment. Prefer the current directory when only it has the files.
  if [[ -n "$label_dir" && ! -f "$label_dir/docker-compose.yml" && -f ".env" && -f "docker-compose.yml" ]]; then
    echo "⚠️ 容器标签记录的部署目录 $label_dir 中没有 docker-compose.yml，改用当前目录 $(pwd -P)"
    label_dir=""
  fi

  if [[ -n "$requested_dir" ]]; then
    deploy_dir="$requested_dir"
  elif [[ -n "$label_dir" ]]; then
    deploy_dir="$label_dir"
  elif [[ -f ".env" && -f "docker-compose.yml" ]]; then
    deploy_dir=$(pwd -P)
  else
    echo "❌ 无法识别面板部署目录：未找到容器 Compose 标签，当前目录也没有完整部署配置"
    return 1
  fi

  if [[ ! -d "$deploy_dir" ]]; then
    echo "❌ 面板部署目录不存在：$deploy_dir"
    return 1
  fi
  deploy_dir=$(cd "$deploy_dir" && pwd -P)
  if [[ -n "$label_dir" && -d "$label_dir" ]]; then
    label_dir=$(cd "$label_dir" && pwd -P)
  fi
  if [[ -n "$requested_dir" && -n "$label_dir" && "$deploy_dir" != "$label_dir" ]]; then
    echo "❌ 指定部署目录与运行中容器标签不一致：$deploy_dir != $label_dir"
    return 1
  fi

  project_name="${COMPOSE_PROJECT_NAME:-}"
  if [[ -z "$project_name" && -n "$label_project" ]]; then
    project_name="$label_project"
  fi
  if [[ -n "$project_name" && ! "$project_name" =~ ^[a-z0-9][a-z0-9_-]*$ ]]; then
    echo "❌ Compose 项目名不合法：$project_name"
    return 1
  fi

  PANEL_DEPLOY_DIR="$deploy_dir"
  PANEL_BACKEND_CONTAINER="$backend_container"
  PANEL_POSTGRES_CONTAINER="${PANEL_POSTGRES_CONTAINER:-$(get_env_var PANEL_POSTGRES_CONTAINER "$deploy_dir/.env" || true)}"
  PANEL_POSTGRES_CONTAINER="${PANEL_POSTGRES_CONTAINER:-$(panel_sibling_default "$LEGACY_PANEL_POSTGRES_CONTAINER" "$DEFAULT_PANEL_POSTGRES_CONTAINER")}"
  PANEL_FRONTEND_CONTAINER="${PANEL_FRONTEND_CONTAINER:-$(get_env_var PANEL_FRONTEND_CONTAINER "$deploy_dir/.env" || true)}"
  PANEL_FRONTEND_CONTAINER="${PANEL_FRONTEND_CONTAINER:-$(panel_sibling_default "$LEGACY_PANEL_FRONTEND_CONTAINER" "$NEW_PANEL_FRONTEND_CONTAINER")}"
  PANEL_COMPOSE_PROJECT="$project_name"
  export PANEL_DEPLOY_DIR PANEL_BACKEND_CONTAINER PANEL_POSTGRES_CONTAINER PANEL_FRONTEND_CONTAINER PANEL_COMPOSE_PROJECT
  if [[ -n "$project_name" ]]; then
    COMPOSE_PROJECT_NAME="$project_name"
    export COMPOSE_PROJECT_NAME
  fi

  cd "$PANEL_DEPLOY_DIR"
  echo "📁 部署目录：$PANEL_DEPLOY_DIR"
  if [[ -n "$PANEL_COMPOSE_PROJECT" ]]; then
    echo "📦 Compose 项目：$PANEL_COMPOSE_PROJECT"
  fi

  # 共存守卫（C2-01）：未显式指定后端容器名时，定位到的目录必须确
  # 属本面板。目录定位只靠标签/当前目录，同机另一套面板的部署目录
  # 同样能被定位到——更新/迁移/卸载若在此动手就是误伤他人部署。
  # 归属不成立一律终止、未做任何修改；确为自家部署但用了非标准
  # 镜像来源时，用 PANEL_BACKEND_CONTAINER 显式指定即放行。
  if [[ -z "$backend_explicit" ]] && ! panel_deploy_dir_is_ours "." "$backend_container"; then
    echo "❌ 部署目录 $PANEL_DEPLOY_DIR 不属于本面板：其 Compose 的 image 行未引用本面板镜像、.env 未声明本面板专属后端名，后端容器 $backend_container 也未运行本面板镜像"
    echo "   这可能是同机上另一套面板的部署目录，本脚本不会对其执行更新、迁移或卸载，未做任何修改。"
    echo "   如确为本面板部署（例如改用了自建镜像），请用 PANEL_BACKEND_CONTAINER=<后端容器名> 显式指定后重试。"
    return 1
  fi
}

run_panel_compose() {
  $DOCKER_CMD "$@"
}

validate_panel_update_environment() {
  local key value backend_port frontend_port configured_db_type normalized_db_type db_type database_url postgres_password

  if [[ ! -f ".env" ]]; then
    echo "❌ 部署目录缺少 .env，更新终止"
    return 1
  fi
  if [[ ! -f "docker-compose.yml" ]]; then
    echo "❌ 部署目录缺少 docker-compose.yml，更新终止"
    return 1
  fi

  for key in JWT_SECRET BACKEND_PORT FRONTEND_PORT; do
    value=$(get_env_var "$key" || true)
    if [[ -z "${value//[[:space:]]/}" ]]; then
      echo "❌ .env 中 $key 缺失或为空，更新终止"
      return 1
    fi
  done

  # 端口判读走 get_env_var_raw：I-F1-05 裁定引号包裹同为无效，
  # 与菜单面 resolve_caddy_frontend_port 同口径（见该处注）。
  backend_port=$(get_env_var_raw "BACKEND_PORT" || true)
  frontend_port=$(get_env_var_raw "FRONTEND_PORT" || true)
  if [[ ! "$backend_port" =~ ^[0-9]+$ ]] || (( 10#$backend_port < 1 || 10#$backend_port > 65535 )); then
    echo "❌ BACKEND_PORT 不是有效端口：$backend_port"
    return 1
  fi
  if [[ ! "$frontend_port" =~ ^[0-9]+$ ]] || (( 10#$frontend_port < 1 || 10#$frontend_port > 65535 )); then
    echo "❌ FRONTEND_PORT 不是有效端口：$frontend_port"
    return 1
  fi

  # R18-A2-01：与安装路径 get_config_params 同律——两端口相等即
  # 拒绝（数值比较，前导零同值不漏过）。
  if (( 10#$backend_port == 10#$frontend_port )); then
    echo "❌ BACKEND_PORT 与 FRONTEND_PORT 相同（均为 $backend_port）：两端口必须不同，更新终止"
    return 1
  fi

  configured_db_type=$(get_env_var "DB_TYPE" || true)
  normalized_db_type=$(normalize_db_type "$configured_db_type")
  if [[ -n "$normalized_db_type" && "$normalized_db_type" != "sqlite" && "$normalized_db_type" != "postgres" ]]; then
    echo "❌ DB_TYPE 仅支持 sqlite 或 postgres：$configured_db_type"
    return 1
  fi
  db_type=$(get_current_db_type)
  if [[ "$db_type" == "postgres" ]]; then
    database_url=$(get_env_var "DATABASE_URL" || true)
    postgres_password=$(get_env_var "POSTGRES_PASSWORD" || true)
    if [[ -z "${database_url//[[:space:]]/}" || -z "${postgres_password//[[:space:]]/}" ]]; then
      echo "❌ PostgreSQL 模式要求 DATABASE_URL 和 POSTGRES_PASSWORD 均非空"
      return 1
    fi
  fi

  if ! run_panel_compose -f docker-compose.yml config -q; then
    echo "❌ 当前 Compose 配置校验失败，更新终止"
    return 1
  fi
}

# A1-01：单腿时间帽——回显「单次 --max-time 总重试 --retry-max-time」
# 两个值。无总预算截止（deadline=0）时沿用单腿口径（600s、重试总
# 时长不限＝--retry-max-time 0）；有截止时按剩余量收紧（单次帽不
# 超过 600s、重试总时长不超过剩余量——--max-time 只管单次尝试，
# 重试会逐次重新计时，不加总帽则一腿仍可数倍于剩余预算）。预
# 算耗尽返回 1。
panel_download_leg_cap() {
  local deadline="${1:-0}"
  if (( deadline <= 0 )); then
    printf '600 0'
    return 0
  fi
  local remain=$(( deadline - $(date +%s) ))
  if (( remain <= 0 )); then
    return 1
  fi
  local cap=600
  if (( remain < cap )); then
    cap=$remain
  fi
  printf '%s %s' "$cap" "$remain"
}

# --retry-max-time 的参数组（一行一个参数，无则无输出）：
# --retry-max-time 在 curl 7.66（2019）后才有，老 curl 上探明不
# 支持就返回空组（单次 --max-time 与地板看门狗仍在），不让一
# 个约束参数反噬全部下载。探测走 type -P 找到的真实 curl 二
# 进制加一次带该选项的 --version 调用（未知选项退出码非 0），
# 不用 --help 文本匹配，也避免被调用方打桩的 curl 函数污染。
panel_retry_max_args() {
  local leg_retry_max="$1"
  if (( leg_retry_max > 0 )); then
    local real_curl
    real_curl=$(type -P curl || true)
    if [[ -n "$real_curl" ]] && "$real_curl" --retry-max-time 0 --version >/dev/null 2>&1; then
      printf '%s\n%s\n' "--retry-max-time" "$leg_retry_max"
    fi
  fi
}

# download_verified_via_api <canonical 直链 URL> <dest> <deadline>：
# <资产名>，经 releases/tags JSON 取资产与 .sha256 的 id，再以
# Accept: application/octet-stream 下资产、sha256 比对。URL 不是
# 本仓 release 直链形态即返回 1（调用方回退旧腿）。OVO_VERIFY_
# DOWNLOADS=0 时与 download_verified 同口径跳过校验；.sha256 取
# 不到、格式非法或比对失败时删档 fail-closed（与旧腿同口径）。
# 板镜像白名单不放行 releases/assets/<id>）。
download_verified_via_api() {
  local url="$1" dest="$2" deadline="${3:-0}"
  local rest version file
  case "$url" in
    "https://github.com/${REPO}/releases/download/"*/*) ;;
    *) return 1 ;;
  esac
  rest="${url#https://github.com/${REPO}/releases/download/}"
  version="${rest%%/*}"
  file="${rest#*/}"
  case "$file" in
    ""|*/*|*..*) return 1 ;;
  esac
  if ! panel_validate_explicit_version "$version"; then
    return 1
  fi
  local verify="${OVO_VERIFY_DOWNLOADS:-1}"
  local caps leg_cap leg_retry_max
  if ! caps=$(panel_download_leg_cap "$deadline"); then
    echo "❌ 下载总预算（${OVO_DOWNLOAD_BUDGET_SECONDS:-240}s）已耗尽，整轮下载失败" >&2
    return 1
  fi
  leg_cap="${caps%% *}"
  leg_retry_max="${caps##* }"
  local -a retry_max_args=()
  mapfile -t retry_max_args < <(panel_retry_max_args "$leg_retry_max")
  local json bin_id sha_id
  # P2-01: JSON 取不到时不再静默 return 1——按粘性状态码分流提示
  json=$(github_api_release_json "" "$version" "$leg_cap" 2>/dev/null) || { github_download_failure_hint; return 1; }
  [[ -n "$json" ]] || { github_download_failure_hint; return 1; }
  bin_id=$(github_api_asset_id "$json" "$file") || return 1
  [[ -n "$bin_id" ]] || return 1
  if ! gh_curl "" -fL --retry 3 --retry-delay 2 "${retry_max_args[@]}" --connect-timeout 10 --speed-limit 1024 --speed-time 30 --max-time "$leg_cap" -H 'Accept: application/octet-stream' "https://api.github.com/repos/${REPO}/releases/assets/${bin_id}" -o "$dest"; then
    echo "❌ 下载失败: $url" >&2
    return 1
  fi

  if [ "$verify" = "0" ]; then
    echo "⚠️  跳过校验 (OVO_VERIFY_DOWNLOADS=0): $dest" >&2
    return 0
  fi
  if [ "$verify" != "1" ]; then
    echo "⚠️  OVO_VERIFY_DOWNLOADS 取值无法识别（\"$verify\"），按开启校验处理（仅 0 可关闭）" >&2
  fi
  if ! command -v sha256sum >/dev/null 2>&1; then
    rm -f "$dest"
    echo "❌ 缺少 sha256sum，无法校验下载完整性，拒绝安装（fail-closed）" >&2
    return 1
  fi

  sha_id=$(github_api_asset_id "$json" "$file.sha256") || { rm -f "$dest"; return 1; }
  [[ -n "$sha_id" ]] || { rm -f "$dest"; return 1; }
  local sha_file="${dest}.sha256"
  if ! caps=$(panel_download_leg_cap "$deadline"); then
    rm -f "$dest"
    echo "❌ 下载总预算（${OVO_DOWNLOAD_BUDGET_SECONDS:-240}s）已耗尽，整轮下载失败" >&2
    return 1
  fi
  leg_cap="${caps%% *}"
  leg_retry_max="${caps##* }"
  retry_max_args=()
  mapfile -t retry_max_args < <(panel_retry_max_args "$leg_retry_max")
  if ! gh_curl "" -fL --retry 3 --retry-delay 2 "${retry_max_args[@]}" --connect-timeout 10 --speed-limit 1024 --speed-time 30 --max-time "$leg_cap" -H 'Accept: application/octet-stream' "https://api.github.com/repos/${REPO}/releases/assets/${sha_id}" -o "$sha_file"; then
    rm -f "$dest" "$sha_file"
    echo "❌ 校验文件缺失，拒绝安装: ${url}.sha256" >&2
    echo "   （设置 OVO_VERIFY_DOWNLOADS=0 可跳过，仅用于过渡期）" >&2
    return 1
  fi

  local expected=$(awk '{print $1}' "$sha_file" | tr -d ' \n' | tr 'A-F' 'a-f')
  if ! [[ "$expected" =~ ^[0-9a-f]{64}$ ]]; then
    rm -f "$dest" "$sha_file"
    echo "❌ 校验文件内容无效（不是 64 位 SHA256），拒绝安装: ${url}.sha256" >&2
    return 1
  fi
  local actual=$(sha256sum "$dest" | awk '{print $1}')
  rm -f "$sha_file"

  if [ "$expected" != "$actual" ]; then
    rm -f "$dest"
    echo "❌ 校验失败: $dest" >&2
    echo "   期望: $expected" >&2
    echo "   实际: $actual" >&2
    return 1
  fi

  echo "✅ 校验通过: $dest" >&2
  return 0
}

# R5-B5B D19: 安全下载（带 .sha256 校验，缺失即拒）。
# OVO_VERIFY_DOWNLOADS=0 可跳过，默认开启；旧名 FLVX_VERIFY_DOWNLOADS 的双读已于 2.0.0 退场。
# F-138: 边角组合收紧为 fail-closed——仅显式 "0" 可关闭校验（误填
# true/yes 等不再静默跳过）；缺少 sha256sum 时拒绝（否则空 .sha256 与
# 空 actual 会 ""=="" 误判通过）；.sha256 内容必须是 64 位十六进制。
# A1-01: 第三参 deadline 为整轮下载的绝对截止（epoch 秒，0/缺省
# ＝无总预算）；由 download_verified_routed 按
# OVO_DOWNLOAD_BUDGET_SECONDS 定格后逐路传入，两腿各按剩余量
# 收紧，耗尽即整腿失败、不再换路重试。
download_verified() {
  local url="$1"
  local dest="$2"
  local deadline="${3:-0}"
  # download_verified_routed 恒显式传入）。注意用 ${4-} 而非
  # ${4:-}：空串是合法的直连前缀，不得被当作未传而替换。
  local prefix="${4-__unknown__}"
  local verify="${OVO_VERIFY_DOWNLOADS:-1}"

  # R8-J-A: 本体与下方 .sha256 均加有界重试——旧实现单次尝试，
  # 镜像瞬时故障即整次操作终止（校验腿失败还会删掉已下好的本体）。
  # L2-11（R5-FD）：两腿补超时看门狗——旧实现只有 --retry（只对已
  # 发生的错误重试），TCP 已连通但零字节/涓流的假活慢死路线永不让
  # curl 返回，install/update/migrate/uninstall 的 compose 下载与
  # 脚本自更新（同一函数）全部无限挂死。与 install.sh 本体腿同口
  # 径：连接 10s、1KB/s 地板 30s 无进展判死，另加单次 600s 总界
  # （A1-01 后：整轮另有总预算截止时以剩余量为准，见上）。
  local caps leg_cap leg_retry_max
  if ! caps=$(panel_download_leg_cap "$deadline"); then
    echo "❌ 下载总预算（${OVO_DOWNLOAD_BUDGET_SECONDS:-240}s）已耗尽，整轮下载失败" >&2
    return 1
  fi
  leg_cap="${caps%% *}"
  leg_retry_max="${caps##* }"
  local -a retry_max_args=()
  mapfile -t retry_max_args < <(panel_retry_max_args "$leg_retry_max")
  if ! gh_curl "$prefix" -fL --retry 3 --retry-delay 2 "${retry_max_args[@]}" --connect-timeout 10 --speed-limit 1024 --speed-time 30 --max-time "$leg_cap" -o "$dest" "$url"; then
    if [[ -z "$prefix" ]] && download_verified_via_api "$url" "$dest" "$deadline"; then return 0; fi
    echo "❌ 下载失败: $url" >&2
    return 1
  fi

  if [ "$verify" = "0" ]; then
    echo "⚠️  跳过校验 (OVO_VERIFY_DOWNLOADS=0): $dest" >&2
    return 0
  fi
  if [ "$verify" != "1" ]; then
    echo "⚠️  OVO_VERIFY_DOWNLOADS 取值无法识别（\"$verify\"），按开启校验处理（仅 0 可关闭）" >&2
  fi
  if ! command -v sha256sum >/dev/null 2>&1; then
    rm -f "$dest"
    echo "❌ 缺少 sha256sum，无法校验下载完整性，拒绝安装（fail-closed）" >&2
    return 1
  fi

  # 下载 .sha256 并校验。A1-01：校验腿按本体腿之后的剩余预算
  # 重新收紧（本体腿可能已吃掉大半预算），耗尽同样整腿失败。
  local sha_url="${url}.sha256"
  local sha_file="${dest}.sha256"
  if ! caps=$(panel_download_leg_cap "$deadline"); then
    rm -f "$dest"
    echo "❌ 下载总预算（${OVO_DOWNLOAD_BUDGET_SECONDS:-240}s）已耗尽，整轮下载失败" >&2
    return 1
  fi
  leg_cap="${caps%% *}"
  leg_retry_max="${caps##* }"
  retry_max_args=()
  mapfile -t retry_max_args < <(panel_retry_max_args "$leg_retry_max")
  if ! gh_curl "$prefix" -fL --retry 3 --retry-delay 2 "${retry_max_args[@]}" --connect-timeout 10 --speed-limit 1024 --speed-time 30 --max-time "$leg_cap" -o "$sha_file" "$sha_url"; then
    rm -f "$dest" "$sha_file"
    echo "❌ 校验文件缺失，拒绝安装: $sha_url" >&2
    echo "   （设置 OVO_VERIFY_DOWNLOADS=0 可跳过，仅用于过渡期）" >&2
    return 1
  fi

  local expected=$(awk '{print $1}' "$sha_file" | tr -d ' \n' | tr 'A-F' 'a-f')
  if ! [[ "$expected" =~ ^[0-9a-f]{64}$ ]]; then
    rm -f "$dest" "$sha_file"
    echo "❌ 校验文件内容无效（不是 64 位 SHA256），拒绝安装: $sha_url" >&2
    return 1
  fi
  local actual=$(sha256sum "$dest" | awk '{print $1}')
  rm -f "$sha_file"

  if [ "$expected" != "$actual" ]; then
    rm -f "$dest"
    echo "❌ 校验失败: $dest" >&2
    echo "   期望: $expected" >&2
    echo "   实际: $actual" >&2
    return 1
  fi

  echo "✅ 校验通过: $dest" >&2
  return 0
}

# corroborate_download_anchor <canonical URL> <dest> <获胜前缀>：
# L8-F-02 第二锚（脚本面，与后端 system_upgrade 的
# corroborateReleaseAssetChecksum、agent 侧 corroborateUpgrade
# Checksum 同口径）：download_verified 的校验值与本体同源同次
# 取得，单个镜像失陷即可自洽篡改（本体与 .sha256 一起换）。这
# 里从路线表内与获胜线路不同的一条线路重取同一资产的 .sha256，
# 与落盘本体的实际哈希（已由第一锚证明与获胜线路校验值一致）
# 比对：
#   - 异路给出不同的合法哈希 → 硬失败（返回 1），调用方删档整
#     单中止，不换路重试；
#   - 异路内容不是合法 64 位 SHA256 → 只废该路，继续问下一路；
#   - 全部异路都给不出合法校验值 → R2-01-01 起与 install.sh 的
#     corroborate_binary_anchor（A3-03）同口径分层收口：获胜线
#     路是第三方代理 → fail-closed（返回 1，调用方删档整单中
#     止）——单个代理喂自洽（资产，.sha256）对正是第二锚要防
#     的形态，降级等于没防；仅两类形态保留点名降级（返回
#     0）：路线表只有一条运维显式指定路线（无候选）、或获胜线
#     路为直连（规范源）。
# 脚本面的边界（如实写明）：① 路线表只有一条时先按下载主流程
# 同款机制 extend 补测一次（仅 stage 1 直连短路形态扩得动；
# PROXY_ENABLED=false / PROXY_URL 覆盖是运维显式单路，无候选
# 可扩，直接降级点名）；② 整轮复核共用 20s 总界（与 Go 两侧同
# 值），逐路 --max-time 取剩余量与 10s 的较小者；③
# OVO_VERIFY_DOWNLOADS=0 时运维已整体关闭校验，第二锚随第一
# 锚一并跳过（显式逃生口，不是静默降级）。
corroborate_download_anchor() {
  local url="$1" dest="$2" winner="$3"
  local verify="${OVO_VERIFY_DOWNLOADS:-1}"
  if [ "$verify" = "0" ]; then
    return 0
  fi
  if ! command -v sha256sum >/dev/null 2>&1; then
    # download_verified 在缺 sha256sum 时已 fail-closed 拒绝，能
    # 走到这里只剩校验被改道等异常组合：无从复核，点名降级。
    echo "⚠️ 跨线路锚复核已降级：缺少 sha256sum 无法复核校验值，按单锚继续（L8-F-02）" >&2
    return 0
  fi
  local actual
  actual=$(sha256sum "$dest" | awk '{print $1}')
  local -a candidates=()
  local prefix
  for prefix in "${DOWNLOAD_ROUTES[@]}"; do
    [[ "$prefix" == "$winner" ]] && continue
    candidates+=("$prefix")
  done
  if [[ ${#candidates[@]} -eq 0 ]] && extend_download_routes; then
    for prefix in "${DOWNLOAD_ROUTES[@]}"; do
      [[ "$prefix" == "$winner" ]] && continue
      candidates+=("$prefix")
    done
  fi
  local deadline=$(( $(date +%s) + 20 ))
  local got tmp remain max_time fetched
  for prefix in "${candidates[@]}"; do
    remain=$(( deadline - $(date +%s) ))
    if (( remain <= 0 )); then
      break
    fi
    max_time=10
    if (( remain < max_time )); then max_time=$remain; fi
    tmp=$(mktemp) || continue
    fetched=0
    if [[ -z "$prefix" ]]; then
      # 被 github.com 直链端点 404 拒收），改走 API 取同一资产；
      # API 取不到视为该路线失败，继续下一候选/降级分支。
      if api_fetch_sha256_for_url "$url" "$tmp" "$max_time"; then
        fetched=1
      fi
    elif gh_curl "$prefix" -fsSL --connect-timeout 5 --max-time "$max_time" -o "$tmp" "$(route_url "$prefix" "$url").sha256" 2>/dev/null; then
      fetched=1
    fi
    if (( fetched )); then
      got=$(awk '{print $1}' "$tmp" | tr -d ' \n' | tr 'A-F' 'a-f')
      rm -f "$tmp"
      if [[ "$got" =~ ^[0-9a-f]{64}$ ]]; then
        if [[ "$got" != "$actual" ]]; then
          echo "❌ 跨线路锚复核失败：校验文件经两条不同线路获取的结果不一致，已中止（L8-F-02 第二锚）" >&2
          echo "   本体实际哈希（第一锚已验）: $actual" >&2
          echo "   异路（${prefix:-直连}）校验值: $got" >&2
          return 1
        fi
        echo "✅ 跨线路锚复核通过（第二线路: ${prefix:-直连}）" >&2
        return 0
      fi
    else
      rm -f "$tmp"
    fi
  done
  # R2-01-01: 异路全部给不出合法校验值时的分层收口（口径见函数
  # 头注，与 install.sh A3-03 一致）。
  if [[ ${#candidates[@]} -eq 0 ]]; then
    echo "⚠️ 跨线路锚复核已降级：路线表只有一条运维指定路线、无异路可复核，按单锚继续（L8-F-02）" >&2
    return 0
  fi
  if [[ -z "$winner" ]]; then
    echo "⚠️ 跨线路锚复核已降级：其他线路均未给出校验值；获胜线路为直连（规范源），按单锚继续（L8-F-02）" >&2
    return 0
  fi
  echo "❌ 跨线路锚复核失败：获胜线路为第三方代理、其他线路均未给出合法校验值，拒绝下载（R2-01-01：第二锚 fail-closed，不降级单锚）" >&2
  return 1
}

# download_verified_routed <canonical URL> <dest>：按内置路线表逐个
# 以 download_verified 下载（资产 + .sha256 同源同腿、fail-closed
# 口径不变），首个成功即用；阶段 1 路线全败时补测代理排名续切。
# 获胜后另经 corroborate_download_anchor 异路复核第二锚
# （L8-F-02）：不一致删档整单中止；第三方代理胜出且无异路复
# 核时同样 fail-closed 中止（R2-01-01），仅直连胜出/运维显式
# 单路时点名降级不拦截。
# A1-01：整轮总预算（缺省 240s，OVO_DOWNLOAD_BUDGET_SECONDS 可
# 调，与 install.sh 的 download_agent_binary 同名同值同口径）——
# 旧实现只有单腿界（600s×重试×本体/校验双腿×约 10 路线），高于
# 1KB/s 地板的涓流路线能把一次下载拖到小时级且永不中止。现入
# 口定格截止、逐路逐腿按剩余量收紧，耗尽即整轮点名失败。第二
# 锚复核自有 20s 总界（见 corroborate_download_anchor），不在
# 本预算内重复计扣。
download_verified_routed() {
  local url="$1"
  local dest="$2"
  ensure_download_routes
  local download_budget
  download_budget=$(panel_budget_seconds "${OVO_DOWNLOAD_BUDGET_SECONDS:-240}" "OVO_DOWNLOAD_BUDGET_SECONDS") || return 1
  local deadline=$(( $(date +%s) + download_budget ))
  local prefix
  while :; do
    for prefix in "${DOWNLOAD_ROUTES[@]}"; do
      if (( $(date +%s) >= deadline )); then
        echo "❌ 下载总预算（${OVO_DOWNLOAD_BUDGET_SECONDS:-240}s）已耗尽，整轮下载失败" >&2
        return 1
      fi
      if download_verified "$(route_url "$prefix" "$url")" "$dest" "$deadline" "$prefix"; then
        if ! corroborate_download_anchor "$url" "$dest" "$prefix"; then
          rm -f "$dest"
          return 1
        fi
        return 0
      fi
    done
    extend_download_routes || break
  done
  github_download_failure_hint
  return 1
}

download_panel_update_compose() {
  local compose_url="$1"

  UPDATE_COMPOSE_CANDIDATE=$(mktemp "$PANEL_DEPLOY_DIR/.docker-compose.yml.update.XXXXXX")
  if ! download_verified_routed "$compose_url" "$UPDATE_COMPOSE_CANDIDATE"; then
    rm -f "$UPDATE_COMPOSE_CANDIDATE"
    UPDATE_COMPOSE_CANDIDATE=""
    echo "❌ 下载最新 Compose 配置失败，更新终止"
    return 1
  fi
  if [[ ! -s "$UPDATE_COMPOSE_CANDIDATE" ]]; then
    rm -f "$UPDATE_COMPOSE_CANDIDATE"
    UPDATE_COMPOSE_CANDIDATE=""
    echo "❌ 下载的 Compose 配置为空，更新终止"
    return 1
  fi
}

# R8-011：compose 内容校验的唯一实现，与 upgrade.md 面板节「落盘前
# 内容校验」四要件对齐——合法 YAML 且可被 compose 解析（config -q）、
# 含 services、且包含预期的 backend 与 frontend 两个服务
# （config --services 逐行精确匹配）。旧实现更新路径只有 config -q
# （不验两服务存在），首装/迁移路径更是下载直落盘、零内容校验，坏
# compose 只在 up 拉起时才暴露。三条落盘路径（首装/菜单更新/迁移补
# 下载）共用此函数，不许再各写一份弱化版。
validate_panel_compose_content() {
  local file="$1"
  local version="$2"
  local services
  # HF-200-01：随版模板中 BACKEND_PORT/FRONTEND_PORT/JWT_SECRET 三键无
  # 默认值，而本校验发生在 .env 落盘之前（新装路径）——仅传版本号会让
  # compose 把 "${BACKEND_PORT}:6365" 等端口映射展开为空主机端口，把
  # 合法模板误判为 ports 类型非法、新装在校验步终止（2.0.0 实机报障）。
  # 取值优先级：当前 shell 已收集值（新装问答）＞ 部署目录 .env 现值
  # （更新/迁移路径）＞ 安装缺省端口；JWT 缺省用占位值，仅供结构校验。
  local backend_port="${BACKEND_PORT:-}" frontend_port="${FRONTEND_PORT:-}" jwt_secret="${JWT_SECRET:-}"
  if [[ -z "$backend_port" ]]; then backend_port=$(get_env_var "BACKEND_PORT" || true); fi
  if [[ -z "$frontend_port" ]]; then frontend_port=$(get_env_var "FRONTEND_PORT" || true); fi
  if [[ -z "$jwt_secret" ]]; then jwt_secret=$(get_env_var "JWT_SECRET" || true); fi
  backend_port="${backend_port:-6365}"
  frontend_port="${frontend_port:-6366}"
  jwt_secret="${jwt_secret:-ovo-compose-validate-placeholder}"
  if ! OVO_VERSION="$version" BACKEND_PORT="$backend_port" FRONTEND_PORT="$frontend_port" JWT_SECRET="$jwt_secret" run_panel_compose -f "$file" config -q; then
    return 1
  fi
  if ! services=$(OVO_VERSION="$version" BACKEND_PORT="$backend_port" FRONTEND_PORT="$frontend_port" JWT_SECRET="$jwt_secret" run_panel_compose -f "$file" config --services 2>/dev/null); then
    return 1
  fi
  # INT-01: 服务名比对走 herestring，不用管道 grep——pipefail 下
  # grep -qx 匹配即退会让 printf 吃 SIGPIPE 把命中翻成未命中（同
  # panel_compose_references_own_image 的纪律，套件 #155 实证）。
  if ! grep -qx "backend" <<< "$services"; then
    return 1
  fi
  if ! grep -qx "frontend" <<< "$services"; then
    return 1
  fi
}

validate_panel_update_compose() {
  if ! validate_panel_compose_content "$UPDATE_COMPOSE_CANDIDATE" "$LATEST_VERSION"; then
    echo "❌ 新 Compose 配置校验失败（须为合法 Compose 文件且包含 backend 与 frontend 服务），更新终止"
    return 1
  fi
}

# R9-11: 更新备份/强制重装备份的保留份数。单份更新备份含 .env
# （JWT_SECRET/数据库口令）与全量 DB，是密钥级副本，份数必须有
# 界；3 份覆盖「当前＋前两次」的回退窗口（连续升级排障的实际需
# 要），同时把磁盘占用与密钥副本留置量一并钉死。
BACKUP_RETENTION_KEEP=3

# R9-11: 时间戳命名备份的保留轮换。只保留最近 keep 份、删更旧
# 的；更新备份目录（backups/panel-update-*）与强制重装的
# .env.bak.<ts> / docker-compose.yml.bak.<ts> 同口径共用。轮换
# 是收尾清理动作：单项失败只告警点名，不阻断主流程。
# I-C4-06: 排序键是 mtime（旧→新）、同秒并列以名序兜底，不再按
# 名字典序——名字携带未来时间戳的备份（墙钟曾被拨快期间生成等
# 形态）若按名排序会永久占住一个保留槽（真实保留份数被静默压
# 到 keep-1），按其落盘 mtime 排序则回到正常年龄序。
prune_timestamped_backups() {
  local keep="$1"
  shift
  local -a items=()
  local item mtime
  for item in "$@"; do
    if [[ -e "$item" ]]; then
      items+=("$item")
    fi
  done
  local total="${#items[@]}"
  if (( total <= keep )); then
    return 0
  fi
  local -a sorted=()
  mapfile -t sorted < <(
    for item in "${items[@]}"; do
      mtime=$(stat -c %Y -- "$item" 2>/dev/null) || mtime=0
      printf '%s\t%s\n' "$mtime" "$item"
    done | LC_ALL=C sort -t $'\t' -k1,1n -k2,2 | cut -f2-
  )
  local i remove_count=$((total - keep))
  for (( i = 0; i < remove_count; i++ )); do
    rm -rf "${sorted[i]}" || echo "⚠️ 清理旧备份失败：${sorted[i]}（可手动删除）"
  done
}

backup_sqlite_for_update() (
  local destination="$1"
  local running paused="false"

  cleanup_paused_backend() {
    if [[ "$paused" == "true" ]]; then
      docker unpause "$PANEL_BACKEND_CONTAINER" >/dev/null 2>&1 || true
    fi
  }
  trap cleanup_paused_backend EXIT

  running=$(docker inspect -f '{{.State.Running}}' "$PANEL_BACKEND_CONTAINER" 2>/dev/null || true)
  if [[ "$running" == "true" ]]; then
    if ! docker pause "$PANEL_BACKEND_CONTAINER" >/dev/null; then
      echo "❌ 暂停后端以创建一致性 SQLite 备份失败"
      return 1
    fi
    paused="true"
  fi

  mkdir -p "$destination"
  if ! docker cp "$PANEL_BACKEND_CONTAINER:/app/data/." "$destination"; then
    echo "❌ SQLite 数据备份失败"
    return 1
  fi

  # R9-11: github-cache 是可弃缓存（本体有独立的 2GB 上限 LRU 淘
  # 汰、缺失自动重建），不进更新备份——整目录复制会让单份备份连
  # 带最高约 2GB 纯缓存，备份体积失控。复制完成后定点剔除，存
  # 档内不含该目录。
  rm -rf "$destination/github-cache"

  if [[ "$paused" == "true" ]] && ! docker unpause "$PANEL_BACKEND_CONTAINER" >/dev/null; then
    echo "❌ SQLite 备份完成，但恢复后端运行失败"
    return 1
  fi
  paused="false"
)

backup_postgres_for_update() {
  local destination="$1"
  local postgres_db postgres_user

  postgres_db=$(get_env_var "POSTGRES_DB" || true)
  if [[ -z "$postgres_db" ]]; then postgres_db=$(panel_postgres_url_identity POSTGRES_DB) || return 1; fi
  postgres_user=$(get_env_var "POSTGRES_USER" || true)
  if [[ -z "$postgres_user" ]]; then postgres_user=$(panel_postgres_url_identity POSTGRES_USER) || return 1; fi
  # F1-02：缺键回退不得凭空写旧名——PG 的库名/用户名在卷首次初
  # 始化时固化，运行中的 postgres 容器环境即当时的实际值，先实
  # 读容器环境；实读也无才回退现行模板缺省 ovo_panel（旧实现恒
  # 回退旧名 flux_panel，与模板缺省和迁移路径的分流口径都不一
  # 致，缺键部署 pg_dump 必以错名失败且回执不点名所用名）。
  if [[ -z "$postgres_db" ]]; then
    postgres_db=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$PANEL_POSTGRES_CONTAINER" 2>/dev/null | sed -n 's/^POSTGRES_DB=//p' | head -n 1 || true)
  fi
  if [[ -z "$postgres_user" ]]; then
    postgres_user=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$PANEL_POSTGRES_CONTAINER" 2>/dev/null | sed -n 's/^POSTGRES_USER=//p' | head -n 1 || true)
  fi
  postgres_db=${postgres_db:-ovo_panel}
  postgres_user=${postgres_user:-ovo_panel}

  if ! docker exec "$PANEL_POSTGRES_CONTAINER" pg_dump -U "$postgres_user" "$postgres_db" > "$destination"; then
    rm -f "$destination"
    echo "❌ PostgreSQL 数据备份失败（pg_dump 目标：容器 $PANEL_POSTGRES_CONTAINER、用户 $postgres_user、数据库 $postgres_db；请核对 .env 的 POSTGRES_USER/POSTGRES_DB 与该容器实际初始化的库名/用户名是否一致）"
    return 1
  fi
  if [[ ! -s "$destination" || ! -r "$destination" ]] || ! grep -q '^-- PostgreSQL database dump$' "$destination" || ! grep -q '^-- PostgreSQL database dump complete$' "$destination"; then
    rm -f "$destination"
    echo "❌ PostgreSQL 数据备份缺少 pg_dump 标准头或完成标记，中止更新（未停止后端、未重建容器）"
    return 1
  fi
}

# 更新回滚的数据库恢复面（R18-A2-05）：create_panel_update_backup
# 采集的数据库备份（postgres.sql / sqlite/ 目录）此前只被采集、
# 从未被回滚消费——新版本后端启动时已执行前向 schema 迁移、随后
# 健康检查失败时，旧容器跑在新 schema 上，迁移含改名/删列等非后
# 向兼容变更即持续不可用，直到操作员手工恢复数据库。两恢复函数
# 由 rollback_panel_update 在“重建已开始”时调用（见该处门控）：
# 恢复失败即回滚失败（不带病拉起旧后端），备份保留、人工恢复法
# 在回执中点名。

# 停容器（恢复前防写入）：容器不存在即无须停（返回 0）；在册而
# 停失败即返回 1——不得在活写者眼皮底下替换数据库文件。
panel_stop_container_if_present() {
  local target="$1"
  [[ -n "$target" ]] || return 1
  if ! docker inspect "$target" >/dev/null 2>&1; then
    return 0
  fi
  if ! docker stop -t 30 "$target" >/dev/null 2>&1; then
    echo "❌ 恢复数据库前停止容器 $target 失败（容器在册但停不下来），本次回滚中止、数据库未动；备份保留在 $UPDATE_BACKUP_DIR，请人工处理后重试"
    return 1
  fi
  return 0
}

# SQLite 恢复：停后端后，把备份目录整体拷回数据卷（先清卷内旧
# 内容再拷——新版本可能已在卷内留下前向迁移后的 gost.db/-wal 与
# 新文件，只覆盖同名文件会残留新版 -wal，SQLite 下次打开即把旧
# 库与新版 WAL 混用）。备份须含 gost.db（缺失即 fail-closed，
# 卷一字不动）；卷名由调用方传入（update_panel 在重建前定格的钉
# 键后有效卷名，见 UPDATE_ROLLBACK_SQLITE_VOLUME——备份 .env 是
# 钉键前的、无键时不能再从恢复后的 .env 推导）。文件模式随备份
# 原样（cp -a，不另改权：该模式即备份时刻的运行模式）。
restore_sqlite_for_update() {
  local backup_dir="$1" volume="$2"
  local backend_container="${PANEL_BACKEND_CONTAINER:-$DEFAULT_PANEL_BACKEND_CONTAINER}"
  if [[ ! -f "$backup_dir/gost.db" ]]; then
    echo "❌ 更新备份 $backup_dir 中缺少 gost.db，无法恢复 SQLite 数据库（卷未动；备份保留，请人工恢复：停后端后把该目录拷回数据卷 $volume）"
    return 1
  fi
  if [[ -z "$volume" ]]; then
    echo "❌ 未给出 SQLite 数据卷名，无法恢复数据库（卷未动；备份保留在 $backup_dir，请人工恢复）"
    return 1
  fi
  panel_stop_container_if_present "$backend_container" || return 1
  if ! docker run --rm -v "$volume":/data -v "$backup_dir":/backup "$OVO_MIGRATE_ALPINE_IMAGE" sh -c 'rm -rf /data/* /data/.[!.]* /data/..?* 2>/dev/null; cp -a /backup/. /data/'; then
    echo "❌ SQLite 数据库回滚恢复失败（备份 $backup_dir 未能拷回卷 $volume，卷内可能为新旧混合态；备份保留，请人工恢复后重跑更新）"
    return 1
  fi
  echo "↩️ 已恢复更新前 SQLite 数据库（备份：$backup_dir，卷：$volume）"
  return 0
}

# PostgreSQL 恢复：停后端后，删库重建再以备份的 pg_dump 导入。
# 库名/用户名口径与 backup_postgres_for_update 一致（.env 键优先、
# 缺键实读容器环境、仍无回退模板缺省 ovo_panel）；连接串不走
# 命令行（psql 与 pg_dump 同走容器内本地信任认证，不拼口令）。
# 库名/用户名须过标识符合法性（进 SQL 双引号标识符，非法即拒）。
restore_postgres_for_update() {
  local backup_file="$1"
  local postgres_db postgres_user pg_container backend_container
  if [[ ! -s "$backup_file" ]]; then
    echo "❌ 更新备份 $backup_file 缺失或为空，无法恢复 PostgreSQL 数据库（库未动；备份保留，请人工恢复：停后端后 psql < $backup_file）"
    return 1
  fi
  if [[ ! -r "$backup_file" ]] || ! grep -q '^-- PostgreSQL database dump$' "$backup_file" || ! grep -q '^-- PostgreSQL database dump complete$' "$backup_file"; then
    echo "❌ 更新备份 $backup_file 不可读或缺少 pg_dump 标准头/完成标记，拒绝恢复 PostgreSQL 数据库（库未动；备份保留，请人工核查）"
    return 1
  fi
  postgres_db=$(get_env_var "POSTGRES_DB" || true)
  if [[ -z "$postgres_db" ]]; then postgres_db=$(panel_postgres_url_identity POSTGRES_DB) || return 1; fi
  postgres_user=$(get_env_var "POSTGRES_USER" || true)
  if [[ -z "$postgres_user" ]]; then postgres_user=$(panel_postgres_url_identity POSTGRES_USER) || return 1; fi
  pg_container="${PANEL_POSTGRES_CONTAINER:-$DEFAULT_PANEL_POSTGRES_CONTAINER}"
  backend_container="${PANEL_BACKEND_CONTAINER:-$DEFAULT_PANEL_BACKEND_CONTAINER}"
  if [[ -z "$postgres_db" ]]; then
    postgres_db=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$pg_container" 2>/dev/null | sed -n 's/^POSTGRES_DB=//p' | head -n 1 || true)
  fi
  if [[ -z "$postgres_user" ]]; then
    postgres_user=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$pg_container" 2>/dev/null | sed -n 's/^POSTGRES_USER=//p' | head -n 1 || true)
  fi
  postgres_db=${postgres_db:-ovo_panel}
  postgres_user=${postgres_user:-ovo_panel}
  if [[ ! "$postgres_db" =~ ^[A-Za-z_][A-Za-z0-9_]*$ || ! "$postgres_user" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]]; then
    echo "❌ PostgreSQL 库名/用户名非法（$postgres_db/$postgres_user，仅允许字母/数字/下划线且首字符非数字），拒绝恢复数据库（库未动；备份保留在 $backup_file，请人工恢复）"
    return 1
  fi
  panel_stop_container_if_present "$backend_container" || return 1
  if ! docker exec "$pg_container" psql -U "$postgres_user" -d postgres -v ON_ERROR_STOP=1 -c "DROP DATABASE IF EXISTS \"$postgres_db\";" >/dev/null 2>&1; then
    echo "❌ PostgreSQL 数据库回滚恢复失败（DROP DATABASE $postgres_db 未成；库未动，备份保留在 $backup_file，请人工恢复）"
    return 1
  fi
  if ! docker exec "$pg_container" psql -U "$postgres_user" -d postgres -v ON_ERROR_STOP=1 -c "CREATE DATABASE \"$postgres_db\";" >/dev/null 2>&1; then
    echo "❌ PostgreSQL 数据库回滚恢复失败（CREATE DATABASE $postgres_db 未成；库已被删、备份保留在 $backup_file，请人工导入恢复：psql -U $postgres_user -d $postgres_db < $backup_file）"
    return 1
  fi
  if ! docker exec -i "$pg_container" psql -U "$postgres_user" -d "$postgres_db" -v ON_ERROR_STOP=1 < "$backup_file" >/dev/null 2>&1; then
    echo "❌ PostgreSQL 数据库回滚恢复失败（备份 $backup_file 导入未成；库为空库态，备份保留，请人工导入恢复：psql -U $postgres_user -d $postgres_db < $backup_file）"
    return 1
  fi
  echo "↩️ 已恢复更新前 PostgreSQL 数据库（备份：$backup_file，库：$postgres_db）"
  return 0
}

create_panel_update_backup() {
  local db_type="$1"
  local timestamp

  timestamp=$(date '+%Y%m%d-%H%M%S')
  if ! (umask 077 && mkdir -p "$PANEL_DEPLOY_DIR/backups"); then
    echo "❌ 创建更新备份目录失败"
    return 1
  fi
  UPDATE_BACKUP_DIR=$(umask 077 && mktemp -d "$PANEL_DEPLOY_DIR/backups/panel-update-$timestamp.XXXXXX") || {
    echo "❌ 创建更新备份目录失败"
    return 1
  }
  if ! cp -p .env docker-compose.yml "$UPDATE_BACKUP_DIR/"; then
    echo "❌ 备份面板配置失败"
    return 1
  fi

  if [[ "$db_type" == "postgres" ]]; then
    backup_postgres_for_update "$UPDATE_BACKUP_DIR/postgres.sql" || return 1
  else
    backup_sqlite_for_update "$UPDATE_BACKUP_DIR/sqlite" || return 1
  fi
  echo "💾 更新备份：$UPDATE_BACKUP_DIR"
  # R9-11: 备份轮换——此前每次更新留一整份且只在整机卸载时才删，
  # 更新 N 次留 N 份，磁盘与密钥副本双双无界增长。新备份落成后
  # 按 mtime 保留最近 BACKUP_RETENTION_KEEP 份（含本次），更旧的
  # 删除（排序口径见 prune_timestamped_backups 的 I-C4-06 注：
  # mtime 旧→新、同秒以名序兜底，不按名字典序）。
  prune_timestamped_backups "$BACKUP_RETENTION_KEEP" "$PANEL_DEPLOY_DIR/backups"/panel-update-*
}

pull_panel_update_images() {
  local db_type="$1"
  local pull_log pull_rc=0

  # 般失败不点名登录；旧实现只传回非零码，更新回执与 pull 原文
  # 都不区分根因。
  pull_log=$(mktemp) || return 1
  if [[ "$db_type" == "postgres" ]]; then
    OVO_VERSION="$LATEST_VERSION" run_panel_compose -f "$UPDATE_COMPOSE_CANDIDATE" pull backend frontend postgres >"$pull_log" 2>&1 || pull_rc="$?"
  else
    OVO_VERSION="$LATEST_VERSION" run_panel_compose -f "$UPDATE_COMPOSE_CANDIDATE" pull backend frontend >"$pull_log" 2>&1 || pull_rc="$?"
  fi
  if [[ "$pull_rc" != "0" ]]; then
    cat "$pull_log"
    if panel_pull_log_is_ghcr_auth_failure "$pull_log"; then
      echo "❌ 镜像拉取被 GHCR 拒绝（网络不可达或目标公开镜像不存在），现有服务保持运行"
      panel_print_image_download_guidance
    fi
    rm -f "$pull_log"
    return 1
  fi
  rm -f "$pull_log"
  return 0
}

# GARBAGE-AUDIT A1：升级收尾定点删除旧版本镜像。此前两条升级路径
# 都只拉新、换容器，全程零清理，backend/frontend 用版本号 tag、
# 每版都是新镜像对象，旧版逐版无界累积（约 0.2–0.5 GB/版）。
# 删除面严格定点：仅本面板发布前缀（panel_image_prefix）下、镜像
# 名为现行 backend/frontend 名或旧仓名形态（ovo-flux-panel-
# backend、flvx-flux-panel-backend）、且 tag 恰为升级前版本者。
# 调用点在健康检查与卷名自检全过之后；现行版本与 latest 永不入
# 列（同版本重装时 old==new 直接跳过）；数据卷与任何其他镜像一
# 律不动。删除失败（镜像仍被残留容器占用等）只告警、不回滚已
# 经通过健康检查的升级。
cleanup_old_panel_images_after_update() {
  local old_version="$1" new_version="$2"
  if [[ -z "$old_version" || "$old_version" == "$new_version" ]]; then
    return 0
  fi
  if [[ "$old_version" == "latest" ]] || ! panel_validate_explicit_version "$old_version"; then
    echo "⚠️ 升级前版本 tag「${old_version}」不可定点解析，跳过旧镜像清理（升级不受影响）"
    return 0
  fi
  local prefix name ref
  for prefix in "$(panel_image_prefix)" "ghcr.io/iiiiiiiii7125-art/"; do
  for name in ovo-panel-backend ovo-panel-postgres ovo-vite-frontend flmx-panel-backend flmx-panel-postgres flmx-panel-frontend flmx-flux-panel-backend flmx-vite-frontend flvx-flux-panel-backend; do
    if [[ "$prefix" == "ghcr.io/iiiiiiiii7125-art/" && "$name" == ovo-* ]]; then continue; fi
    ref="${prefix}${name}:${old_version}"
    if docker image inspect "$ref" >/dev/null 2>&1; then
      if docker rmi "$ref" >/dev/null 2>&1; then
        echo "🧹 已删除旧版本镜像：$ref"
      else
        echo "⚠️ 旧版本镜像删除失败（可能仍被残留容器占用），已跳过：$ref（升级不受影响，可稍后手动 docker rmi 清理）"
      fi
    fi
  done
  done
}

# FIX2-C #1（V6-01）：升级替换 compose 前，把存量 compose 的网络名
# 与子网搬进候选文件。FIX-G 已把模板子网改为 172.30.0.0/16，但那
# 只应作用于全新安装；整份覆写会连在用子网一起换掉，等于升级即
# 重建面板网络（容器 IP 全变、可信代理判定随子网是否 RFC1918 静默
# 翻转）。规则与面板内升级（preserveComposeNetworks）一致：存量有
# 子网就整体搬入；存量无显式子网则删掉候选的子网行、不强加模板
# 子网；存量无 networks 段则不动候选。best-effort：任何一步失败都
# 不阻断升级本身（行为不劣于此前的整份覆写）。
# 用法：preserve_compose_networks <candidate> <current>
preserve_compose_networks() {
  local candidate="$1" current="$2"
  [[ -f "$candidate" && -f "$current" ]] || return 0
  grep -q "^networks:" "$current" || return 0

  # networks 是模板的最后一个顶层段；段内抽网络名与全部子网。
  local old_name old_subnets
  old_name=$(awk '
    /^networks:/ { in_net=1; next }
    in_net && /^[^[:space:]#]/ { in_net=0 }
    in_net && /^    name:/ { sub(/^    name:[[:space:]]*/, ""); print; exit }
  ' "$current")
  old_subnets=$(awk '
    /^networks:/ { in_net=1; next }
    in_net && /^[^[:space:]#]/ { in_net=0 }
    in_net && /- subnet:/ { sub(/.*- subnet:[[:space:]]*/, ""); print }
  ' "$current")

  local tmp
  tmp=$(mktemp) || return 0
  if ! OLD_NAME="$old_name" OLD_SUBNETS="$old_subnets" awk '
    BEGIN {
      old_name = ENVIRON["OLD_NAME"]
      n = split(ENVIRON["OLD_SUBNETS"], subs, "\n")
      if (n == 1 && subs[1] == "") n = 0
      emitted = 0
    }
    /^networks:/ { in_net=1; print; next }
    in_net && /^[^[:space:]#]/ { in_net=0 }
    in_net && /^    name:/ && old_name != "" {
      print "    name: " old_name
      next
    }
    in_net && /- subnet:/ {
      if (!emitted) {
        indent = $0
        sub(/- subnet:.*/, "", indent)
        for (i = 1; i <= n; i++) print indent "- subnet: " subs[i]
        emitted = 1
      }
      next
    }
    { print }
  ' "$candidate" > "$tmp"; then
    rm -f "$tmp"
    return 0
  fi
  cat "$tmp" > "$candidate"
  rm -f "$tmp"
  if [[ -n "$old_subnets" ]]; then
    echo "🌐 已保留现有部署的网络子网（${old_subnets//$'\n'/, }），模板子网仅对全新安装生效"
  fi
}

# 存量网络标签对账（FINDING-NETLABEL-211 脚本半）：Compose 以网络
# 对象上的 com.docker.compose.network 标签核对归属，标签值须等于
# 当前 Compose 文件 networks 段的键名。存量网络若由旧世代模板
# （键名 ovo-network）或手工创建（无标签），现行模板键名已是
# gost-network，up 会以 incorrect label 拒绝——升级与回滚双双死
# 在同一网络上、只能人工删网络（2.1.1 实证）。preserve_compose_
# networks 只搬文件文本、碰不到网络对象，故在任何 up 之前先行对
# 账：标签已合即无动作；不合且无容器接入时删该空网络（名称与子
# 网由 .env/preserve 口径保留，Compose 随即按模板重建）；接入容
# 器全部属于本部署时先摘除它们（up 本就要强制重建）再删网络；
# 有外来容器接入则点名拒绝并给字段级人工处置，绝不误删他人网
# 络。$1＝即将用于 up 的 Compose 文件（缺省 docker-compose.yml，
# 回滚路径在恢复备份文件后调用、按恢复后的键名对账）。
panel_reconcile_network_label() {
  local compose_file="${1:-docker-compose.yml}"
  [[ -f "$compose_file" ]] || return 0
  command -v docker >/dev/null 2>&1 || return 0

  local key_name network_name label
  key_name=$(awk '
    /^networks:/ { in_net = 1; next }
    in_net && /^[^[:space:]#]/ { exit }
    in_net && /^  [^[:space:]#][^:]*:/ { line = $0; sub(/^  /, "", line); sub(/:.*/, "", line); print line; exit }
  ' "$compose_file")
  [[ -n "$key_name" ]] || return 0
  network_name=$(panel_network_name)
  docker network inspect "$network_name" >/dev/null 2>&1 || return 0
  label=$(docker network inspect -f '{{ index .Labels "com.docker.compose.network" }}' "$network_name" 2>/dev/null || true)
  if [[ "$label" == "$key_name" ]]; then
    return 0
  fi

  local attached name foreign="" own_attached=""
  attached=$(docker network inspect -f '{{range .Containers}}{{.Name}}{{"\n"}}{{end}}' "$network_name" 2>/dev/null || true)
  local own_names=" ${PANEL_BACKEND_CONTAINER:-} ${PANEL_FRONTEND_CONTAINER:-} ${PANEL_POSTGRES_CONTAINER:-} $DEFAULT_PANEL_BACKEND_CONTAINER $DEFAULT_PANEL_POSTGRES_CONTAINER $NEW_PANEL_FRONTEND_CONTAINER $LEGACY_PANEL_BACKEND_CONTAINER $LEGACY_PANEL_FRONTEND_CONTAINER $LEGACY_PANEL_POSTGRES_CONTAINER "
  for name in $attached; do
    case "$own_names" in
      *" $name "*) own_attached="$own_attached $name" ;;
      *) foreign="$foreign $name" ;;
    esac
  done
  if [[ -n "$foreign" ]]; then
    echo "❌ 存量网络 $network_name 的 Compose 标签与当前模板不符（com.docker.compose.network=${label:-（无）}，模板键名 $key_name），且有非本部署的容器接入（$foreign），脚本无法自动修复、未做任何改动"
    echo "   人工处置：停用并摘除上述容器后执行 docker network rm $network_name 再重跑；或把这些容器迁移到其他网络。切勿在有容器接入时强删网络。"
    return 1
  fi

  echo "🔧 存量网络 $network_name 的 Compose 标签（com.docker.compose.network=${label:-（无）}）与模板键名 $key_name 不符，正在删除该网络并由 Compose 按现行模板重建（网络名与子网保持不变）"
  if [[ -n "$own_attached" ]]; then
    echo "   先摘除本部署接入该网络的容器（随后由 Compose 按当前配置重建）：$own_attached"
    # shellcheck disable=SC2086 # 名单来自 docker inspect 的逐行输出，按空白分词即容器名集
    docker rm -f $own_attached >/dev/null 2>&1 || true
  fi
  if ! docker network rm "$network_name" >/dev/null 2>&1; then
    echo "❌ 删除存量网络 $network_name 失败，标签对账未完成；请按 docker network inspect $network_name 核对接入容器后人工处理再重跑"
    return 1
  fi
  echo "✅ 已删除标签不符的存量网络 $network_name（Compose 将在启动时按模板重建）"
  return 0
}

# compose_backend_env_has_hops_line <compose文件>
# backend 服务的 environment 块内（非注释条目）已带
# OVO_TRUSTED_PROXY_HOPS 键时返回 0，否则返回 1。判定收窄在
# 块内：文件他处的同名字符串（注释、其他服务段）不算数——旧实现
# 是文件全局 grep，他处出现该串即误判已有、静默不注入（RB3-02）。
compose_backend_env_has_hops_line() {
  awk '
    function indent_of(line) { match(line, /^[[:space:]]*/); return RLENGTH }
    BEGIN { in_backend=0; in_env=0; found=0 }
    {
      if (!in_backend) {
        if ($0 ~ /^  backend:([[:space:]]+(#.*)?)?$/) in_backend=1
        next
      }
      if ($0 ~ /^[^[:space:]#]/ || $0 ~ /^  [^[:space:]#]/) { in_backend=0; in_env=0; next }
      if (!in_env) {
        if ($0 ~ /^    environment:([[:space:]]+(#.*)?)?$/) in_env=1
        next
      }
      if ($0 ~ /^[[:space:]]*$/ || $0 ~ /^[[:space:]]*#/) next
      if (indent_of($0) <= 4) { in_env=0; next }
      if ($0 ~ /^[[:space:]]*(-[[:space:]]+)?OVO_TRUSTED_PROXY_HOPS[[:space:]]*[:=]/) found=1
    }
    END { exit(found ? 0 : 1) }
  ' "$1"
}

# compose_hops_injection_problem <compose文件>
# 校验 backend environment 块内 OVO_TRUSTED_PROXY_HOPS 注入产物
# 的结构合法性：合法时无输出、返回 0；不合法时把问题描述输出到
# stdout 并返回 1。检查项：段存在、块内恰有一条传递行、其缩进与
# 形态（列表/映射）和段内首条条目一致。
compose_hops_injection_problem() {
  awk '
    function indent_of(line) { match(line, /^[[:space:]]*/); return RLENGTH }
    BEGIN { in_backend=0; in_env=0; seen_env=0; key_count=0; key_form=""; key_indent=-1; entry_form=""; entry_indent=-1 }
    {
      if (!in_backend) {
        if ($0 ~ /^  backend:([[:space:]]+(#.*)?)?$/) in_backend=1
        next
      }
      if ($0 ~ /^[^[:space:]#]/ || $0 ~ /^  [^[:space:]#]/) { in_backend=0; in_env=0; next }
      if (!in_env) {
        if ($0 ~ /^    environment:([[:space:]]+(#.*)?)?$/) { in_env=1; seen_env=1 }
        next
      }
      if ($0 ~ /^[[:space:]]*$/ || $0 ~ /^[[:space:]]*#/) next
      ind = indent_of($0)
      if (ind <= 4) { in_env=0; next }
      form = ($0 ~ /^[[:space:]]*-[[:space:]]/) ? "list" : "map"
      if (entry_indent < 0) { entry_indent=ind; entry_form=form }
      if ($0 ~ /OVO_TRUSTED_PROXY_HOPS/) { key_count++; key_form=form; key_indent=ind }
    }
    END {
      if (!seen_env) { print "backend 服务缺少可识别的 environment 段"; exit 1 }
      if (key_count == 0) { print "environment 段内没有 OVO_TRUSTED_PROXY_HOPS 传递行"; exit 1 }
      if (key_count > 1) { print "environment 段内 OVO_TRUSTED_PROXY_HOPS 传递行重复"; exit 1 }
      if (key_indent != entry_indent) { print "传递行缩进与 environment 段内条目不一致"; exit 1 }
      if (key_form != entry_form) { print "传递行形态（列表/映射）与 environment 段内条目不一致"; exit 1 }
      exit 0
    }
  ' "$1"
}

# R18-C4-01: 新装 .env 的 OVO_TRUSTED_PROXIES 按本次部署实际使用
# 的 compose 网络子网预填（与 networks 段同一来源；改过子网的部署
# 按改后值填）。只认 networks 段内的 "- subnet:" 行、逐条校验 CIDR
# 形态（IPv4/IPv6 字面 + /前缀长），非法条目与 0.0.0.0/0、::/0 跳
# 过；抽不到合法子网时输出空串、调用方留空并告警（不捏造默认值、
# 不阻断安装）。
# 用法：panel_compose_network_subnets <compose文件>；输出逗号分隔子网或空。
panel_compose_network_subnets() {
  local file="$1"
  [[ -f "$file" ]] || return 0
  awk '
    /^networks:/ { in_net=1; next }
    in_net && /^[^[:space:]#]/ { in_net=0 }
    in_net && /- subnet:/ {
      sub(/.*- subnet:[[:space:]]*/, "")
      sub(/[[:space:]]*#.*$/, "")
      sub(/[[:space:]]+$/, "")
      if ($0 == "0.0.0.0/0" || $0 == "::/0") next
      if ($0 ~ /^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+\/[0-9]+$/ || $0 ~ /^[0-9A-Fa-f:]*:[0-9A-Fa-f:]*\/[0-9]+$/) {
        if (n > 0) printf ","
        printf "%s", $0
        n++
      }
    }
    END { if (n > 0) printf "\n" }
  ' "$file"
}

# R6-L8-F-01：脚本默认拓扑是 Caddy → 前端端口 → 前端 nginx → 后端，
# 链上共两跳，后端的可信代理跳数必须为 2；缺失时登录限流键会收敛
# 到前端网关条目、全站共用一桶（未认证者可持续锁死全站登录）。
# 新版模板已自带 OVO_TRUSTED_PROXY_HOPS 传递行（默认 :-2），但定版
# 安装/更新下载的可能是旧版资产（无此行），故在 compose 落盘前统一
# 补行：backend 的 environment 段缺该键才注入（映射/列表两种形态
# 各按其形），已有则原样不动。best-effort：失败不阻断安装/更新
# 本身（调用点以 || true 承接返回值），但不许静默——任何降级都
# 向 stderr 点名。判定与校验口径（RB3-01/RB3-02）：
# - 已有判定收窄在 backend 的 environment 块内（见上方助手）；
# - 定形跳过 environment: 后的注释行与空行，以第一条真实条目定
#   列表/映射形；environment: 头行容忍行尾注释；
# - 注入产物先过结构校验（见上方助手）才覆写原文件，校验不过
#   原文件逐字保留、本函数返回非零。
# 用法：ensure_compose_trusted_proxy_hops <compose文件>
ensure_compose_trusted_proxy_hops() {
  local file="$1"
  [[ -f "$file" ]] || return 0
  if compose_backend_env_has_hops_line "$file"; then
    return 0
  fi

  local tmp
  tmp=$(mktemp) || {
    echo "⚠️ 无法创建临时文件，OVO_TRUSTED_PROXY_HOPS 补行未执行（$file）" >&2
    return 1
  }
  if ! awk '
    function indent_of(line) { match(line, /^[[:space:]]*/); return RLENGTH }
    BEGIN { in_backend=0; pending=0; done=0 }
    {
      if (done) { print; next }
      if (!in_backend) {
        if ($0 ~ /^  backend:([[:space:]]+(#.*)?)?$/) in_backend=1
        print; next
      }
      if ($0 ~ /^[^[:space:]#]/ || $0 ~ /^  [^[:space:]#]/) {
        if (pending) { print "      OVO_TRUSTED_PROXY_HOPS: ${OVO_TRUSTED_PROXY_HOPS:-2}"; done=1; pending=0 }
        in_backend=0
        print; next
      }
      if (!pending && $0 ~ /^    environment:([[:space:]]+(#.*)?)?$/) { pending=1; print; next }
      if (pending) {
        if ($0 ~ /^[[:space:]]*$/ || $0 ~ /^[[:space:]]*#/) { print; next }
        ind = indent_of($0)
        if (ind > 4) {
          if ($0 ~ /^[[:space:]]*-[[:space:]]/) printf "%s- OVO_TRUSTED_PROXY_HOPS=${OVO_TRUSTED_PROXY_HOPS:-2}\n", substr($0, 1, ind)
          else printf "%sOVO_TRUSTED_PROXY_HOPS: ${OVO_TRUSTED_PROXY_HOPS:-2}\n", substr($0, 1, ind)
          done=1; pending=0
          print; next
        }
        print "      OVO_TRUSTED_PROXY_HOPS: ${OVO_TRUSTED_PROXY_HOPS:-2}"
        done=1; pending=0
        print; next
      }
      print
    }
    END { if (pending) print "      OVO_TRUSTED_PROXY_HOPS: ${OVO_TRUSTED_PROXY_HOPS:-2}" }
  ' "$file" > "$tmp"; then
    rm -f "$tmp"
    echo "⚠️ 解析 compose 失败，OVO_TRUSTED_PROXY_HOPS 补行未执行（$file）" >&2
    return 1
  fi
  local problem
  if ! problem=$(compose_hops_injection_problem "$tmp"); then
    rm -f "$tmp"
    echo "⚠️ OVO_TRUSTED_PROXY_HOPS 补行未通过结构校验（${problem}），已保留原 compose 不变（$file）；默认拓扑下后端可信代理跳数可能不正确，请人工检查该文件的 backend environment 段" >&2
    return 1
  fi
  cat "$tmp" > "$file"
  rm -f "$tmp"
  echo "🔐 已为后端补入 OVO_TRUSTED_PROXY_HOPS 传递行（默认拓扑两跳，可在 .env 覆盖）"
  return 0
}

# compose_backend_dns_block <compose文件> <dns|dns_search>
# 抽出 backend 服务块内指定键的整段原文（键行 + 其后的列表续行；
# 流式/标量形态只有键行本身）。判定收窄在 backend 块内：文件他处
# 的同名串（注释、其他服务段）不算数（与 hops 助手同口径）。
compose_backend_dns_block() {
  local file="$1" key="$2"
  [[ -f "$file" ]] || return 0
  awk -v key="$key" '
    /^  backend:/ { in_backend=1; next }
    in_backend && /^  [^[:space:]#]/ { exit }
    in_backend && /^[^[:space:]#]/ { exit }
    in_backend && $0 ~ "^    " key ":" { in_key=1; print; next }
    in_key && $0 ~ /^      - / { print; next }
    in_key { in_key=0 }
  ' "$file"
}

# compose_backend_dns_key_count <compose文件> <dns|dns_search>
# backend 块内指定键的出现次数（结构校验用）；文件缺失时回 0。
compose_backend_dns_key_count() {
  local file="$1" key="$2"
  [[ -f "$file" ]] || { echo 0; return 0; }
  awk -v key="$key" '
    BEGIN { n=0 }
    /^  backend:/ { in_backend=1; next }
    in_backend && /^  [^[:space:]#]/ { exit }
    in_backend && /^[^[:space:]#]/ { exit }
    in_backend && $0 ~ "^    " key ":" { n++ }
    END { print n+0 }
  ' "$file"
}

# compose_backend_dns_anchor <compose文件>
# 输出 dns 段的插入锚点行号（在其后插入）：backend 的 networks 列
# 表末行（随版模板的 dns 行即紧跟其后）；无 networks 段时退到
# image 行；再无则退到 backend 头行；三者皆无时无输出（调用方视
# 为无法定位、不注入）。
compose_backend_dns_anchor() {
  local file="$1"
  [[ -f "$file" ]] || return 0
  awk '
    /^  backend:/ { in_backend=1; backend_line=NR; next }
    in_backend && /^  [^[:space:]#]/ { in_backend=0; in_net=0 }
    in_backend && /^[^[:space:]#]/ { in_backend=0; in_net=0 }
    in_backend && /^    networks:/ { in_net=1; next }
    in_net && /^      - / { anchor=NR; next }
    in_net && /^    [^[:space:]#]/ { in_net=0 }
    in_backend && /^    image:/ { image_line=NR }
    END {
      if (anchor) print anchor
      else if (image_line) print image_line
      else if (backend_line) print backend_line
    }
  ' "$file"
}

# B3-NEW-01：后端容器固定走公网 DNS（8.8.8.8 / 1.1.1.1），不依赖
# 宿主 systemd-resolved 存根。Docker 内嵌 DNS（127.0.0.11）默认转
# 发到宿主 resolv.conf 的 127.0.0.53 存根；该存根不可达时容器内
# github.com 等域名解析失败，面板“检查更新”与升级下载直接失败
# （2.1.40 在 094 实测，靠手工给 compose 加 dns: 绕过）。
# 根因修法（改 /etc/docker/daemon.json 全局默认 DNS）不采用：它
# 是宿主级 Docker 配置，改动须重启 Docker daemon、会中断宿主全
# 部容器，且 shell 合并 JSON 有覆盖既有 daemon 配置（镜像加速、
# 日志等）的风险；compose 的 dns: 只作用于后端容器、无须重启
# daemon，且面板自升级（Go replaceCompose/preserveComposeDNS）
# 与本脚本更新路径都会保留存量值。
# 新版模板已自带标准 dns 行，但定版安装/更新下载的可能是旧版资
# 产（无此行），故在 compose 落盘前统一确保：backend 缺 dns 才
# 注入（存量显式值优先于模板缺省，与跳数行同口径），已有则原样
# 不动。dns_search 只搬存量、无缺省值。
# best-effort：失败不阻断安装/更新本身（调用点以 || true 承接返
# 回值），但不许静默——任何降级都向 stderr 点名、原文件逐字保留。
# 用法：ensure_compose_backend_dns <compose文件> [存量compose文件]
#   存量文件给了且其 backend 带 dns/dns_search → 存量值优先搬入
#   （候选模板自带的标准值也不得覆盖手工改过的 DNS）；否则文件已
#   有 dns 即保留，缺 dns 时注入标准行 dns: [8.8.8.8, 1.1.1.1]。
ensure_compose_backend_dns() {
  local file="$1" existing="${2:-}"
  [[ -f "$file" ]] || return 0

  local want_dns="" want_search="" have_dns="" have_search=""
  if [[ -n "$existing" && -f "$existing" ]]; then
    want_dns=$(compose_backend_dns_block "$existing" dns)
    want_search=$(compose_backend_dns_block "$existing" dns_search)
  fi
  have_dns=$(compose_backend_dns_block "$file" dns)
  have_search=$(compose_backend_dns_block "$file" dns_search)

  # 存量无值时：文件已有即保留，只补缺失的键。
  if [[ -z "$want_dns" ]]; then
    want_dns="$have_dns"
  fi
  if [[ -z "$want_search" ]]; then
    want_search="$have_search"
  fi
  # 两侧皆无 dns → 注入标准行。
  if [[ -z "$want_dns" ]]; then
    want_dns="    dns: [8.8.8.8, 1.1.1.1]"
  fi
  # 目标已与期望逐字一致 → 不动文件。
  if [[ "$have_dns" == "$want_dns" && "$have_search" == "$want_search" ]]; then
    return 0
  fi

  local backup tmp tmp2 anchor block
  backup=$(mktemp) || {
    echo "⚠️ 无法创建临时文件，后端 DNS 补行未执行（$file）" >&2
    return 1
  }
  if ! cp -p "$file" "$backup"; then
    rm -f "$backup"
    echo "⚠️ 无法备份 compose，后端 DNS 补行未执行（$file）" >&2
    return 1
  fi
  tmp=$(mktemp) || {
    rm -f "$backup"
    echo "⚠️ 无法创建临时文件，后端 DNS 补行未执行（$file）" >&2
    return 1
  }
  tmp2=$(mktemp) || {
    rm -f "$backup" "$tmp"
    echo "⚠️ 无法创建临时文件，后端 DNS 补行未执行（$file）" >&2
    return 1
  }

  # 1) 删 backend 块内旧的 dns/dns_search 段（只删这两键，不动他处；
  #    续行只认缩进更深的列表项，注释与后续键行不受影响）。
  if ! awk '
    /^  backend:/ { in_backend=1; print; next }
    in_backend && /^  [^[:space:]#]/ { in_backend=0 }
    in_backend && /^[^[:space:]#]/ { in_backend=0 }
    in_backend && ($0 ~ /^    dns:/ || $0 ~ /^    dns_search:/) { skip=1; next }
    skip && $0 ~ /^      - / { next }
    skip { skip=0 }
    { print }
  ' "$file" > "$tmp"; then
    cp -p "$backup" "$file"
    rm -f "$backup" "$tmp" "$tmp2"
    echo "⚠️ 解析 compose 失败，后端 DNS 补行未执行（$file）" >&2
    return 1
  fi

  # 2) 在锚点后插入期望段（dns 行在前，dns_search 在后）。
  anchor=$(compose_backend_dns_anchor "$tmp")
  if [[ -z "$anchor" ]]; then
    cp -p "$backup" "$file"
    rm -f "$backup" "$tmp" "$tmp2"
    echo "⚠️ compose 中找不到 backend 服务，后端 DNS 补行未执行（$file）" >&2
    return 1
  fi
  block="$want_dns"
  if [[ -n "$want_search" ]]; then
    block="$block
$want_search"
  fi
  if ! BLOCK="$block" awk -v anchor="$anchor" '
    NR==anchor { print; print ENVIRON["BLOCK"]; next }
    { print }
  ' "$tmp" > "$tmp2"; then
    cp -p "$backup" "$file"
    rm -f "$backup" "$tmp" "$tmp2"
    echo "⚠️ 解析 compose 失败，后端 DNS 补行未执行（$file）" >&2
    return 1
  fi

  # 3) 结构校验：backend 内 dns 恰一条、dns_search 至多一条、内容
  #    与期望逐字一致；不过则恢复原文件。
  local count_dns count_search problem=""
  count_dns=$(compose_backend_dns_key_count "$tmp2" dns)
  count_search=$(compose_backend_dns_key_count "$tmp2" dns_search)
  if [[ "$count_dns" != "1" ]]; then
    problem="backend 内 dns 行数为 ${count_dns}（须恰好 1 条）"
  elif [[ "$count_search" -gt 1 ]]; then
    problem="backend 内 dns_search 行数为 ${count_search}（至多 1 条）"
  elif [[ "$(compose_backend_dns_block "$tmp2" dns)" != "$want_dns" ]]; then
    problem="注入后的 dns 内容与期望不一致"
  elif [[ -n "$want_search" && "$(compose_backend_dns_block "$tmp2" dns_search)" != "$want_search" ]]; then
    problem="注入后的 dns_search 内容与期望不一致"
  fi
  if [[ -n "$problem" ]]; then
    cp -p "$backup" "$file"
    rm -f "$backup" "$tmp" "$tmp2"
    echo "⚠️ 后端 DNS 补行未通过结构校验（${problem}），已保留原 compose 不变（$file）" >&2
    return 1
  fi
  cat "$tmp2" > "$file"
  rm -f "$backup" "$tmp" "$tmp2"
  echo "🌐 已确保后端容器 DNS：${want_dns%%$'\n'*}"
  return 0
}

activate_panel_update_files() {
  preserve_compose_networks "$UPDATE_COMPOSE_CANDIDATE" docker-compose.yml
  sed -i 's/${FLMX_/${OVO_/g' "$UPDATE_COMPOSE_CANDIDATE" || return 1
  ensure_compose_trusted_proxy_hops "$UPDATE_COMPOSE_CANDIDATE" || true
  # B3-NEW-01：与跳数行同点——候选缺 dns 或存量有自定义 dns 时，
  # 把存量值搬进候选（第二参即存量文件），防脚本更新把手工 DNS 冲掉。
  ensure_compose_backend_dns "$UPDATE_COMPOSE_CANDIDATE" docker-compose.yml || true
  if ! chmod 0644 "$UPDATE_COMPOSE_CANDIDATE" || ! mv "$UPDATE_COMPOSE_CANDIDATE" docker-compose.yml; then
    echo "❌ 替换 Compose 配置失败"
    return 1
  fi
  UPDATE_COMPOSE_CANDIDATE=""
  upsert_env_var .env FLMX_VERSION "$LATEST_VERSION" || return 1
  if ! upsert_env_var ".env" "OVO_VERSION" "$LATEST_VERSION"; then
    echo "❌ 更新版本配置失败"
    return 1
  fi
  # 补回，不必人工改 .env。
  # S1-F02：旧键 FLUX_VERSION 已按 2026-11-05「过渡兼容到期直接
  # 退场」裁定摘除——不再双写。存量 .env 里残留的旧键不再被任何
  # 读面消费（脚本面 resolve_version／update_panel 与面板内升级
  # currentPanelVersion 均已只认 OVO_VERSION），属惰性残留。
}

start_panel_after_update() {
  local db_type="$1"

  if [[ "$db_type" == "postgres" ]]; then
    run_panel_compose up -d postgres || return 1
    wait_for_postgres_healthy || return 1
  fi
  run_panel_compose up -d --force-recreate --remove-orphans backend frontend || return 1
  wait_for_panel_healthy
}

rollback_panel_update() {
  local db_type="$1"

  # 身份改名回滚先行：本次更新已改名时，先删可能已按新名拉起的
  # 容器（占着端口/卷挂载，不删则旧名重建必冲突）、进程全局复位
  # 旧名；下方恢复旧 .env＋旧 compose 后即按旧名拉起并等待健康。
  if [[ -n "${PANEL_IDENTITY_RENAMED:-}" ]]; then
    echo "↩️ 身份改名回滚：删除新名容器、恢复旧容器名..."
    # D-02 (2)：删新名容器前先核对归属——只删本次重建拉起的容器，
    # 异属容器只停不删并点名人工处理（见 panel_rollback_remove_
    # renamed_container）。
    panel_rollback_remove_renamed_container "${PANEL_IDENTITY_NEW_BACKEND:-}" "${PANEL_IDENTITY_OLD_BACKEND:-}" "后端"
    panel_rollback_remove_renamed_container "${PANEL_IDENTITY_NEW_FRONTEND:-}" "${PANEL_IDENTITY_OLD_FRONTEND:-}" "前端"
    panel_rollback_remove_renamed_container "${PANEL_IDENTITY_NEW_POSTGRES:-}" "${PANEL_IDENTITY_OLD_POSTGRES:-}" "数据库"
    PANEL_BACKEND_CONTAINER="${PANEL_IDENTITY_OLD_BACKEND:-$PANEL_BACKEND_CONTAINER}"
    PANEL_FRONTEND_CONTAINER="${PANEL_IDENTITY_OLD_FRONTEND:-$PANEL_FRONTEND_CONTAINER}"
    PANEL_POSTGRES_CONTAINER="${PANEL_IDENTITY_OLD_POSTGRES:-$PANEL_POSTGRES_CONTAINER}"
    export PANEL_BACKEND_CONTAINER PANEL_FRONTEND_CONTAINER PANEL_POSTGRES_CONTAINER
  fi

  echo "↩️ 正在恢复更新前配置..."
  if ! cp -p "$UPDATE_BACKUP_DIR/.env" .env || ! cp -p "$UPDATE_BACKUP_DIR/docker-compose.yml" docker-compose.yml; then
    echo "❌ 配置回滚失败，请从 $UPDATE_BACKUP_DIR 手动恢复"
    return 1
  fi
  # NETLABEL-211：回滚 up 同样会撞存量网络标签（恢复的备份 Compose
  # 键名与网络对象标签不符时升级/回滚同死），按恢复后的 Compose
  # 先对账再拉起；对账失败即回滚失败（其函数内已点名人工处置）。
  panel_reconcile_network_label || return 1
  if [[ "$db_type" == "postgres" ]]; then
    run_panel_compose up -d postgres || return 1
    wait_for_postgres_healthy || return 1
  fi
  # R18-A2-05：重建已开始时恢复数据库——新版本后端可能已启动并对
  # 数据库做了前向 schema 迁移，只恢复配置会让旧容器跑在新 schema
  # 上（迁移含改名/删列等非后向兼容变更即持续不可用）。恢复失败即
  # 回滚失败（不带病拉起旧后端），备份保留、人工恢复法在恢复函数
  # 的回执中点名。重建前的失败（激活/改名/网络标签）由 update_panel
  # 的 PANEL_UPDATE_REBUILD_STARTED 门控跳过：新版本从未启动、数据
  # 库未被触及，沿用既有纯配置回滚。
  if [[ "${PANEL_UPDATE_REBUILD_STARTED:-}" == "1" ]]; then
    if [[ "$db_type" == "postgres" ]]; then
      restore_postgres_for_update "$UPDATE_BACKUP_DIR/postgres.sql" || return 1
    else
      restore_sqlite_for_update "$UPDATE_BACKUP_DIR/sqlite" "${UPDATE_ROLLBACK_SQLITE_VOLUME:-$(panel_sqlite_volume_name)}" || return 1
    fi
  else
    echo "ℹ️ 本次失败发生在新版本重建之前，数据库未被新版本触及，无需恢复数据库"
  fi
  run_panel_compose up -d --force-recreate --remove-orphans backend frontend || return 1
  wait_for_panel_healthy
}

# R18-R2-A2-01：重建前卷内容预检——事后自检 verify_panel_update_
# sqlite_volume 的内容腿在重建后才跑，新后端一启动即在空卷上播
# 种 gost.db（repo.Open → autoMigrate/seedData 在健康探针通过之
# 前完成），事后检查恒过、同名空卷更新照报成功。本函数只验内容
# （卷名比对仍由事后自检做：重建前期望卷即钉键后的有效卷名；PG
# 部署不验 gost.db，与事后自检同口径）。调用点在 update_panel
# 的重建之前，失败即 fail-closed 中止更新（新后端永不启动）。
verify_panel_update_sqlite_volume_before_rebuild() {
  local expected="$1"
  local db_type
  db_type=$(get_current_db_type || true)
  if [[ "$db_type" == "postgres" ]]; then
    return 0
  fi
  if ! panel_volume_file_exists "$expected" gost.db; then
    echo "❌ 更新前卷内容自检失败：卷 $expected 内未见 gost.db（不像真实 SQLite 数据目录，可能挂到了同名的空卷/异属卷），本次更新中止（新后端未启动）" >&2
    return 1
  fi
  return 0
}

# 升级后卷名自检：重建后的后端容器在 /app/data 实际挂载的卷名必
# 须与重建前定格的有效卷名一致。健康检查只证明新进程活着，不证
# 明挂的是原来的卷——模板回退名已翻新（ovo-sqlite-data），无键
# 存量一旦在某条路径上漏钉，重建即挂空卷、面板如新装而更新仍报
# 成功（1.9.8 生产事故形态；脚本面钉键齐备，此自检为第二道防
# 线）。比对按真实容器挂载实读；实读为空（容器不在册/挂载非命
# 名卷）同样判不一致——自检读不到时不得放行。
verify_panel_update_sqlite_volume() {
  local expected="$1"
  local backend_container="${PANEL_BACKEND_CONTAINER:-$DEFAULT_PANEL_BACKEND_CONTAINER}"
  local actual=""
  actual=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/app/data"}}{{.Name}}{{end}}{{end}}' "$backend_container" 2>/dev/null || true)
  if [[ "$actual" != "$expected" ]]; then
    echo "❌ 升级后卷名自检失败：后端容器 $backend_container 在 /app/data 实际挂载卷「${actual:-（未读到）}」，与升级前记录的卷「$expected」不一致——新后端可能挂在空卷上，本次更新判失败并回滚" >&2
    return 1
  fi
  # R18-A2-09：只比卷名不够——同名空卷（删后重建）会蒙过名字比
  # 对、新后端挂空卷播种却报更新成功（与 PG 面 A2-02 已防的形
  # 态同构）。与 PG 的 PG_VERSION 检查对称：SQLite 部署卷内须
  # 见 gost.db。但 PG 部署的后端数据在 PostgreSQL 里，全新 PG
  # 安装的 /app/data 卷内本无 gost.db（后端走 PG，不建 sqlite
  # 文件），内容面只在 SQLite 部署上强制；PG 部署仍只比卷名，
  # 否则全新 PG 存量的更新会被误判失败。
  local db_type
  db_type=$(get_current_db_type || true)
  if [[ "$db_type" != "postgres" ]] && ! panel_volume_file_exists "$actual" gost.db; then
    echo "❌ 升级后卷名自检失败：卷 $actual 内未见 gost.db（不像真实 SQLite 数据目录，可能挂到了同名的空卷/异属卷），本次更新判失败并回滚" >&2
    return 1
  fi
  if [[ "$db_type" == "postgres" ]]; then
    echo "🔎 升级后卷名自检通过：后端 /app/data 挂载卷为 $actual（与升级前记录一致；PG 部署不验卷内 gost.db）"
  else
    echo "🔎 升级后卷名自检通过：后端 /app/data 挂载卷为 $actual（与升级前记录一致），卷内已见 gost.db"
  fi
  return 0
}

# A2-02：PG 面的同型自检——此前只有 SQLite 面，PG 部署重建后挂
# 到模板缺省空卷时，健康检查（新进程对空库播种后照样健康）与
# SQLite 自检（比的是无关卷）双过、照报「更新完成」，真库被晾
# 置而无任何回执。现与 SQLite 自检并列：重建后 PG 容器在
# /var/lib/postgresql/data 实际挂载的卷名必须与重建前定格的期
# 望一致，且卷内须见 PG_VERSION（真实 PG 数据目录标记，排除挂
# 到同名非数据卷的形态）；实读为空同样判不一致。
verify_panel_update_postgres_volume() {
  local expected="$1"
  local postgres_container="${PANEL_POSTGRES_CONTAINER:-$DEFAULT_PANEL_POSTGRES_CONTAINER}"
  local actual=""
  actual=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/var/lib/postgresql/data"}}{{.Name}}{{end}}{{end}}' "$postgres_container" 2>/dev/null || true)
  if [[ "$actual" != "$expected" ]]; then
    echo "❌ 升级后 PG 卷名自检失败：PostgreSQL 容器 $postgres_container 在 /var/lib/postgresql/data 实际挂载卷「${actual:-（未读到）}」，与升级前记录的卷「$expected」不一致——新 PostgreSQL 可能挂在空卷上，本次更新判失败并回滚" >&2
    return 1
  fi
  if ! panel_volume_file_exists "$actual" PG_VERSION; then
    echo "❌ 升级后 PG 卷名自检失败：卷 $actual 内未见 PG_VERSION（不像真实 PostgreSQL 数据目录，可能挂到了同名的空卷/异属卷），本次更新判失败并回滚" >&2
    return 1
  fi
  echo "🔎 升级后 PG 卷名自检通过：PostgreSQL /var/lib/postgresql/data 挂载卷为 $actual（与升级前记录一致）"
  return 0
}

wait_for_postgres_healthy() {
  local pg_health
  local postgres_container="${PANEL_POSTGRES_CONTAINER:-$DEFAULT_PANEL_POSTGRES_CONTAINER}"

  echo "🔍 检查 PostgreSQL 服务状态..."
  for i in {1..90}; do
    if docker ps --format "{{.Names}}" | grep -Fxq "$postgres_container"; then
      # T3 同型（P2-02）：无 Health 对象时裸 {{.State.Health.Status}}
      # 只输出换行，探针回退分支永不进入，90 轮后超时——与前端已
      # 修的 bug 逐字相同。改用显式哨兵；无 healthcheck 时以模板
      # 同锚点的 pg_isready 探针回退。
      pg_health=$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}no-healthcheck{{end}}' "$postgres_container" 2>/dev/null || echo "unknown")
      if [[ "$pg_health" == "healthy" ]]; then
        echo "✅ PostgreSQL 服务健康检查通过"
        return 0
      elif [[ "$pg_health" == "unhealthy" ]]; then
        echo "⚠️ PostgreSQL 健康状态：$pg_health"
      fi
      # 旧版/手工 compose 可能缺 HEALTHCHECK：此时须有真实就绪
      # 响应才放行，光“在跑”证明不了什么。
      if [[ "$pg_health" == "<no value>" || "$pg_health" == "unknown" || "$pg_health" == "no-healthcheck" || -z "$pg_health" ]]; then
        if docker exec "$postgres_container" pg_isready -U "${POSTGRES_USER:-ovo_panel}" -d "${POSTGRES_DB:-ovo_panel}" >/dev/null 2>&1; then
          echo "✅ PostgreSQL 就绪检查通过"
          return 0
        fi
      fi
    else
      pg_health="not_running"
    fi

    if [ $i -eq 90 ]; then
      echo "❌ PostgreSQL 启动超时（90秒）"
      echo "🔍 当前状态：$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}no-healthcheck{{end}}' "$postgres_container" 2>/dev/null || echo '容器不存在')"
      return 1
    fi

    if [ $((i % 15)) -eq 1 ]; then
      echo "⏳ 等待 PostgreSQL 启动... ($i/90) 状态：${pg_health:-unknown}"
    fi
    sleep 1
  done
}

wait_for_backend_healthy() {
  local backend_health
  local backend_container="${PANEL_BACKEND_CONTAINER:-$DEFAULT_PANEL_BACKEND_CONTAINER}"

  echo "🔍 检查后端服务状态..."
  for i in {1..90}; do
    if docker ps --format "{{.Names}}" | grep -Fxq "$backend_container"; then
      # T3 同型（P2-02）：无 Health 对象时裸 {{.State.Health.Status}}
      # 只输出换行，探针回退分支永不进入，90 轮后超时——与前端已
      # 修的 bug 逐字相同。改用显式哨兵；无 healthcheck 时以模板
      # 同锚点的 HTTP 探针回退。
      backend_health=$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}no-healthcheck{{end}}' "$backend_container" 2>/dev/null || echo "unknown")
      if [[ "$backend_health" == "healthy" ]]; then
        echo "✅ 后端服务健康检查通过"
        return 0
      elif [[ "$backend_health" == "unhealthy" ]]; then
        echo "⚠️ 后端健康状态：$backend_health"
      fi
      # 旧版/手工 compose 可能缺 HEALTHCHECK：此时须有真实 HTTP
      # 响应才放行，光“在跑”证明不了什么。
      if [[ "$backend_health" == "<no value>" || "$backend_health" == "unknown" || "$backend_health" == "no-healthcheck" || -z "$backend_health" ]]; then
        if docker exec "$backend_container" wget --no-verbose --tries=1 --timeout=3 --spider http://localhost:6365/flow/test >/dev/null 2>&1; then
          echo "✅ 后端 HTTP 检查通过"
          return 0
        fi
      fi
    else
      backend_health="not_running"
    fi

    if [ $i -eq 90 ]; then
      echo "❌ 后端服务启动超时（90秒）"
      echo "🔍 当前状态：$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}no-healthcheck{{end}}' "$backend_container" 2>/dev/null || echo '容器不存在')"
      return 1
    fi

    if [ $((i % 15)) -eq 1 ]; then
      echo "⏳ 等待后端服务启动... ($i/90) 状态：${backend_health:-unknown}"
    fi
    sleep 1
  done
}

# Completion is a panel-wide contract: a healthy API alone cannot prove
# that nginx can serve the dashboard. Keep install/update/rollback/migration
# behind this same gate, including restored deployments.
wait_for_frontend_healthy() {
  local frontend_health="unknown"
  local frontend_container="${PANEL_FRONTEND_CONTAINER:-$NEW_PANEL_FRONTEND_CONTAINER}"
  local i

  echo "🔍 检查前端服务状态..."
  for i in {1..90}; do
    if docker ps --format "{{.Names}}" | grep -Fxq "$frontend_container"; then
      # T3: {{.State.Health.Status}} on a container without a Health
      # object renders a bare newline, which command substitution plus
      # `|| echo unknown` turns into a value matching none of the
      # fallback spellings below, so the HTTP probe never ran and the
      # gate timed out after 90 rounds. Ask for the sentinel
      # explicitly instead of reading the raw field.
      frontend_health=$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}no-healthcheck{{end}}' "$frontend_container" 2>/dev/null || echo "unknown")
      if [[ "$frontend_health" == "healthy" ]]; then
        echo "✅ 前端服务健康检查通过"
        return 0
      fi
      # Older/custom compose files may omit HEALTHCHECK. Require an
      # actual HTTP response in that case; running alone proves nothing.
      if [[ "$frontend_health" == "<no value>" || "$frontend_health" == "unknown" || "$frontend_health" == "no-healthcheck" || -z "$frontend_health" ]]; then
        if docker exec "$frontend_container" wget --no-verbose --tries=1 --timeout=3 --spider http://127.0.0.1/ >/dev/null 2>&1; then
          echo "✅ 前端 HTTP 检查通过"
          return 0
        fi
      fi
    else
      frontend_health="not_running"
    fi
    if [[ "$i" -eq 90 ]]; then
      echo "❌ 前端服务启动超时（90秒），状态：$frontend_health"
      echo "🔍 请执行 $DOCKER_CMD logs frontend 查看前端日志"
      return 1
    fi
    sleep 1
  done
}

wait_for_panel_healthy() {
  wait_for_backend_healthy || return 1
  wait_for_frontend_healthy
}

# 删除脚本自身
# C4-F04: 与 install.sh 的 R4B11-005 口径对齐——按 main 传入的操
# 作返回码分流：失败（非 0）保留脚本并给失败文案、绝不印「操作已
# 完成」；成功（0）才自删。旧实现无条件自删且恒印完成：操作失败
# 时脚本能保留全靠 set -e 在 main 调用点中止的副作用，而用户取
# 消这类 return 0 路径仍走到自删并谎报完成。用户取消单独走
# PANEL_OP_CANCELLED 标志（见 uninstall_panel 两处）：操作函数
# 的返回码口径不变（取消仍是干净的 return 0，AI-09 钉格），main
# 见标志不调用本函数、保留脚本并以 0 退出。
# delete_self 的本体校验（多因子，两脚本同口径）：常规文件、首
# 行是 bash shebang、含本仓 REPO 钉死行、含 SCRIPT_VERSION 行、
# 含本脚本标志性函数定义、且自身定义了 delete_self——全过才认
# 本体。旧实现零校验、凭解析路径直接 rm；校验串与被校验内容同
# 源的单因子校验（install.sh 旧两层）同样可被改 REPO 值的异物
# 骗过，现以结构因子叠加抬高伪造门槛；校验不过即保留并点名，
# 永不误删。
panel_script_file_is_self() {
  local path="$1"
  [[ -f "$path" ]] || return 1
  head -n 1 "$path" 2>/dev/null | grep -qE '^#!/[^ ]*/(ba)?sh' || return 1
  grep -qF 'REPO="yhfc1775-maker/ovo"' "$path" 2>/dev/null || return 1
  grep -q '^SCRIPT_VERSION="' "$path" 2>/dev/null || return 1
  grep -q '^install_panel()' "$path" 2>/dev/null || return 1
  grep -q '^delete_self()' "$path" 2>/dev/null || return 1
  return 0
}

delete_self() {
  local rc="${1:-0}"
  if [[ "$rc" != "0" ]]; then
    echo ""
    echo "⚠️ 操作未成功（退出码 $rc），脚本文件已保留，可直接重新运行重试"
    return 0
  fi
  # 通过 bash <(curl ...) 进程替换执行时，$0 是 /dev/fd/63，无需清理
  if [[ "$PANEL_SCRIPT_PATH" == /dev/fd/* ]]; then
    return 0
  fi
  if ! panel_script_file_is_self "$PANEL_SCRIPT_PATH"; then
    echo "⚠️ 待删除的脚本文件校验未通过（$PANEL_SCRIPT_PATH 无法确认为本脚本本体），已保留未删"
    return 0
  fi
  echo ""
  echo "🗑️ 操作已完成，正在清理脚本文件..."
  sleep 1
  rm -f "$PANEL_SCRIPT_PATH" && echo "✅ 脚本文件已删除" || echo "❌ 删除脚本文件失败"
}

# 获取本机公网 IP（用于显示访问地址）
get_public_ip() {
  local ip=""
  # 依次尝试多个服务，取第一个成功的结果
  ip=$(curl -fsSL --max-time 5 "https://api.ipify.org" 2>/dev/null || true)
  if [ -z "$ip" ]; then
    ip=$(curl -fsSL --max-time 5 "https://ifconfig.me" 2>/dev/null || true)
  fi
  if [ -z "$ip" ]; then
    ip=$(curl -fsSL --max-time 5 "https://icanhazip.com" 2>/dev/null | tr -d ' \n' || true)
  fi
  # 兜底：取本机第一块非回环网卡的 IPv4
  if [ -z "$ip" ]; then
    # AUDIT-R1 (SCR-011): 原 grep -oP 在 busybox/Alpine 下恒失败（无 -P 支持）。
    # 改用 awk 提取，POSIX 兼容。
    ip=$(ip -4 addr show scope global 2>/dev/null | awk '$1=="inet"{split($2,a,"/"); print a[1]; exit}' || true)
  fi
  echo "${ip:-服务器IP}"
}



# 获取用户输入的配置参数
get_config_params() {
  echo "🔧 请输入配置参数："

  local _pname _pval
  read -p "前端端口（默认 6366）: " FRONTEND_PORT
  FRONTEND_PORT=${FRONTEND_PORT:-6366}

  read -p "后端端口（默认 6365）: " BACKEND_PORT
  BACKEND_PORT=${BACKEND_PORT:-6365}

  # AUDIT-R1 (SCR-008): 安装时即校验端口（与更新流程 validate_panel_update_environment
  # 一致），避免非法值写入 .env 后在 docker compose up 时才暴露，报错远离输入点。
  for _pname in FRONTEND_PORT BACKEND_PORT; do
    _pval="${!_pname}"
    # AUDIT-R1 (R5R1-001): 算术比较前加 10# 强制十进制。前导零输入（如 080）
    # 否则被 bash 当八进制解析，stderr 报错但仍被接受，体验差。
    if [[ ! "$_pval" =~ ^[0-9]+$ ]] || (( 10#$_pval < 1 || 10#$_pval > 65535 )); then
      echo "❌ $_pname 不是有效端口（1-65535）：$_pval"
      return 1
    fi
  done

  # R18-A2-01：两端口相等即拒绝——预检只查“是否被监听”，两端口
  # 取同一值且空闲时两次都通过，安装在最后一步 compose bind 才
  # 失败、报错远离输入点。数值比较（前导零输入如 07000 与 7000
  # 同值，字符串比对会漏过）；更新路径
  # validate_panel_update_environment 与预检
  # panel_preflight_install_conflicts 各有一道同律断言。
  if (( 10#$FRONTEND_PORT == 10#$BACKEND_PORT )); then
    echo "❌ 前端端口与后端端口相同（均为 $FRONTEND_PORT）：两端口必须不同"
    return 1
  fi

  echo "请选择数据库类型："
  echo "1. SQLite（默认）"
  echo "2. PostgreSQL"
  read -p "数据库类型（1/2，默认 1）: " DB_CHOICE
  case "$DB_CHOICE" in
    2)
      DB_TYPE="postgres"
      ;;
    ""|1)
      DB_TYPE="sqlite"
      ;;
    *)
      echo "⚠️ 输入无效，默认使用 SQLite"
      DB_TYPE="sqlite"
      ;;
  esac

  POSTGRES_DB="ovo_panel"
  POSTGRES_USER="ovo_panel"
  POSTGRES_PASSWORD=$(generate_random)

  if [[ "$DB_TYPE" == "postgres" ]]; then
    DATABASE_URL="postgresql://${POSTGRES_USER}:${POSTGRES_PASSWORD}@postgres:5432/${POSTGRES_DB}?sslmode=disable"
  else
    DATABASE_URL=""
  fi

  # 生成JWT密钥
  JWT_SECRET=$(generate_random)
}

# R9-03: 首装死在启动步（容器从未创建，典型为拉镜像失败）会留下
# 「.env＋compose 在、零容器」的半成品：重跑菜单 1 被 F-049 守卫
# 拒绝、菜单 2 在备份步因容器不存在中止，两条路都收敛不了，唯
# 一出口是强制重装。各失败回执统一经本指引点名出口与用法（字段
# 级：变量名、设置方式、后续动作与文件后果）。
# RA-3 #5 文案漏斗修正：旧指引把「后端容器不存在」一律断言为
# 半成品——但容器不存在也可能是有数据的部署其后端容器被误删，
# 操作员照指引强制重装即命中 E3 全后果（数据孤儿化＋PG 口令
# 脱钩）。现指引先引导查数据卷：有数据先恢复部署文件走菜单 2，
# 确认无任何数据卷（真半成品）才点名强制重装出口。
print_force_reinstall_guidance() {
  echo "   后端容器不存在不等于没有数据（也可能是已有部署的容器被误删），先确认数据再决定，不要直接强制重装："
  echo "     1) 执行 docker volume ls，查看是否存在面板数据卷（sqlite_data / ovo-sqlite-data / postgres_data / ovo-postgres-data，或 .env 中 OVO_SQLITE_VOLUME / OVO_POSTGRES_VOLUME 指定的卷名）；"
  echo "     2) 若数据卷存在：数据未丢失——还原 .env 与 docker-compose.yml 的备份（如 .env.bak.<时间戳>）后用菜单「2. 更新面板」按原数据重建即可，不要强制重装（强制重装会按空白新装启动、旧数据卷被晾置，PostgreSQL 口令还会与数据卷脱钩）；"
  echo "     3) 若确认从未安装成功、没有任何数据卷（首次安装未完成的半成品状态），唯一出口才是强制重装：先自行备份当前部署目录，然后在终端执行："
  echo "     PANEL_FORCE_REINSTALL=1 bash panel_install.sh"
  echo "   再选择菜单「1. 安装面板」。脚本会先把现存 .env 与 docker-compose.yml 备份为 .env.bak.<时间戳> 与 docker-compose.yml.bak.<时间戳>，再覆写重装；覆写前若探到数据卷内有数据，还会逐个点名并要求交互确认。"
}

# E3 数据点名＋有数据确认（RA-3 #5 必须修）：强制重装放行后、覆
# 写前，把候选数据卷逐个点名——候选＝.env 解析名（panel_sqlite_
# volume_name / panel_postgres_volume_name）＋两代模板字面名
# （sqlite_data / ovo-sqlite-data / postgres_data /
# ovo-postgres-data，含实例后缀形），去重后只点名真实存在的。
# 每个存在的卷都打印并给出恢复方法；再经挂载点探测卷内数据
# （gost.db 与 PG_VERSION 都探，兼容自定义卷名）：探到任一卷有
# 数据即认定这不是无数据的半成品——交互终端须输入部署目录名
# 确认才继续，非 TTY 直接中止（把有数据的部署当半成品重装正
# 是文案漏斗的事故形态）。无数据的半成品（R9-03 的合法出口）
# 不加任何摩擦、照常直行。本步在守卫内两文件备份之后调用：
# 中止时备份已在、.env/compose 未动，恢复路径现成。
panel_force_reinstall_data_gate() {
  # R18-A2-04：安全相关键含 $ 即中止——读到的卷名若是未展开的
  # ${...} 字面量，门会把真卷判成无数据而放行强制重装。
  panel_reject_env_dollar_values || return 1
  local suffix candidates="" candidate
  suffix=$(panel_instance_suffix)
  candidates=""
  for candidate in "$(panel_sqlite_volume_name)" "$(panel_postgres_volume_name)" \
      sqlite_data "ovo-sqlite-data${suffix}" postgres_data "ovo-postgres-data${suffix}"; do
    [[ -n "$candidate" ]] || continue
    case " $candidates " in
      *" $candidate "*) continue ;;
    esac
    candidates="$candidates $candidate"
  done
  local existing="" with_data=""
  for candidate in $candidates; do
    if docker volume inspect "$candidate" >/dev/null 2>&1; then
      existing="$existing $candidate"
      if panel_volume_file_exists "$candidate" gost.db || panel_volume_file_exists "$candidate" PG_VERSION; then
        with_data="$with_data $candidate"
      fi
    fi
  done
  if [[ -n "$existing" ]]; then
    echo "⚠️  强制重装前数据点名：下列现有数据卷不会被删除，但重装后不再挂载，面板将按空白新装启动："
    for candidate in $existing; do
      echo "     - $candidate"
    done
    echo "   恢复方法：用本次备份的 .env.bak.<时间戳> 还原 .env 后，运行菜单「2. 更新面板」，即可按原数据卷重建。"
  fi
  if [[ -z "$with_data" ]]; then
    return 0
  fi
  echo "❌ 上列数据卷中探到实际数据（SQLite 的 gost.db 或 PostgreSQL 的 PG_VERSION），这不是无数据的半成品状态："
  for candidate in $with_data; do
    echo "     - $candidate（含数据）"
  done
  if [[ ! -t 0 ]]; then
    echo "   当前为非交互终端，强制重装已中止，未覆写任何文件。如确认要丢弃卷内数据重装，请在交互终端中重新运行并按提示确认；如需保住数据，先还原 .env 备份并走菜单「2. 更新面板」。"
    return 1
  fi
  local dir_name confirm=""
  dir_name=$(basename "$(pwd -P)")
  read -p "   如确认丢弃上述数据卷内的数据并继续重装，请输入部署目录名（$dir_name）确认: " confirm || confirm=""
  if [[ "$confirm" != "$dir_name" ]]; then
    echo "   确认输入不符，强制重装已中止，未覆写任何文件。"
    return 1
  fi
  echo "⚠️  已确认：带数据强制重装继续，数据卷将被晾置（不删除），面板按空白新装启动"
  return 0
}

# 安装功能
# F1-N2: `docker compose up` 失败的原因不止拉取失败——建网时子网
# 与宿主机已有网络重叠也会失败（docker 报错含 Pool overlaps），
# 旧实现两处 up 守卫都一律报「常见原因是镜像拉取失败」，把池重
# 文案（unauthorized: authentication required / requested access
# to the resource is denied / no basic auth credentials），与“仓库
# 不存在/网络失败”等一般拉取失败是两回事：前者只能靠 docker
# login 解决，重装/重试都撞同一堵墙。有意不用裸 denied 匹配——
# "pull access denied, repository does not exist" 是 docker 对
# “不存在或无权”的笼统说法，仍走一般拉取失败分支（见
# test_report_compose_up_failure_branches 分支二）。
panel_pull_log_is_ghcr_auth_failure() {
  local log_file="$1"
  [[ -f "$log_file" ]] || return 1
  grep -qiE 'unauthorized|authentication required|requested access to the resource is denied|no basic auth credentials' "$log_file"
}

panel_print_image_download_guidance() {
  echo "请检查网络及目标公开镜像是否已发布。"
}

# P1-02: 安装前 GHCR 拉取预检（install_panel 内端口预检之后、
# 写 .env 之前调用）。本地已有目标镜像即放行（up -d 直接用缓
# 存，不碰注册表）；否则真实 docker pull 一次：失败即在落盘前
# 中止——干净宿主机未登录时死在 up -d 的半成品态（.env+compose
# 失败与日志原文。
check_ghcr_image_access() {
  local image="$1"
  local pull_log
  echo "🔍 验证 GHCR 公开镜像下载：$image ..."
  if docker image inspect "$image" >/dev/null 2>&1; then
    echo "✅ 目标镜像已在本地，无需拉取"
    return 0
  fi
  pull_log=$(mktemp) || return 1
  if docker pull "$image" >"$pull_log" 2>&1; then
    rm -f "$pull_log"
    echo "✅ GHCR 公开镜像下载验证通过"
    return 0
  fi
  cat "$pull_log"
  if panel_pull_log_is_ghcr_auth_failure "$pull_log"; then
    rm -f "$pull_log"
    echo "❌ GHCR 镜像拉取被拒绝（网络不可达或目标公开镜像不存在），安装已在落盘前中止，未写入 .env"
    panel_print_image_download_guidance
    return 1
  fi
  rm -f "$pull_log"
  echo "❌ GHCR 镜像拉取失败（见上日志），安装已在落盘前中止，未写入 .env"
  return 1
}

# 叠冒充成拉取失败。up 日志进临时文件，按是否含 overlap 分支报：
# 重叠报池重叠＋改子网指引（强制重装修不好，不印重装指引）；
# 其余失败仍报拉取失败＋重装指引。
report_compose_up_failure() {
  local log_file="$1" service_label="$2" tail="$3"
  cat "$log_file"
  # 取上，错指强制重装只会让人撞同一堵墙；点名登录法、不印重
  # 装指引。
  if panel_pull_log_is_ghcr_auth_failure "$log_file"; then
    echo "❌ 部署未完成：${service_label}容器启动失败（GHCR 镜像拉取被拒绝：网络不可达或目标公开镜像不存在）${tail}"
    panel_print_image_download_guidance
  elif grep -qi "overlap" "$log_file"; then
    echo "❌ 部署未完成：${service_label}容器启动失败（容器网络地址池重叠：新网络子网与宿主机已有网络重叠，改法见图文手册「子网冲突的改法」）${tail}"
    echo "🔍 排查指引：先查宿主机已占用的子网（docker network ls，再逐个 docker network inspect 查 Subnet），按图文手册「子网冲突的改法」改部署目录 docker-compose.yml 里的子网后再 docker compose up -d；不要强制重装，强制重装修不好子网重叠。"
  else
    echo "❌ 部署未完成：${service_label}容器启动失败（常见原因是镜像拉取失败）${tail}"
    print_force_reinstall_guidance
  fi
}

# P0-1 安装时冲突检测：端口探活、目标容器名占用、/opt/ovo-panel
# 既有部署点名。调用点在 install_panel 内 get_config_params 之后、
# 下载 Compose 之前（端口此时已知，尚未写 .env/落盘，拒绝不留任何
# 改动）。探活口径：ss -tlnp 优先（带进程信息）；ss 不在时退到
# /proc/net/tcp 与 tcp6 的 LISTEN 态解析（只证占用、点不出进程名）。
# 占用者点名：先查 docker ps 的端口映射（容器名＋镜像），再取 ss
# 的 users 字段；两者都拿不到时如实报“未知进程”，不编一个名字。
# /opt/ovo-panel 只作点名提示：部署目录是当前目录，该路径只是
# caddy 端口回查的候选 .env 位置；另一目录的既有部署本身不构成冲
# 突（共存场景），只有端口/容器名撞上才挡。
# 本目录自家强制重装（PANEL_FORCE_REINSTALL=1 且当前目录属本面
# 板）时，目标容器与端口被自家占用是预期状态，compose up 原地重
# 建，不挡（F-049 守卫已在前面把关）。
panel_port_listener_text() {
  local port="$1" hex
  if command -v ss >/dev/null 2>&1; then
    ss -tlnp 2>/dev/null | grep -E ":$port[[:space:]]" || true
    return 0
  fi
  hex=$(printf '%04X' "$port" 2>/dev/null || true)
  [[ -n "$hex" ]] || return 0
  awk -v h="$hex" '$2 ~ (":"h"$") && $4 == "0A" {print}' /proc/net/tcp /proc/net/tcp6 2>/dev/null || true
  return 0
}

panel_port_is_listening() {
  [[ -n "$(panel_port_listener_text "$1" || true)" ]]
}

# 占用某端口的容器（docker ps 端口映射口径），形如“名 (镜像)”；
# 无则空。
panel_port_container_owners() {
  local port="$1"
  docker ps --format '{{.Names}} {{.Image}} {{.Ports}}' 2>/dev/null \
    | awk -v p=":$port->" 'index($0, p) {print $1 " (" $2 ")"}' || true
}

# R18-A2-07：端口占用者是否为指定容器——对
# 子串不算（ovo-panel-backend-2 不是 ovo-panel-backend；镜像
# 名含容器名也不算）。占用者清单为空时返回 1。A2-08 的更新预检
# 复用同一谓词。
panel_port_owned_by() {
  local port="$1"; shift
  local owners line name want
  owners=$(panel_port_container_owners "$port" || true)
  [[ -n "$owners" ]] || return 1
  while IFS= read -r line; do
    name="${line%% *}"
    for want in "$@"; do
      [[ "$name" == "$want" ]] && return 0
    done
  done <<< "$owners"
  return 1
}

# 占用描述：容器优先，否则 ss 进程字段，否则如实报未知。
panel_port_listener_owner() {
  local port="$1" owners text proc
  owners=$(panel_port_container_owners "$port" || true)
  if [[ -n "$owners" ]]; then
    printf '容器 %s' "$(printf '%s' "$owners" | tr '\n' ' ')"
    return 0
  fi
  text=$(panel_port_listener_text "$port" || true)
  proc=$(printf '%s' "$text" | grep -o 'users:(([^)]*))' | head -n 1 || true)
  if [[ -n "$proc" ]]; then
    printf '%s' "$proc"
    return 0
  fi
  printf '未知进程（ss 未显示进程信息：可能无权查看或 ss 不可用）'
}

# 从起始端口向上找第一个空闲端口，跳过 $2（另一端口的已定值）。
panel_find_free_port() {
  local candidate="$1" exclude="${2:-}" guard=0
  while (( candidate <= 65535 && guard < 10000 )); do
    guard=$((guard + 1))
    if [[ "$candidate" != "$exclude" ]] && ! panel_port_is_listening "$candidate"; then
      printf '%s' "$candidate"
      return 0
    fi
    candidate=$((candidate + 1))
  done
  return 1
}

panel_preflight_install_conflicts() {
  # R18-A2-04：预检读容器名/端口，毒化值不得进入占用判定。
  panel_reject_env_dollar_values || return 1
  local backend_container frontend_container
  backend_container="${NEW_PANEL_BACKEND_CONTAINER}$(panel_instance_suffix)"
  frontend_container="${NEW_PANEL_FRONTEND_CONTAINER}$(panel_instance_suffix)"

  # R18-A2-01：自冲突第二道防线——两端口相等时监听检查两次都
  # 通过，换端口分支也修不了（panel_find_free_port 只能换被占用
  # 的端口），在此直接拒绝并点名两键。数值比较（前导零同值不漏
  # 过）；调用方 get_config_params 已先验范围，此处只补相等性。
  if (( 10#$BACKEND_PORT == 10#$FRONTEND_PORT )); then
    echo "❌ 前端端口与后端端口相同（均为 $BACKEND_PORT）：两端口必须不同，安装未开始（未写任何文件）"
    return 1
  fi

  if [[ "$(pwd -P)" != "/opt/ovo-panel" && ( -f /opt/ovo-panel/.env || -f /opt/ovo-panel/docker-compose.yml ) ]]; then
    echo "ℹ️ /opt/ovo-panel 下已有另一套面板部署文件（本次安装目录为当前目录，不动它；只有端口或容器名撞上时才需处理）"
  fi

  local own_force_reinstall=""
  if [[ "${PANEL_FORCE_REINSTALL:-}" == "1" ]] && is_own_panel_deploy_dir .; then
    own_force_reinstall=1
  fi

  local conflicts="" name_conflicts=""
  local label port owner
  for label in "后端:$BACKEND_PORT" "前端:$FRONTEND_PORT"; do
    port="${label#*:}"
    label="${label%%:*}"
    if panel_port_is_listening "$port"; then
      owner=$(panel_port_listener_owner "$port" || true)
      if [[ -n "$own_force_reinstall" ]] && panel_port_owned_by "$port" "$backend_container" "$frontend_container"; then
        echo "ℹ️ ${label}端口 $port 正被自家容器占用（强制重装，原地重建）"
        continue
      fi
      conflicts="$conflicts
❌ ${label}端口 $port 已被占用（占用者：$owner）"
    fi
  done

  local cname cimage cstatus
  for cname in "$backend_container" "$frontend_container"; do
    if docker inspect "$cname" >/dev/null 2>&1; then
      cimage=$(docker inspect -f '{{.Config.Image}}' "$cname" 2>/dev/null || true)
      cstatus=$(docker inspect -f '{{.State.Status}}' "$cname" 2>/dev/null || true)
      if [[ -n "$own_force_reinstall" ]]; then
        echo "ℹ️ 容器 $cname 已存在（${cstatus:-未知状态}，强制重装，原地重建）"
        continue
      fi
      name_conflicts="$name_conflicts
❌ 容器名 $cname 已存在（镜像：${cimage:-未知}，状态：${cstatus:-未知}）"
    fi
  done

  if [[ -z "$conflicts" && -z "$name_conflicts" ]]; then
    echo "✅ 安装预检通过：后端端口 $BACKEND_PORT、前端端口 $FRONTEND_PORT 空闲，目标容器名未被占用"
    return 0
  fi
  echo "❌ 安装预检发现冲突，安装未开始（未写任何文件）："
  [[ -n "$conflicts" ]] && printf '%s\n' "$conflicts"
  [[ -n "$name_conflicts" ]] && printf '%s\n' "$name_conflicts"
  if [[ -n "$name_conflicts" ]]; then
    echo "   换端口修不了容器名占用（新部署仍会以同名建容器而失败）：请改用不同实例安装（OVO_INSTANCE=<实例 id>，容器名随实例派生），或先删掉上述容器，或回到它所属的部署目录用菜单「2. 更新面板」/ PANEL_FORCE_REINSTALL=1 重装。"
    return 1
  fi
  if [[ ! -t 0 ]]; then
    echo "   当前为非交互终端，已中止。请先释放上述端口，或在交互终端重跑并选「自动换端口」；自家部署重装请用 PANEL_FORCE_REINSTALL=1。"
    return 1
  fi
  local choice="" new_backend="" new_frontend=""
  echo "   请选择："
  echo "   1) 自动换端口继续安装（为被占用的端口自动改用空闲端口）"
  echo "   2) 退出"
  read -p "   请输入选项 (1-2): " choice || choice=""
  if [[ "$choice" != "1" ]]; then
    echo "❌ 已按选择退出安装，未做任何修改。"
    return 1
  fi
  if panel_port_is_listening "$BACKEND_PORT"; then
    new_backend=$(panel_find_free_port "$((10#$BACKEND_PORT + 1))" "$FRONTEND_PORT" || true)
    if [[ -z "$new_backend" ]]; then
      echo "❌ 未找到空闲后端端口，安装中止"
      return 1
    fi
    echo "🔀 后端端口 $BACKEND_PORT → $new_backend（原端口被占用）"
    BACKEND_PORT="$new_backend"
  fi
  if panel_port_is_listening "$FRONTEND_PORT"; then
    new_frontend=$(panel_find_free_port "$((10#$FRONTEND_PORT + 1))" "$BACKEND_PORT" || true)
    if [[ -z "$new_frontend" ]]; then
      echo "❌ 未找到空闲前端端口，安装中止"
      return 1
    fi
    echo "🔀 前端端口 $FRONTEND_PORT → $new_frontend（原端口被占用）"
    FRONTEND_PORT="$new_frontend"
  fi
  echo "✅ 已自动换端口：后端 $BACKEND_PORT、前端 $FRONTEND_PORT，继续安装"
  return 0
}

install_panel() {
  echo "🚀 开始安装面板..."

  # H1-05: 小内存机 swap 防线在装机最前面跑（拉镜像/起容器之前，
  # 低内存机先有缓冲再承压；面板机 OOM 风险口径见
  # ensure_small_host_swap 头注）。失败只告警续行：本步是风险防线
  # 不是前置条件，函数内已点名「swap 未建、OOM 风险在」并给出人
  # 工建法与自检法。
  ensure_small_host_swap || echo "⚠️ swap 装机步未完成（见上 ❌ 行），安装继续；该机 OOM 风险未解除，请按上方人工建法处理后以 free -h; swapon --show 自检"

  # 实例 id 合法性前置校验（AI-03＋A2-08）：id 会进入容器/卷/
  # 网络/项目名，非法字符让 Compose 命名直接失败，先于一切动
  # 作拒绝；守卫统一走 panel_assert_instance_id_valid——除环境
  # 变量形态外，当前目录 .env 的形态一并查（旧实现只查前者）。
  panel_assert_instance_id_valid . || return 1

  # R18-A2-04：安装入口先过 $ 守卫——后续归属判定/数据门/预检
  # 全读安全相关键，毒化值不得进入任一分支。
  panel_reject_env_dollar_values || return 1

  # 共存守卫（C2-01）：当前目录已有部署文件且明确属于他人（Compose
  # 的 image 行无一引用本面板镜像，或 .env 声明的后端名不属于本面
  # 板任何已知命名）时拒绝安装——那是同机另一套面板的部署目录，
  # 在此安装必然覆写他人的 .env 与 Compose，连强制重装也不放行。
  # 归属未证（无镜像引用、如 build: 型 Compose）不硬判，交下方
  # F-049 守卫按「默认拒绝、显式强制先备份」处理。
  if is_foreign_panel_deploy_dir .; then
    echo "❌ 当前目录已有一套不属于本面板的部署（其 Compose 的 image 行未引用本面板镜像，或其 .env 声明的后端名不属于本面板），拒绝在此安装，以免覆盖他人的部署文件"
    echo "   请换一个空目录运行安装；若这是本面板自己的部署目录，请改用菜单「2. 更新面板」。"
    return 1
  fi

  # F-049＋AI-05: 已有部署守卫。安装路径会重生成 POSTGRES_PASSWORD/
  # JWT_SECRET 并无条件覆写 .env 与 docker-compose.yml；而 PG 数据
  # 卷里的口令只在首次初始化时生效——在已部署机器上误走安装，.env
  # 新口令与旧卷脱钩，后端必然以 28P01 连不上库。旧触发条件是
  # 「.env 与 docker-compose.yml 同时存在」的合取：任一单文件残缺
  # 态下两道守卫同时失效、覆写照常发生（AI-05）。现任一部署产物
  # 存在即进入守卫：默认拒绝并引导去更新；确需重装须显式
  # PANEL_FORCE_REINSTALL=1，且先把现存的 .env 与 docker-compose.yml
  # 一并备份（旧实现只备份 .env，compose 的手工定制在覆写时无声丢失）。
  if [[ -f .env || -f docker-compose.yml ]]; then
    if [[ "${PANEL_FORCE_REINSTALL:-}" != "1" ]]; then
      echo "❌ 检测到当前目录已有面板部署文件（.env 与 docker-compose.yml 至少其一存在）"
      echo "   如需升级请使用菜单「2. 更新面板」；继续安装将覆写部署文件并轮换密钥，"
      echo "   PostgreSQL 部署会因口令与数据卷脱钩而无法启动。"
      echo "   确需重装请先自行备份，或设置 PANEL_FORCE_REINSTALL=1 后重试（脚本会先备份现存的 .env 与 docker-compose.yml）。"
      echo "   强制重装用法：在终端执行 PANEL_FORCE_REINSTALL=1 bash panel_install.sh 后选择菜单「1. 安装面板」。若部署的后端容器不存在，菜单「2. 更新面板」会在备份步中止——但容器不存在不等于没有数据（也可能是容器被误删）：先执行 docker volume ls 确认数据卷，无任何数据卷（首次安装未完成的半成品状态）时才走此出口，有数据卷时应先还原部署文件再走菜单「2. 更新面板」。"
      return 1
    fi
    local backup_ts
    backup_ts=$(date +%Y%m%d%H%M%S)
    if [[ -f .env ]]; then
      if ! cp .env ".env.bak.$backup_ts"; then
        echo "❌ 备份原 .env 到 .env.bak.$backup_ts 失败，强制重装中止（未覆写任何文件）"
        return 1
      fi
      echo "⚠️  PANEL_FORCE_REINSTALL=1：已备份原 .env 到 .env.bak.$backup_ts"
    fi
    if [[ -f docker-compose.yml ]]; then
      if ! cp docker-compose.yml "docker-compose.yml.bak.$backup_ts"; then
        echo "❌ 备份原 docker-compose.yml 到 docker-compose.yml.bak.$backup_ts 失败，强制重装中止（未覆写任何文件）"
        return 1
      fi
      echo "⚠️  PANEL_FORCE_REINSTALL=1：已备份原 docker-compose.yml 到 docker-compose.yml.bak.$backup_ts，继续重装"
    fi
    # R9-11: 强制重装的带时间戳备份与更新备份同轮换口径（各保留
    # 最近 BACKUP_RETENTION_KEEP 份），避免反复强制重装同样无界
    # 堆积密钥级 .env 副本。
    prune_timestamped_backups "$BACKUP_RETENTION_KEEP" .env.bak.*
    prune_timestamped_backups "$BACKUP_RETENTION_KEEP" docker-compose.yml.bak.*
    # E3（RA-3 #5）：覆写前数据点名＋有数据时交互确认，见
    # panel_force_reinstall_data_gate。排在备份之后：确认不过/
    # 非 TTY 中止时备份已在、部署文件未动，恢复路径现成。
    panel_force_reinstall_data_gate || return 1
  fi

  ensure_compose_urls_initialized || return 1

  check_docker
  # R2-F7-02: get_config_params 失败（非法端口等）必须在写 .env 前
  # 终止。main 以 `install_panel || rc=$?` 调用本函数，该上下文下
  # set -e 在本函数内失效，裸调用会带着非法端口与空密钥继续下载、
  # 写 .env，直到 compose up 才失败并误导向强制重装指引。
  get_config_params || return 1

  # P0-1 安装时冲突检测：端口探活、目标容器名、/opt/ovo-panel 既有
  # 部署点名；撞上时点名占用者并给“自动换端口/退出”选择（见函数头注）。
  panel_preflight_install_conflicts || return 1

  # P1-02: GHCR 拉取预检——与端口预检同位置、写 .env 之前。干净
  # 落盘”之前，不留半成品部署。
  if ! check_ghcr_image_access "$(panel_image_prefix)ovo-panel-backend:${RESOLVED_VERSION}"; then
    return 1
  fi

  echo "🔽 下载必要文件..."
  # F-052: 选版时机后移——主机有 IPv6 地址不等于 Docker 能用 IPv6。
  # 先配置并验证 Docker IPv6（configure_docker_ipv6 写后校验+重启检查、
  # docker_ipv6_usable 查 daemon 与 bridge），确认可用才选 v6 版；
  # 任一步不通过都明确降级 v4 版并告知，不再让安装死在建网一步、
  # 报错还远离根因。
  local use_ipv6=0
  if check_ipv6_support; then
    echo "🚀 系统支持 IPv6，尝试启用并验证 Docker IPv6..."
    if configure_docker_ipv6 && docker_ipv6_usable; then
      use_ipv6=1
      echo "✅ Docker IPv6 验证可用，使用 IPv6 版 Compose"
    else
      echo "⚠️ Docker IPv6 配置/验证未通过，降级使用 IPv4 版 Compose（面板功能不受影响）"
    fi
  fi
  if [[ "$use_ipv6" == "1" ]]; then
    DOCKER_COMPOSE_URL="$DOCKER_COMPOSEV6_URL"
  else
    DOCKER_COMPOSE_URL="$DOCKER_COMPOSEV4_URL"
  fi
  echo "📡 选择配置文件：$(basename "$DOCKER_COMPOSE_URL")"
  # R8-J-A 附带清理：不再靠 set -e 隐式中止，显式判返回值并给出
  # 路径信息，与更新路径（download_panel_update_compose）的口径对齐。
  # R8-011：先落候选文件、过 validate_panel_compose_content 内容校验
  # 才转正落盘（与更新路径同口径），不再下载直落 docker-compose.yml。
  local compose_candidate
  compose_candidate=$(mktemp "./.docker-compose.yml.install.XXXXXX") || return 1
  if ! download_verified_routed "$DOCKER_COMPOSE_URL" "$compose_candidate"; then
    rm -f "$compose_candidate"
    echo "❌ 下载 Compose 配置失败，安装终止: $DOCKER_COMPOSE_URL"
    return 1
  fi
  if ! validate_panel_compose_content "$compose_candidate" "$RESOLVED_VERSION"; then
    rm -f "$compose_candidate"
    echo "❌ 下载的 Compose 配置内容校验失败（须为合法 Compose 文件且包含 backend 与 frontend 服务），安装终止"
    return 1
  fi
  if ! chmod 0644 "$compose_candidate" || ! mv "$compose_candidate" docker-compose.yml; then
    rm -f "$compose_candidate"
    echo "❌ 写入 Compose 配置失败，安装终止"
    return 1
  fi
  # R6-L8-F-01：旧版资产模板可能没有可信代理跳数传递行，落盘前补齐
  # （新版模板自带、此步自动跳过）。
  ensure_compose_trusted_proxy_hops docker-compose.yml || true
  # B3-NEW-01：旧版资产模板可能没有后端 dns 行，落盘前补齐
  # （新版模板自带、此步自动跳过；新装无存量可保，只注标准行）。
  ensure_compose_backend_dns docker-compose.yml || true
  echo "✅ 文件准备完成"

  # R18-C4-01: 新装默认 OVO_TRUSTED_PROXIES 不再留空——按本次部署
  # 实际使用的 Compose 网络子网预填（与 docker-compose.yml 的
  # networks 段同一来源），否则全站访客共用一个登录限流桶。抽不
  # 到合法子网时留空并告警，装完按 .env 内指引手工填。
  local trusted_proxies
  trusted_proxies=$(panel_compose_network_subnets docker-compose.yml)
  if [[ -z "$trusted_proxies" ]]; then
    echo "⚠️ 未能从 docker-compose.yml 读到网络子网，OVO_TRUSTED_PROXIES 留空：所有访客将共用一个登录限流桶，装完请按 .env 内指引手工填入转发者所在子网并重启后端"
  else
    echo "🌐 已按本次部署的 Compose 网络子网预填 OVO_TRUSTED_PROXIES=$trusted_proxies"
  fi

  # P2-03: .env 落盘走「同目录临时文件 + 校验 + chmod 600 + mv 原子
  # 换名」（与 upsert_env_var / writeFileAtomicWithMode 同口径）。
  # 旧实现 cat > .env 先截断目标再写：中途被杀/磁盘满即留截断
  # .env，且 chmod 600 在写完之后才执行，被杀在两者之间时密钥以
  # 宽权限留盘。现任一步失败都只删临时文件、原 .env（强制重装场
  # 景）逐字不动。
  local env_tmp
  env_tmp=$(mktemp "./.env.install.XXXXXX") || {
    echo "❌ 写入 .env 失败：无法创建临时文件，安装终止"
    return 1
  }
  if ! cat > "$env_tmp" <<EOF
JWT_SECRET=$JWT_SECRET
FRONTEND_PORT=$FRONTEND_PORT
BACKEND_PORT=$BACKEND_PORT
OVO_VERSION=$RESOLVED_VERSION
FLMX_VERSION=$RESOLVED_VERSION
# 可信代理名单 OVO_TRUSTED_PROXIES（逗号分隔的 CIDR 名单）：
# 后端据此决定是否采信反代传来的 X-Forwarded-For 以取得真实
# 客户端 IP（登录限流、按 IP 的审计都以这个 IP 分桶）。新装时
# 脚本已按本次部署的 Compose 网络子网（networks 段）预填；留空
# ＝只信回环来源、不采信任何转发头。
# 何时填：标准部署里后端经前端容器转发，不填时后端只看得到
# 前端容器 IP——所有访客共用一个限流桶：一人狂刷登录会连累
# 全体被限流，审计记录里的来源 IP 也全是同一个容器地址。凡
# 经前端容器或其他反代访问后端的部署，都应把转发者所在子网
# 填进来；后端直连暴露、无任何反代时才留空。
# 填什么：转发者所在子网的 CIDR。新装模板的缺省子网为
# 172.30.0.0/16（见随版 docker-compose-v4.yml / -v6.yml 的
# networks 段），照缺省部署即填 172.30.0.0/16；改过子网的按
# 实际填（docker network inspect 查该网络的 Subnet）。前面
# 还隔着其他反代时，把那一跳的子网一并加进来、逗号分隔。
# 填错的后果：范围过宽会让被信任子网内的任何机器都能伪造
# X-Forwarded-For 冒充任意 IP——绝不要填 0.0.0.0/0（等于向
# 任意来源开放伪造，限流与 IP 审计全部失效）；填了无关子网
# 则等于没填（仍不采信、仍是共享桶），且不报错、只能靠自检
# 发现。
# 生效方式：改完重启后端（docker compose up -d backend，或
# 用菜单「2. 更新面板」）。
# 自检：换一个网络（如手机流量）登录一次面板，再看登录记
# 录或后端日志中这条登录的客户端 IP：是新网络的公网 IP 即
# 已生效；若仍是 172.30.x 的容器地址，就是子网没填对。
OVO_TRUSTED_PROXIES=$trusted_proxies

DB_TYPE=$DB_TYPE
DATABASE_URL=$DATABASE_URL

POSTGRES_DB=$POSTGRES_DB
POSTGRES_USER=$POSTGRES_USER
POSTGRES_PASSWORD=$POSTGRES_PASSWORD
EOF
  then
    rm -f "$env_tmp"
    echo "❌ 写入 .env 失败，安装终止"
    return 1
  fi
  # 落盘前校验临时文件含全部必需键且非空：截断/半写文件不得转正。
  if ! grep -q '^JWT_''SECRET=[^[:space:]#][^[:space:]]*' "$env_tmp" \
    || ! grep -q '^FRONTEND_PORT=[0-9][0-9]*$' "$env_tmp" \
    || ! grep -q '^BACKEND_PORT=[0-9][0-9]*$' "$env_tmp"; then
    rm -f "$env_tmp"
    echo "❌ 写入 .env 失败：临时文件缺必需键（JWT_SECRET/FRONTEND_PORT/BACKEND_PORT），安装终止（原 .env 未改动）"
    return 1
  fi
  # M-01: .env 含 JWT_SECRET/数据库密码，禁止全局可读；设权失败
  # 不得带着宽权限的密钥文件继续走完安装并报成功。chmod 在 mv
  # 之前对临时文件执行：失败时原 .env 未动、临时文件随即删除。
  if ! chmod 600 "$env_tmp"; then
    rm -f "$env_tmp"
    echo "❌ 设置 .env 权限 600 失败，安装终止（.env 含 JWT_SECRET/数据库密码，不得以宽权限留盘；原 .env 未改动）"
    return 1
  fi
  if ! mv "$env_tmp" .env; then
    rm -f "$env_tmp"
    echo "❌ 写入 .env 失败：无法把新内容移入 .env，安装终止（原 .env 未改动）"
    return 1
  fi
  # P3-04: 环境变量指定了初始口令时同样落盘（见函数头注），此
  # 后重建不再依赖本次进程环境；写盘失败即终止。
  if ! panel_persist_admin_password_to_env .env; then
    echo "❌ 写入 .env 失败：无法落盘 OVO_ADMIN_PASSWORD，安装终止"
    return 1
  fi

  # 共存身份（C2-01/C2-06）：新装把专属容器/卷/网络名写入 .env，
  # Compose 据此命名，与同机其他面板的缺省名不再相撞。写入失败
  # 即终止：缺身份键的部署后续会按模板缺省名找资源（挂空卷族）。
  if ! write_new_panel_identity; then
    echo "❌ 写入面板身份键（容器/卷/网络名）失败，安装终止"
    return 1
  fi

  echo "🚀 启动 docker 服务..."
  if [[ "$DB_TYPE" == "postgres" ]]; then
    up_log=$(mktemp)
    if ! $DOCKER_CMD up -d postgres >"$up_log" 2>&1; then
      report_compose_up_failure "$up_log" "PostgreSQL " "，已中止后续启动，未打印成功信息与默认凭据。"
      rm -f "$up_log"
      return 1
    fi
    cat "$up_log"
    rm -f "$up_log"
    # I-F1-06: PG 健康等待改与同函数后端支同形（守卫＋失败指引
    # 块）——旧实现裸调用，失败时只有等待函数自身的超时两行，无
    # 「部署未完成」宣告、无 logs 指引、无后续路径提示。
    if ! wait_for_postgres_healthy; then
      echo "❌ 部署未完成：PostgreSQL 未通过健康检查，已中止后续启动，未打印成功信息与默认凭据。"
      echo "🔍 排查指引：在部署目录执行 $DOCKER_CMD logs postgres 查看数据库日志；修复后重新运行本脚本、选择「2. 更新面板」即可完成启动。"
      return 1
    fi
  fi
  # R9-03: up 失败旧实现靠 set -e 静默退出、零失败指引，留下的半
  # 成品状态也无回执点名出口。现显式守卫，失败即点名唯一出口。
  up_log=$(mktemp)
  if ! $DOCKER_CMD up -d backend frontend >"$up_log" 2>&1; then
    report_compose_up_failure "$up_log" "面板" "，未打印成功信息与默认凭据。"
    rm -f "$up_log"
    return 1
  fi
  cat "$up_log"
  rm -f "$up_log"

  # R8-J-C: 完成块之前先过既有后端健康等待——更新（start_panel_
  # after_update）与迁移路径均有此把关，安装路径此前独缺，up -d 后
  # 直达成功块：后端 crash-loop 时用户拿到的是打不开的访问地址与
  # 默认凭据、且无日志指引。失败时不印成功块，改印失败 + logs
  # 指引（与迁移路径的处置风格一致）。
  if ! wait_for_panel_healthy; then
    echo "❌ 部署未完成：面板服务未通过健康检查，已跳过成功信息与默认凭据打印。"
    echo "🔍 排查指引：在部署目录执行 $DOCKER_CMD logs backend frontend 查看服务日志；修复后重新运行本脚本、选择「2. 更新面板」即可完成启动。"
    return 1
  fi

  echo "🎉 部署完成"
  local _pub_ip
  _pub_ip=$(get_public_ip)
  echo "🌐 访问地址: http://${_pub_ip}:$FRONTEND_PORT"
  echo "📖 部署完成后请阅读下使用文档，求求了啊，不要上去就是一顿操作"
  echo "📚 文档地址: https://yhfc1775-maker.github.io/ovo/"
  print_initial_admin_credentials


}

# 更新功能
# FIX2-C #9（V6 P3）：读取实际运行中的后端容器镜像 tag 作为部署
# 版本。.env 的版本键（OVO_VERSION）是「打算跑的版本」，可能与正在跑的
# 镜像不一致（手改 .env、升级中途失败）；防降级判定若只信 .env
# 会被这种不一致绕过。取不到（容器不在、无 tag 等）时返回非 0，
# 调用方回退 .env 口径。
get_deployed_panel_version() {
  local container="${PANEL_BACKEND_CONTAINER:-$DEFAULT_PANEL_BACKEND_CONTAINER}"
  local image tag
  image=$(docker inspect -f '{{.Config.Image}}' "$container" 2>/dev/null) || return 1
  [[ -n "$image" ]] || return 1
  image="${image%%@*}"   # 去 digest
  tag="${image##*:}"     # 去 registry/repo 前缀，只留 tag
  # 无 tag（tag 与整串相同）、或误把注册表端口当 tag（含 /）都算取不到。
  if [[ -z "$tag" || "$tag" == "$image" || "$tag" == */* ]]; then
    return 1
  fi
  printf '%s' "$tag"
}

# R18-A2-08：更新路径的只读端口预检——安装有、更新无的不对称。
# 在备份之前检查 BACKEND_PORT/FRONTEND_PORT 是否被占用：端口空
# 同律）时放行；被非自家占用时点名并中止——不自动换端口，更新
# 改端口会改变访问地址，须由操作员显式决定；占用者不明时
# fail-closed 中止。端口读数缺失/非法同样中止（validate 已先行
# 校验，本函数独立调用时亦须自守）。
panel_preflight_update_port_conflicts() {
  local backend_port frontend_port
  backend_port=$(get_env_var BACKEND_PORT || true)
  frontend_port=$(get_env_var FRONTEND_PORT || true)
  if [[ ! "$backend_port" =~ ^[0-9]+$ ]] || [[ ! "$frontend_port" =~ ^[0-9]+$ ]]; then
    echo "❌ 更新端口预检失败：.env 的 BACKEND_PORT/FRONTEND_PORT 读数缺失或非法（后端：${backend_port:-空}，前端：${frontend_port:-空}），更新终止"
    return 1
  fi
  local backend_container="${PANEL_BACKEND_CONTAINER:-$DEFAULT_PANEL_BACKEND_CONTAINER}"
  local frontend_container="${PANEL_FRONTEND_CONTAINER:-$NEW_PANEL_FRONTEND_CONTAINER}"
  local label port owner
  for label in "后端:$backend_port" "前端:$frontend_port"; do
    port="${label#*:}"
    label="${label%%:*}"
    if panel_port_is_listening "$port"; then
      if panel_port_owned_by "$port" "$backend_container" "$frontend_container"; then
        echo "ℹ️ ${label}端口 $port 正被自家容器占用（更新原地重建）"
        continue
      fi
      owner=$(panel_port_listener_owner "$port" || true)
      echo "❌ ${label}端口 $port 已被占用（占用者：${owner:-未知}），更新终止：请先释放该端口，或确认占用者身份后再更新（更新不自动换端口）"
      return 1
    fi
  done
  echo "✅ 更新端口预检通过：后端端口 $backend_port、前端端口 $frontend_port 未被非自家占用"
  return 0
}

update_panel() {
  echo "🔄 开始更新面板..."

  # H1-05: 更新路径同样先过小内存机 swap 防线：存量小内存面板机
  # 可能只走更新路径、从未经过新装，swap 供给缺口只有这里能补上
  # （全集口径见 ensure_small_host_swap 头注）。失败只告警续行，
  # 更新主流程不因本步半途死。
  ensure_small_host_swap || echo "⚠️ swap 检查步未完成（见上 ❌ 行），更新继续；该机 OOM 风险未解除，请按上方人工建法处理后以 free -h; swapon --show 自检"

  check_docker noinstall || {
    echo "❌ 未检测到 Docker，本机没有面板部署，无法更新"
    return 1
  }
  resolve_panel_deployment || return 1
  # R18-A2-04：更新入口先过 $ 守卫（此刻已 cd 到部署目录，.env
  # 即部署 .env）——后续校验/钉键/改名全读安全相关键。
  panel_reject_env_dollar_values || return 1
  # A2-08：实例 id 硬守卫——部署 .env/环境变量的非法 id 不得沿
  # 读路径回落口径静默按默认实例继续更新。
  panel_assert_instance_id_valid || return 1
  # 更新无确认环节，动手前把目标点名（实例身份体现在后端容器名
  # 后缀上），与卸载确认同口径（B2-04）。
  echo "🎯 本次更新目标：部署目录：$PANEL_DEPLOY_DIR，后端容器：${PANEL_BACKEND_CONTAINER:-未知}"
  validate_panel_update_environment || return 1

  # R18-A2-08：更新路径的只读端口预检——备份之前先确认两端口未
  # 被非自家占用；被占即点名中止，不自动换端口。
  panel_preflight_update_port_conflicts || return 1

  # R18-R2-C3-01：存量部署补发安装唯一身份——备份之前落盘，
  # 备份 .env 已含新键，回滚亦保留身份（身份一旦签发永不撤销；
  # 否则回滚后再升级会另发身份、表名再切一次）。只补缺、绝不
  # 重写已有键；写入失败即中止（此时容器未动、compose 未换）。
  if ! ensure_panel_install_id; then
    echo "❌ 安装唯一身份补发失败，更新已中止（未改动现有部署与运行中的服务）"
    return 1
  fi

  # R18-A2-05：回滚口状态复位——同进程内多次 update_panel 调用
  # （套件同子 shell 两幕）不得把上一次的重建标记与回滚卷带到下
  # 一次；本次的标记在重建前置位、回滚卷在钉键后定格（见下）。
  PANEL_UPDATE_REBUILD_STARTED=""
  UPDATE_ROLLBACK_SQLITE_VOLUME=""

  CURRENT_DB_TYPE=$(get_current_db_type)
  echo "🗄️ 当前数据库类型：$CURRENT_DB_TYPE"

  # A11-132-03: 目标版本感知 + 防降级。旧实现恒取 latest 且不看当前版本：
  # ① 定版意图被静默忽略、直升 latest；② 本机版本高于 latest 时
  # 构成静默降级覆写。现与面板内升级（system_upgrade）口径对齐：
  # 目标版本走下方优先级链；写入前与 .env 的版本键（OVO_VERSION）
  # 比较，两侧都可解析且目标更低时拒绝；
  # 同版本按重装继续（与面板口径一致）。
  local current_version cmp_result
  current_version=$(get_env_var "OVO_VERSION" || true)
  # S1-F02：旧键 FLUX_VERSION 已退场，不再回退读；.env 无
  # OVO_VERSION 时 current_version 为空，由下方实际运行版本交叉
  # 核对补位（取不到实际版本时保持空口径、按「未知」输出）。
  # GARBAGE-AUDIT A1：升级前 .env 版本 tag 在此定格（下方与实际运
  # 行版本交叉核对会覆写 current_version）：升级收尾按此 tag 定点
  # 删除旧镜像；两者不一致时收尾对实际运行 tag 再补一轮同口径
  # 清理（见 cleanup_old_panel_images_after_update）。
  local pre_update_env_version="$current_version"
  # FIX2-C #9：与实际运行版本交叉核对——两者不一致时告警并以实际
  # 运行版本为准做防降级判定（.env 可能被手改或停留在失败的升级
  # 目标上，只信它会放过真实降级）。取不到实际版本时保持 .env 口径。
  local deployed_version
  deployed_version=$(get_deployed_panel_version || true)
  if [[ -n "$deployed_version" && "$deployed_version" != "$current_version" ]]; then
    echo "⚠️ .env 记录版本（${current_version:-未知}）与实际运行版本（$deployed_version）不一致，防降级判定以实际运行版本为准"
    current_version="$deployed_version"
  fi
  # L2-12（R5-FD）：目标版本走 resolve_version 同一优先级链
  # VERSION > OVO_VERSION > PINNED_VERSION > latest。
  # 旧实现只认 VERSION、其余情形直取 latest：以版本键定版更新时被
  # 静默升到 latest（且自更新腿先按版本键换上定版脚本再 re-exec，
  # 菜单 2 却跳 latest，意图自相矛盾）；定版 install.sh 更新 agent
  # 时 honors PINNED、本脚本却恒升 latest，两侧不对齐。定版来源在
  # 输出中点名，不静默吞掉。
  local target_source=""
  if [[ -n "${VERSION:-}" ]]; then
    LATEST_VERSION="$VERSION"
    target_source="VERSION"
  elif [[ -n "${OVO_VERSION:-}" ]]; then
    LATEST_VERSION="$OVO_VERSION"
    target_source="OVO_VERSION"
  elif [[ -n "${PINNED_VERSION:-}" ]]; then
    LATEST_VERSION="$PINNED_VERSION"
    target_source="PINNED_VERSION"
  fi
  if [[ -n "$target_source" ]]; then
    echo "📌 指定更新版本：$LATEST_VERSION（来源：环境变量 $target_source，当前版本：${current_version:-未知}）"
  else
    echo "🔍 获取最新版本号..."
    LATEST_VERSION=$(resolve_latest_release_tag) || {
      echo "❌ 无法获取最新版本号，更新终止"
      return 1
    }
    echo "🆕 最新版本：$LATEST_VERSION（当前版本：${current_version:-未知}）"
  fi
  # A1-03：显式目标版本在拼 URL/镜像 tag 前先过格式校验，与
  # resolve_version 同律（update 的版本链是其之外的第二入口，
  # 两处同守）。latest 解析值由解析侧渠道文法把关，不在此重
  # 复校验。
  if [[ -n "$target_source" ]] && ! panel_validate_explicit_version "$LATEST_VERSION"; then
    echo "❌ 环境变量 $target_source 指定的版本号格式非法：$LATEST_VERSION（须以字母或数字开头、仅含字母/数字/点/连字符，如 1.9.9 或 1.9.9-rc.1），更新终止"
    return 1
  fi
  # M-2：更新链第二入口同律归一化——LATEST_VERSION 随后进
  # set_compose_urls_by_version（compose 下载 URL）与 OVO_VERSION
  #（镜像 tag；两者均为裸 tag 形态，:v2.1.18 镜像亦不存在）。
  # 防降级比较 panel_version_gate_cmp 本就剥 v，归一化后口径一致。
  LATEST_VERSION="$(panel_normalize_explicit_version "$LATEST_VERSION")"
  # 防降级与 Go 面 compareVersions 同口径（A11-132-06）：经
  # panel_version_gate_cmp 判定，两侧皆非空而不可比（带粘连后
  # 缀的低版本如目标 2.1.1-rc1 对现行 2.1.2）即 fail-closed 拒
  # 绝——旧实现只认回显 "-1"、不可比即放行，构成静默降级。现
  # 行版本为空（读不到任何版本键与运行版本）时无从判定降级，
  # 维持放行。
  cmp_result=$(panel_version_gate_cmp "$LATEST_VERSION" "$current_version" || true)
  if [[ -z "$cmp_result" && -n "$current_version" ]]; then
    echo "❌ 目标版本 $LATEST_VERSION 与当前版本 $current_version 至少一侧格式不可比（版本段须为纯数字，带后缀的版本如 2.1.1-rc1 不可作更新目标），拒绝更新以防静默降级。如确需安装该版本请手动处理。"
    return 1
  fi
  if [[ "$cmp_result" == "-1" ]]; then
    echo "❌ 目标版本 $LATEST_VERSION 低于当前版本 $current_version，拒绝降级更新。如确需降级请手动处理。"
    return 1
  fi
  if [[ "$cmp_result" == "0" ]]; then
    echo "ℹ️ 目标版本与当前版本相同，将按同版本重装继续"
  fi
  set_compose_urls_by_version "$LATEST_VERSION"

  echo "🔽 下载最新配置文件..."
  # F-052 变体：更新不随主机 IPv6 现状擅自切换 compose 版本——已有部署
  # 的网络是按原版本创建的，v4→v6（或反之）切换会重建网络。现有
  # compose 带 v6 子网标记就继续 v6、否则继续 v4；无现有文件时才按
  # 主机能力选版。
  if [[ -f "$PANEL_DEPLOY_DIR/docker-compose.yml" ]] && grep -q "fd00:dead:beef" "$PANEL_DEPLOY_DIR/docker-compose.yml"; then
    DOCKER_COMPOSE_URL="$DOCKER_COMPOSEV6_URL"
  elif [[ -f "$PANEL_DEPLOY_DIR/docker-compose.yml" ]]; then
    DOCKER_COMPOSE_URL="$DOCKER_COMPOSEV4_URL"
  else
    DOCKER_COMPOSE_URL=$(get_docker_compose_url)
  fi
  echo "📡 选择配置文件：$(basename "$DOCKER_COMPOSE_URL")"
  download_panel_update_compose "$DOCKER_COMPOSE_URL" || return 1
  if ! validate_panel_update_compose; then
    rm -f "$UPDATE_COMPOSE_CANDIDATE"
    UPDATE_COMPOSE_CANDIDATE=""
    return 1
  fi

  echo "💾 备份当前配置和数据库..."
  if ! create_panel_update_backup "$CURRENT_DB_TYPE"; then
    rm -f "$UPDATE_COMPOSE_CANDIDATE"
    UPDATE_COMPOSE_CANDIDATE=""
    echo "❌ 更新前备份失败，更新已中止（未改动现有部署与运行中的服务）"
    # R9-03: 备份失败若源于后端容器不存在，更新路径无从收敛、菜
    # 单 1 又被守卫拒绝，回执须经指引点名处置路径；容器不存在的
    # 成因不预断（首装未完成的半成品／已有部署容器被误删两可，
    # RA-3 #5），指引内先查数据卷再分流。容器存在的常规部署不
    # 打印此指引（其备份失败多为磁盘/权限问题，强制重装不是解法）。
    if ! docker inspect "${PANEL_BACKEND_CONTAINER:-$DEFAULT_PANEL_BACKEND_CONTAINER}" >/dev/null 2>&1; then
      echo "   后端容器不存在：更新无法为不存在的容器备份数据。容器不存在既可能是首次安装未完成，也可能是已有部署的容器被误删——先按下方指引确认数据卷再决定。"
      print_force_reinstall_guidance
    fi
    return 1
  fi

  echo "⬇️ 拉取最新镜像..."
  if ! pull_panel_update_images "$CURRENT_DB_TYPE"; then
    rm -f "$UPDATE_COMPOSE_CANDIDATE"
    UPDATE_COMPOSE_CANDIDATE=""
    echo "❌ 镜像拉取失败，现有服务保持运行"
    return 1
  fi

  # 钉键与改名解耦（FIX199-B）：卷/网络/项目键的钉值此前只挂在
  # apply_panel_identity_rename 内、且排在其「不触发改名即早退」
  # 之后——容器键齐全非旧名（不触发改名）或运维以
  # PANEL_IDENTITY_RENAME=0 关掉改名时，缺卷键的存量走脚本更新
  # 同样跳过钉键、重建落模板新缺省挂空卷（与 1.9.8 面板内升级
  # 事故同族）。故在换 compose/重建之前，以 resolve 已定格的现
  # 行容器名无条件先钉一遍，与改名开关、是否触发改名完全解耦；
  # 改名函数内的原有钉键保留（其停删前序语义不变，此处已钉则
  # 为无操作）。本步位于更新备份之后：回滚恢复的 .env 保持钉键
  # 前原样。钉键失败即中止——此时 compose 未换、容器未动，钉入
  # 的每个值都是自真实容器实读的有效值，留存无害，不走回滚。
  if ! panel_pin_missing_resource_keys "${PANEL_BACKEND_CONTAINER:-$DEFAULT_PANEL_BACKEND_CONTAINER}" "${PANEL_POSTGRES_CONTAINER:-$DEFAULT_PANEL_POSTGRES_CONTAINER}"; then
    echo "❌ 资源键钉值失败，更新已中止（未改动现有部署与运行中的服务）"
    return 1
  fi

  if ! activate_panel_update_files; then
    if rollback_panel_update "$CURRENT_DB_TYPE"; then
      echo "✅ 已恢复更新前版本与配置（数据库恢复情况见上方回滚记录）"
    else
      echo "❌ 自动回滚失败，请从 $UPDATE_BACKUP_DIR 手动恢复"
    fi
    return 1
  fi

  # 存量身份改名（默认执行）：新版 .env 已落盘，此处把仍为旧缺省
  # 名/缺键的容器身份切换为现行名（只动容器名），随后按新名重建
  # 并健康检查；写入失败与启动失败共用同一回滚口（恢复更新前
  # .env＋compose 并按旧名拉起）。
  if ! apply_panel_identity_rename; then
    echo "❌ 身份改名写入失败，更新已中止"
    if rollback_panel_update "$CURRENT_DB_TYPE"; then
      echo "✅ 已恢复更新前版本与配置（数据库恢复情况见上方回滚记录）"
    else
      echo "❌ 自动回滚失败，请从 $UPDATE_BACKUP_DIR 手动恢复"
    fi
    return 1
  fi

  # 升级后卷名自检的期望值在此定格（verify_panel_update_sqlite_
  # volume）：改名钉键已毕、重建未启，此刻 panel_sqlite_volume_
  # name 的取值即重建将用的有效卷名——已有键路径是原键值、改名
  # 路径是钉键后值（实读旧容器或旧缺省）。必须在重建前取：重建
  # 后 .env 与容器都已是新态，事后追认无从分辨挂错没挂错。
  local update_expected_sqlite_volume
  update_expected_sqlite_volume=$(panel_sqlite_volume_name)
  # R18-A2-05：回滚恢复数据库的目标卷——钉键后的有效卷名（与自检
  # 期望同源）。备份 .env 是钉键前的（可能无键），回滚时不能再从
  # 恢复后的 .env 推导卷名（无键回退 sqlite_data 会指错卷），故在
  # 此定格进全局供 rollback_panel_update 使用。
  UPDATE_ROLLBACK_SQLITE_VOLUME="$update_expected_sqlite_volume"
  # A2-02：PG 部署同点定格 PG 卷期望（口径同上：重建前取，事后
  # 追认无从分辨），自检在 SQLite 自检之后并列执行。
  local update_expected_postgres_volume=""
  if [[ "$CURRENT_DB_TYPE" == "postgres" ]]; then
    update_expected_postgres_volume=$(panel_postgres_volume_name)
  fi

  # R18-R2-A2-01：A2-09 的卷内容检查原在重建之后——新后端一启
  # 动即在空卷上播种 gost.db，事后检查恒过、同名空卷更新照报
  # 成功。检查前移到重建之前（verify_panel_update_sqlite_volume_
  # before_rebuild）：此刻期望卷仍是旧后端的数据卷，卷内无
  # gost.db 即 fail-closed 中止更新（新后端永不启动播种）。失败
  # 走统一回滚口（此时新文件已激活、改名已毕，只恢复配置；重建
  # 未开始，数据库无需恢复）。
  if ! verify_panel_update_sqlite_volume_before_rebuild "$update_expected_sqlite_volume"; then
    if rollback_panel_update "$CURRENT_DB_TYPE"; then
      echo "✅ 已恢复更新前版本与配置（数据库恢复情况见上方回滚记录）"
    else
      echo "❌ 自动回滚失败，请从 $UPDATE_BACKUP_DIR 手动恢复"
    fi
    return 1
  fi

  # NETLABEL-211：重建前先对存量网络标签对账（旧世代模板建的网
  # 络标签与现行模板键名不符时 up 必被 incorrect label 拒绝、升
  # 级死局无自愈）。对账失败（外来容器占用该网络）时旧服务尚未
  # 被重建，走统一回滚口恢复更新前文件与服务。
  if ! panel_reconcile_network_label; then
    echo "🛑 存量网络标签对账未通过"
    if rollback_panel_update "$CURRENT_DB_TYPE"; then
      echo "✅ 已恢复更新前版本与配置（数据库恢复情况见上方回滚记录）"
    else
      echo "❌ 自动回滚失败，请从 $UPDATE_BACKUP_DIR 手动恢复"
    fi
    return 1
  fi

  echo "🚀 原地重建更新后的服务..."
  # R18-A2-05：自此新版本后端可能启动并前向迁移数据库，回滚必须
  # 恢复数据库（见 rollback_panel_update 的门控）。
  PANEL_UPDATE_REBUILD_STARTED=1
  if ! start_panel_after_update "$CURRENT_DB_TYPE"; then
    echo "🛑 新版本启动失败"
    if rollback_panel_update "$CURRENT_DB_TYPE"; then
      echo "✅ 已恢复更新前版本与配置（数据库恢复情况见上方回滚记录）"
    else
      echo "❌ 自动回滚失败，请从 $UPDATE_BACKUP_DIR 手动恢复"
    fi
    return 1
  fi

  if ! verify_panel_update_sqlite_volume "$update_expected_sqlite_volume"; then
    echo "🛑 升级后卷名自检未通过"
    if rollback_panel_update "$CURRENT_DB_TYPE"; then
      echo "✅ 已恢复更新前版本与配置（数据库恢复情况见上方回滚记录）"
    else
      echo "❌ 自动回滚失败，请从 $UPDATE_BACKUP_DIR 手动恢复"
    fi
    return 1
  fi

  # A2-02：PG 部署并列验 PG 卷（SQLite 自检比的是后端 /app/data，
  # 对 PG 数据卷毫无覆盖；两面都过才算更新完成）。
  if [[ "$CURRENT_DB_TYPE" == "postgres" ]] && ! verify_panel_update_postgres_volume "$update_expected_postgres_volume"; then
    echo "🛑 升级后 PG 卷名自检未通过"
    if rollback_panel_update "$CURRENT_DB_TYPE"; then
      echo "✅ 已恢复更新前版本与配置（数据库恢复情况见上方回滚记录）"
    else
      echo "❌ 自动回滚失败，请从 $UPDATE_BACKUP_DIR 手动恢复"
    fi
    return 1
  fi

  # GARBAGE-AUDIT A1：健康检查与卷名自检全过、升级已成定局后，
  # 按升级前版本 tag 定点删除旧 backend/frontend 镜像（失败只告
  # 警不回滚）。current_version 经实际运行版本交叉核对后可能与
  # .env 记录不同，两者不同则各清一轮（均为本部署自己的旧 tag）。
  cleanup_old_panel_images_after_update "$pre_update_env_version" "$LATEST_VERSION"
  if [[ "$current_version" != "$pre_update_env_version" ]]; then
    cleanup_old_panel_images_after_update "$current_version" "$LATEST_VERSION"
  fi

  echo "✅ 更新完成"
}


migrate_to_postgres() {
  local current_db_type postgres_db postgres_user postgres_password database_url
  local env_snapshot pgloader_source

  echo "🔄 开始迁移 SQLite -> PostgreSQL..."
  check_docker noinstall || {
    echo "❌ 未检测到 Docker，本机没有面板部署，无法迁移"
    return 1
  }
  # A2-08：实例 id 硬守卫（迁移按 cwd .env 工作，与 update 同律）。
  panel_assert_instance_id_valid . || return 1

  if [[ ! -f ".env" ]]; then
    echo "❌ 未找到 .env 文件，请先安装面板"
    return 1
  fi

  # R18-A2-04：迁移入口先过 $ 守卫（迁移按 cwd .env 工作）——后
  # 续钉键/卷名读取全读安全相关键。
  panel_reject_env_dollar_values || return 1

  # 共存守卫（C2-01＋AI-02）：迁移要按名停容器、按名挂数据卷，归属
  # 必须在任何下载/写入之前先定。旧实现守卫排在下方「缺 Compose 先
  # 下载」之后——他人目录（只有 .env）会被先下载本面板 Compose、亲
  # 手制造归属证据再通过守卫（自备证据旁路）；且旧守卫以
  # is_foreign 为合取项，build: 型 Compose（无 image: 行）令其恒
  # 假、守卫整体跳过。现与 resolve 同口径单判据：未显式指定后端容
  # 器名时，归属证据链（容器实物镜像 / Compose 的 image 行 / .env
  # 专属名声明）任一成立才放行；归属未证（含 build: 型、Compose
  # 缺失且无其他证据）一律终止、未做任何修改，确为自家部署请显式
  # 指定后重试。
  if [[ -z "${PANEL_BACKEND_CONTAINER:-}" ]]; then
    local migrate_backend_container
    migrate_backend_container=$(detect_panel_backend_container || true)
    if ! panel_deploy_dir_is_ours "." "$migrate_backend_container"; then
      echo "❌ 当前目录的部署不属于本面板或归属无法证实（Compose 的 image 行未引用本面板镜像、.env 未声明本面板专属后端名、后端容器未运行本面板镜像），迁移终止，未做任何修改"
      echo "   如确为本面板部署（例如改用了自建镜像），请用 PANEL_BACKEND_CONTAINER=<后端容器名> 显式指定后重试。"
      return 1
    fi
  fi

  # A migration stops the deployed services and changes the database backend.
  # Require an explicit confirmation after the directory ownership gate and
  # before any compose download, backup, volume or container operation.
  echo "⚠️ 即将把 SQLite 数据迁移到 PostgreSQL：迁移会停止面板服务并切换数据库，确认切换后不可由本脚本撤销；失败时脚本会按快照回滚。"
  local migrate_confirm="${PANEL_MIGRATE_CONFIRM:-}"
  if [[ "$migrate_confirm" != "1" ]]; then
    if [[ ! -t 0 ]]; then
      echo "❌ 迁移需要交互确认；非交互运行请先设置 PANEL_MIGRATE_CONFIRM=1 明确确认后重试，未做任何修改"
      return 1
    fi
    read -r -p "确认停止服务并将 SQLite 迁移到 PostgreSQL 吗？不可逆切换点在确认后开始 (y/N): " migrate_confirm || migrate_confirm=""
    if [[ "$migrate_confirm" != "y" && "$migrate_confirm" != "Y" ]]; then
      echo "❌ 未确认，迁移取消，未做任何修改"
      PANEL_OP_CANCELLED="1"
      return 0
    fi
  else
    echo "✅ 已收到显式迁移确认，继续执行"
  fi

  if [[ ! -f "docker-compose.yml" ]]; then
    echo "⚠️ 未找到 docker-compose.yml 文件，正在下载..."
    ensure_compose_urls_initialized || return 1
    DOCKER_COMPOSE_URL=$(get_docker_compose_url)
    echo "📡 选择配置文件：$(basename "$DOCKER_COMPOSE_URL")"
    # R8-J-A 附带清理：显式判返回值（原靠 set -e 隐式中止，无路径信息）。
    # R8-011：与首装同口径——先落候选、过内容校验才转正落盘。
    local migrate_compose_candidate
    migrate_compose_candidate=$(mktemp "./.docker-compose.yml.install.XXXXXX") || return 1
    if ! download_verified_routed "$DOCKER_COMPOSE_URL" "$migrate_compose_candidate"; then
      rm -f "$migrate_compose_candidate"
      echo "❌ 下载 Compose 配置失败，迁移终止: $DOCKER_COMPOSE_URL"
      return 1
    fi
    if ! validate_panel_compose_content "$migrate_compose_candidate" "${RESOLVED_VERSION:-}"; then
      rm -f "$migrate_compose_candidate"
      echo "❌ 下载的 Compose 配置内容校验失败（须为合法 Compose 文件且包含 backend 与 frontend 服务），迁移终止"
      return 1
    fi
    if ! chmod 0644 "$migrate_compose_candidate" || ! mv "$migrate_compose_candidate" docker-compose.yml; then
      rm -f "$migrate_compose_candidate"
      echo "❌ 写入 Compose 配置失败，迁移终止"
      return 1
    fi
    echo "✅ docker-compose.yml 下载完成"
  fi

  # R3-F7-02：install.md 宣称安装、更新与迁移都会保证可信代理跳数
  # 传递行存在（R6-L8-F-01）；旧实现只在上方「Compose 缺失 → 下载」
  # 分支内补行，常态迁移（Compose 已存在）缺行不补、迁移后仍旧缺
  # 行。现把补行提到分支外无条件执行：函数内已有该行即返回、
  # best-effort（|| true）与安装/更新同口径；下载分支刚落盘的
  # compose 也由这一处覆盖，不再单独调用。
  ensure_compose_trusted_proxy_hops docker-compose.yml || true
  # B3-NEW-01：与跳数行同口径——迁移也须保证后端 dns 行存在
  # （旧版 compose 缺行即补标准行，已有则原样不动）。
  ensure_compose_backend_dns docker-compose.yml || true

  # 资源名：身份写在 .env 里（五身份键），名字一律从身份键推导。
  # R3-F7-01：健康等待函数（wait_for_postgres_healthy /
  # wait_for_backend_healthy）从全局 PANEL_*_CONTAINER 取名，而迁移
  # 路径不经 resolve_panel_deployment 填充全局——旧实现只把后端/
  # 前端名读进 local、PG 名从未自 .env 读过，两等待恒落缺省名，
  # 与部署实际身份不一致的命名部署在 PG 健康等待处超时回滚、后
  # 端等待同理误判。现与 resolve 同口径收口：三名一律按「显式全
  # 局 → 部署 .env → 同代缺省」补齐到全局，local 与两等待函数自
  # 此同源。同代缺省：后端缺键时按在册容器判代（旧缺省名在册取
  # 旧代、无在册取现行缺省），PG/前端随后端同代（panel_sibling_
  # default）——无键存量（旧装）的实际名只能是旧缺省，升级改名
  # 后的部署身份键齐全、直读 .env，两头都不误判。
  PANEL_BACKEND_CONTAINER="${PANEL_BACKEND_CONTAINER:-$(get_env_var PANEL_BACKEND_CONTAINER || true)}"
  if [[ -z "$PANEL_BACKEND_CONTAINER" ]]; then
    if docker ps -a --format '{{.Names}}' 2>/dev/null | grep -Fxq "$LEGACY_PANEL_BACKEND_CONTAINER"; then
      PANEL_BACKEND_CONTAINER="$LEGACY_PANEL_BACKEND_CONTAINER"
    else
      PANEL_BACKEND_CONTAINER="$DEFAULT_PANEL_BACKEND_CONTAINER"
    fi
  fi
  PANEL_FRONTEND_CONTAINER="${PANEL_FRONTEND_CONTAINER:-$(get_env_var PANEL_FRONTEND_CONTAINER || true)}"
  PANEL_FRONTEND_CONTAINER="${PANEL_FRONTEND_CONTAINER:-$(panel_sibling_default "$LEGACY_PANEL_FRONTEND_CONTAINER" "$NEW_PANEL_FRONTEND_CONTAINER")}"
  PANEL_POSTGRES_CONTAINER="${PANEL_POSTGRES_CONTAINER:-$(get_env_var PANEL_POSTGRES_CONTAINER || true)}"
  PANEL_POSTGRES_CONTAINER="${PANEL_POSTGRES_CONTAINER:-$(panel_sibling_default "$LEGACY_PANEL_POSTGRES_CONTAINER" "$DEFAULT_PANEL_POSTGRES_CONTAINER")}"
  local backend_container="$PANEL_BACKEND_CONTAINER"
  local frontend_container="$PANEL_FRONTEND_CONTAINER"
  local sqlite_volume postgres_volume network_name
  sqlite_volume=$(panel_sqlite_volume_name)
  postgres_volume=$(panel_postgres_volume_name)
  network_name=$(panel_network_name)

  # E4 窄子形（事故专项审计路 1/路 3）：上方卷名解析只有「.env
  # 键 → 字面旧名」两级、不实读——键值与真实挂载漂移时（例如键
  # 里是上一代模板留下的缺省名、真库在自定义名卷里），下方备
  # 份/pgloader 会按错卷读数据：轻则响亮失败，重则同名错卷里恰
  # 有另一个 gost.db 时静默迁错库切 PG。与钉卷同口径收口：源后
  # 端容器在场时以其实读的 /app/data 挂载卷名为准；实读与解析
  # 值冲突时点名两名、按实读走。实读为空（bind 挂载/容器不在）
  # 时维持原解析，不另发明名字。
  if docker inspect "$backend_container" >/dev/null 2>&1; then
    local live_sqlite_volume=""
    live_sqlite_volume=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/app/data"}}{{.Name}}{{end}}{{end}}' "$backend_container" 2>/dev/null || true)
    if [[ -n "$live_sqlite_volume" && "$live_sqlite_volume" != "$sqlite_volume" ]]; then
      echo "⚠️ 迁移源卷名冲突：配置解析为 $sqlite_volume，但在跑后端 $backend_container 实际挂载的数据卷是 $live_sqlite_volume；按实读卷名迁移（数据以实读为准）"
      sqlite_volume="$live_sqlite_volume"
    fi
  fi

  current_db_type=$(get_current_db_type)
  if [[ "$current_db_type" == "postgres" ]]; then
    echo "ℹ️ 当前已使用 PostgreSQL，无需迁移"
    return 0
  fi

  # RA2-S-02：迁移的最终 up 与失败回滚 up 都以当前 compose＋.env
  # 解析卷名，而迁移全程此前不钉键——无键存量＋在册 compose 已
  # 是新模板（典型来源：1.9.8 面板内事故后的部署，compose 已换
  # 新模板而键从未落盘）时，回滚会把后端按模板缺省挂到
  # ovo-sqlite-data 空卷、面板如新装（真库未动、回执点名，人工
  # 可恢复，但回滚本身落空）。故在任何 down/up 与下方 .env 快照
  # 之前，先按 update 同口径钉一遍数据卷键（scope=live：只凭实
  # 证写值，快照逐字契约不被无实证的回退写入污染，见
  # panel_pin_missing_resource_keys 头注）；钉入值随快照走，最终
  # 与回滚 up 都按实读卷名解析。钉键失败（含事故态门）即中止，
  # 此时容器与 compose 未动、不走回滚。
  if ! panel_pin_missing_resource_keys "$backend_container" "$PANEL_POSTGRES_CONTAINER" "live"; then
    echo "❌ 迁移前资源键钉值失败，迁移已中止（未改动现有部署与运行中的服务）"
    return 1
  fi
  sqlite_volume=$(panel_sqlite_volume_name)
  postgres_volume=$(panel_postgres_volume_name)
  network_name=$(panel_network_name)

  # RR4-F7-03/F7-04 共同前置：登记本次运行开始前已存在的 PG 容器
  # 与 PG 卷（卷候选名＝解析名＋旧模板字面名 postgres_data＋现行
  # 模板缺省名 ovo-postgres-data）。F7-03 据此判「半迁移存量」；
  # F7-04 回滚据此区分本次新建与存量既有、只清本次新建者。
  local migrate_pg_volumes_before=""
  local migrate_pg_candidate
  for migrate_pg_candidate in "$postgres_volume" postgres_data ovo-postgres-data; do
    case " $migrate_pg_volumes_before " in
      *" $migrate_pg_candidate "*) continue ;;
    esac
    if docker volume inspect "$migrate_pg_candidate" >/dev/null 2>&1; then
      migrate_pg_volumes_before="$migrate_pg_volumes_before $migrate_pg_candidate"
    fi
  done
  local migrate_pg_container_before=""
  if docker inspect "$PANEL_POSTGRES_CONTAINER" >/dev/null 2>&1; then
    migrate_pg_container_before=1
  fi
  local migrate_pg_up_attempted=""

  postgres_db=$(get_env_var "POSTGRES_DB")
  postgres_user=$(get_env_var "POSTGRES_USER")
  postgres_password=$(get_env_var "POSTGRES_PASSWORD")

  # RR4-F7-03：POSTGRES_DB/USER 缺键时的回退按 PG 卷是否已存在分
  # 流——卷已存在＝半迁移存量（卷内库/用户已按旧名 flux_panel 初
  # 始化、PG 名一经初始化终身固化），回退旧名才能对上既有卷；
  # 卷不存在＝全新迁移，按「新装全量 ovo 化」新生 ovo_panel、
  # 不再把新库直接生为旧名。两键齐全时逐字不动。
  if [[ -z "$postgres_db" || -z "$postgres_user" ]]; then
    if [[ -n "$migrate_pg_volumes_before" ]]; then
      postgres_db=${postgres_db:-flux_panel}
      postgres_user=${postgres_user:-flux_panel}
    else
      postgres_db=${postgres_db:-ovo_panel}
      postgres_user=${postgres_user:-ovo_panel}
    fi
  fi
  postgres_password=${postgres_password:-$(generate_random)}

  # A11-132-04: 口令前置校验。后端对空/默认口令拒绝启动（1.2.0 起），
  # 旧实现把默认口令原样保留并一路写进 .env，pgloader 成功后面板却
  # 起不来且配置已切到 PG（见下方的失败回滚）。这里在停服务之前处理：
  # 口令为空或仍是已知默认值/弱口令时，当场生成随机口令并写回 .env。
  # 默认口令哨兵现行字面量为 ovo_panel_change_me（compose 模板默
  # 认值）；旧字面量 flux_panel_change_me 是 legacy 哨兵、继续命中
  # ——存量 .env 可能仍带旧值，其强制重生成保护不能随改名丢失。
  if [[ -z "$postgres_password" || "$postgres_password" == "ovo_panel_change_me" || "$postgres_password" == "flux_panel_change_me" || "$postgres_password" == "postgres" ]]; then
    postgres_password=$(generate_random)
    echo "⚠️ POSTGRES_PASSWORD 为空或仍是默认值，1.2.0 起后端会拒绝启动；已生成随机口令并写入 .env，迁移后请勿改回默认值"
  fi

  # A11-132-04: 迁移前快照 .env，后续任一步失败时用它回滚配置，
  # 避免面板被留在「.env 已切 postgres 但服务未起来」的坏配置上。
  env_snapshot="$(pwd)/.env.pre-postgres-migration"
  if ! cp ".env" "$env_snapshot"; then
    echo "❌ 迁移前 .env 快照失败（无法写入 $env_snapshot），迁移终止（未改动现有部署与运行中的服务）"
    return 1
  fi

  # L2-02（R5-FD）：迁移失败统一回滚口——恢复 .env 为快照、尝试拉起
  # 迁移前服务、删除快照（恢复后快照与 .env 逐字相同，留着只是一份
  # 含密钥的陈旧副本；旧实现仅成功路径删它，三条失败返回全都长留）。
  # 旧实现只有最末端健康检查失败一条路接了回滚，down/up 裸命令在
  # set -e 下先于任何回滚退出：down 失败时服务已 stop、快照未恢复；
  # up 失败时 .env 已切 PG、服务半停，正是快照机制要防的坏状态却
  # 走不到回滚。以下每个失败点一律经此口回滚。
  # 快照恢复失败必须点名且保住快照（唯一回滚源）：旧实现裸 cp
  # 后无条件删快照，cp 失败时 .env 仍是已切 PG 的坏配置、快照却
  # 已删除，回执还称已回滚。
  migrate_restore_snapshot() {
    if cp "$env_snapshot" ".env"; then
      rm -f "$env_snapshot"
    else
      echo "❌ 回滚恢复 .env 失败：迁移前快照已保留在 $env_snapshot ，请人工执行 cp \"$env_snapshot\" .env 后重启后端/前端服务"
    fi
    $DOCKER_CMD up -d backend frontend || true
    # RR4-F7-04：本次迁移已尝试拉起过 PG 时，把本次新建的 PG 容器
    # 与 PG 卷一并清掉——不清则本次生成的随机口令已固化进新建卷、
    # .env 却随回滚恢复为哨兵值，重试时 PG 对已初始化卷忽略
    # POSTGRES_PASSWORD 环境变量、新口令连库必吃 28P01，只能手工
    # 删卷。运行前已存在的容器/卷一律不动（半迁移存量的既有数据
    # 与其重试口径不变），本次新建的容器先删、再删卷。
    if [[ -n "$migrate_pg_up_attempted" ]]; then
      if [[ -z "$migrate_pg_container_before" ]] && docker inspect "$PANEL_POSTGRES_CONTAINER" >/dev/null 2>&1; then
        docker stop -t 10 "$PANEL_POSTGRES_CONTAINER" >/dev/null 2>&1 || true
        docker rm "$PANEL_POSTGRES_CONTAINER" >/dev/null 2>&1 || true
        echo "🧹 已清理本次迁移新建的 PostgreSQL 容器 $PANEL_POSTGRES_CONTAINER"
      fi
      local cleanup_candidate
      for cleanup_candidate in "$postgres_volume" postgres_data ovo-postgres-data; do
        case " $migrate_pg_volumes_before " in
          *" $cleanup_candidate "*) continue ;;
        esac
        if docker volume inspect "$cleanup_candidate" >/dev/null 2>&1; then
          if docker volume rm "$cleanup_candidate" >/dev/null 2>&1; then
            echo "🧹 已清理本次迁移新建的 PostgreSQL 数据卷 $cleanup_candidate"
          else
            echo "⚠️ 本次迁移新建的 PostgreSQL 数据卷 $cleanup_candidate 清理未成，重试迁移前请先执行：docker volume rm $cleanup_candidate" >&2
          fi
        fi
      done
    fi
    # R18-A2-13：预处理在实况数据卷内建的 gost-migrate.db（全库
    # 副本）只在成功路径清理；失败回滚经本函数时不删，残留会撑
    # 大后续备份（下次 backup_sqlite_for_update 整目录拷走）。
    # 与成功路径同命令、同样 || true 兜底（卷/镜像异常不推翻
    # 回滚本身）。
    docker run --rm -v "$sqlite_volume":/sqlite "$OVO_MIGRATE_ALPINE_IMAGE" rm -f /sqlite/gost-migrate.db 2>/dev/null || true
  }

  # PG 三键是切换凭据面：任一写入失败即以快照回写 .env 后中止
  # （此刻服务尚未停动，恢复只是文件回写并删快照），不得带着半
  # 写入的凭据继续停服迁移。
  if ! upsert_env_var ".env" "POSTGRES_DB" "$postgres_db" \
    || ! upsert_env_var ".env" "POSTGRES_USER" "$postgres_user" \
    || ! upsert_env_var ".env" "POSTGRES_PASSWORD" "$postgres_password"; then
    echo "❌ 写入 PostgreSQL 凭据（POSTGRES_DB/USER/PASSWORD）到 .env 失败，迁移终止（未停动任何服务）"
    if cp "$env_snapshot" ".env"; then
      rm -f "$env_snapshot"
      echo "↩️ 已恢复迁移前的 .env"
    else
      echo "⚠️ 恢复迁移前 .env 失败，快照保留在 $env_snapshot ，请人工执行 cp \"$env_snapshot\" .env"
    fi
    return 1
  fi

  echo "🛑 停止当前服务..."
  docker stop -t 30 "$backend_container" 2>/dev/null || true
  docker stop -t 10 "$frontend_container" 2>/dev/null || true
  echo "⏳ 等待数据同步..."
  sleep 5
  if ! $DOCKER_CMD down; then
    echo "❌ 停止现有服务失败（docker compose down），迁移终止，正在恢复迁移前状态..."
    migrate_restore_snapshot
    return 1
  fi

  echo "💾 备份 SQLite 数据到当前目录..."
  # R18-A2-03：备份副本落盘即 0600——旧实现只 cp，备份按源模式
  # 0644 落在部署目录，本机任一非特权用户可读全库。chmod 与 cp
  # 在同一条 sh -c 内：任一步失败备份步整体失败、走既有回滚口，
  # 不留 0644 的副本。
  if ! docker run --rm -v "$sqlite_volume":/data -v "$(pwd)":/backup "$OVO_MIGRATE_ALPINE_IMAGE" sh -c "cp /data/gost.db /backup/gost.db.bak && chmod 600 /backup/gost.db.bak"; then
    echo "❌ SQLite 备份失败，迁移终止，正在恢复迁移前状态..."
    migrate_restore_snapshot
    return 1
  fi

  # NETLABEL-211：下方 up -d postgres 同样过 Compose 网络标签核
  # 对，存量网络标签与模板键名不符时在此先对账（服务已 down、网
  # 络无本部署容器接入，正是删网重建的窗口）；对账失败走统一回
  # 滚口。
  if ! panel_reconcile_network_label; then
    echo "❌ 存量网络标签对账失败，迁移终止，正在恢复迁移前状态..."
    migrate_restore_snapshot
    return 1
  fi

  echo "🚀 启动 PostgreSQL..."
  # RR4-F7-04：自此 PG 容器/卷可能由本次运行新建，回滚清理登记。
  migrate_pg_up_attempted=1
  if ! $DOCKER_CMD up -d postgres; then
    echo "❌ PostgreSQL 容器启动失败，迁移终止，正在恢复迁移前状态..."
    migrate_restore_snapshot
    return 1
  fi
  if ! wait_for_postgres_healthy; then
    echo "🛑 PostgreSQL 未就绪，迁移终止，正在恢复迁移前状态..."
    migrate_restore_snapshot
    return 1
  fi

  # R4-P1 变通：1.3.2 及更早版本的 SQLite 库里，peer_share_resource 的
  # release_legacy_family 列是 numeric + DEFAULT false；pgloader 把
  # 默认值翻成 'false' 文本，PG 拒绝建表，迁移在建表阶段整体 FATAL。
  # 先复制一份库、把该列的模式默认值改成 0 再迁移（与模型侧修复互为
  # 双保险；模型已修复的版本里该文本不存在，替换不命中、照常迁移）。
  #
  # RR-LIVE-01：user 表的函数唯一索引 idx_user_username_fold_unique
  # （B02-003 大小写判重兜底，表达式 (LOWER("user"))）会毒死 pgloader：
  # 表达式列在 SQLite 的 PRAGMA index_info 里 name 为 NULL，pgloader
  # 解析目录时得 NIL 即 KABOOM（TYPE-ERROR: NIL is not of type
  # PGLOADER.CATALOG:COLUMN），全量迁移在拷表阶段整体崩溃。故副本上
  # 再删该索引——但只删索引不够：其余索引靠 pgloader 自行重建，函数
  # 索引被删后 PG 侧无人重建、DB 层判重兜底静默缺失。建索引的后端
  # 迁移 migrateV5UsernameCasefoldUnique（go-backend/internal/store/
  # repo/migration_k10_v5.go）先查 schema_migration 的版本记录、命中
  # 即短路跳过，而 pgloader 会把该表数据一并搬走、记录必命中。故副
  # 本上连带删除版本记录 k10_v5_username_casefold_unique，PG 首启时
  # 后端重跑 v5 迁移补建索引并补记版本（v5 全函数已核幂等：除建表
  # 兜底、建索引与补记版本外无数据副作用，预检与存在性检查皆只
  # 读）。下方字面量与后端常量 migrationK10V5Version /
  # usernameFoldIndexName 逐字对应，由 scripts/check-doc-consistency.sh
  # 第 15 项对账门防漂移。两项删除只落重建后的副本，源库不动；删后
  # 自检不通过即整段预处理失败、走下方回退原始库分支。
  pgloader_source="/sqlite/gost.db"
  echo "🧹 预处理 SQLite 副本（release_legacy_family 默认值兼容 + 删除毒死 pgloader 的函数索引）..."
  if docker run --rm -v "$sqlite_volume":/sqlite "$OVO_MIGRATE_ALPINE_IMAGE" sh -c '
    set -e
    apk add --no-cache sqlite >/dev/null 2>&1
    sqlite3 /sqlite/gost.db .dump > /tmp/dump.sql
    sed "/CREATE TABLE.*peer_share_resource/,/);/ s/DEFAULT false/DEFAULT 0/g" /tmp/dump.sql | sed "/CREATE TABLE.*peer_share_resource/,/);/ s/default false/default 0/g" > /tmp/dump-fixed.sql
    rm -f /sqlite/gost-migrate.db
    sqlite3 /sqlite/gost-migrate.db < /tmp/dump-fixed.sql
    case "$(sqlite3 /sqlite/gost-migrate.db ".schema peer_share_resource")" in
      *"DEFAULT false"*|*"default false"*) exit 4 ;;
    esac
    sqlite3 /sqlite/gost-migrate.db "DROP INDEX IF EXISTS idx_user_username_fold_unique;"
    case "$(sqlite3 /sqlite/gost-migrate.db ".schema schema_migration")" in
      "") : ;;
      *) sqlite3 /sqlite/gost-migrate.db "DELETE FROM schema_migration WHERE version='"'"'k10_v5_username_casefold_unique'"'"';" ;;
    esac
    case "$(sqlite3 /sqlite/gost-migrate.db ".schema user")" in
      *idx_user_username_fold_unique*) exit 5 ;;
    esac
    case "$(sqlite3 /sqlite/gost-migrate.db ".schema schema_migration")" in
      "") : ;;
      *) case "$(sqlite3 /sqlite/gost-migrate.db "SELECT version FROM schema_migration;")" in
           *k10_v5_username_casefold_unique*) exit 6 ;;
         esac ;;
    esac
  '; then
    pgloader_source="/sqlite/gost-migrate.db"
    echo "✅ 迁移副本已生成：$pgloader_source"
  else
    echo "⚠️ 副本预处理未完成（例如容器内无法安装 sqlite），改用原始库迁移；若 pgloader 报 numeric \"false\" 错误或因 user 表函数索引 KABOOM（TYPE-ERROR: NIL is not of type PGLOADER.CATALOG:COLUMN），请按图文手册「迁移被 release_legacy_family 堵住」一节手动处理"
  fi

  # INV-9（事故专项审计路 3，P-3）：迁移成败的判据此前只有
  # pgloader 退出码——退出 0 也可能只搬走一部分表，残缺库切换
  # 后同样健康、还会对缺失的 id=1 静默播种默认管理员，与挂错
  # 卷事故无从区分。本对账在切换 .env 之前执行：表集以 pgloader
  # 实际搬运的对象为准，即它读入的那份 SQLite 文件（预处理副
  # 本或原库）中的全部用户表，逐表比源/目标行数；任一表不一
  # 致（含目标缺表）即点名差异表与两侧计数、由调用方经快照回
  # 滚判失败。源计数通道整体不可用时返回 2 分开处置：响亮告
  # 警未经核对、按既有口径继续——与副本预处理的降级哲学一致
  # （工具缺席是环境事实，已数出的不一致是数据事实，后者绝不
  # 放行）。
  # 双通道（RA2-S-05）：通道一（容器内 apk 装 sqlite 后以
  # sqlite3 计数）依赖 Alpine CDN，在出网受限、仅配了镜像加速
  # 的真实部署上可达失败——镜像走 registry 面拉得到、apk 装
  # 不上是现实组合，单通道时 INV-9 的门恰在最需要它的环境里
  # 变软。故加通道二（migrate_reconcile_row_counts_via_scratch）：
  # 借迁移本身已拉取的 dimitri/pgloader 镜像（内含独立的
  # SQLite 读取栈，全程只走镜像仓库面、不碰任何包 CDN）把同
  # 一份源文件重装进一次性复核库，再以 psql 逐表比复核库/目
  # 标行数。两案取舍：①「从预处理 .dump 工件计数」被否——工
  # 件产自通道一同一依赖链（alpine＋apk 的预处理容器），通道
  # 一死时工件根本不存在，且 dump 文本计数还押在 shell 的
  # dump 格式稳定性上；②「宿主机 sqlite3」被否——宿主二进制
  # 不保证存在，通道二的前提必须是迁移自身前提的子集（镜像
  # 已拉、PG 已起），pgloader 复核恰好满足。仅双通道皆不可用
  # 才返回 2。计数锚点两通道同为 pgloader 实际消费的文件（预
  # 处理副本或原库）：副本删 k10_v5 记录一行是刻意差异，锚原
  # 库必假阳性回滚；原库↔副本的保真仍由 sqlite3 .dump 的确定
  # 性承载（RA2-S-04 残余登记：两通道读的都是消费文件，dump/
  # 重建步本身的静默少行不在本门可见域内）。
  migrate_reconcile_row_counts() {
    # 载荷经变量传递而非行内字面量：脚本套件以「行尾
    # OVO_MIGRATE_ALPINE_IMAGE" sh -c '」为锚提取预处理载荷，全文
    # 件该形态只许预处理一处，本处若同形会污染提取（RR-LIVE-01
    # 用例口径）。
    local reconcile_payload='
      apk add --no-cache sqlite >/dev/null 2>&1 || exit 9
      db="$1"
      for t in $(sqlite3 "$db" "SELECT name FROM sqlite_master WHERE type='"'"'table'"'"' AND name NOT LIKE '"'"'sqlite_%'"'"' ORDER BY name;"); do
        c=$(sqlite3 "$db" "SELECT COUNT(*) FROM \"$t\";") || exit 8
        printf "%s|%s\n" "$t" "$c"
      done
    '
    local src_counts=""
    src_counts=$(docker run --rm -v "$sqlite_volume":/sqlite "$OVO_MIGRATE_ALPINE_IMAGE" sh -c "$reconcile_payload" ovo-migrate-reconcile "$pgloader_source" 2>/dev/null) || src_counts=""
    if [[ -z "$src_counts" ]]; then
      migrate_reconcile_row_counts_via_scratch
      return $?
    fi
    local mismatches="" reconcile_table reconcile_src_n reconcile_pg_n reconcile_tables=0
    while IFS='|' read -r reconcile_table reconcile_src_n; do
      [[ -n "$reconcile_table" ]] || continue
      reconcile_tables=$((reconcile_tables + 1))
      reconcile_pg_n=$(docker exec "$PANEL_POSTGRES_CONTAINER" psql -U "$postgres_user" -d "$postgres_db" -At -v ON_ERROR_STOP=1 -c "SELECT COUNT(*) FROM \"$reconcile_table\";" 2>/dev/null | tr -d '[:space:]' || true)
      if [[ -z "$reconcile_pg_n" ]]; then
        mismatches="${mismatches}  - 表 ${reconcile_table}：源 ${reconcile_src_n} 行，目标缺失或不可数"$'\n'
      elif [[ "$reconcile_pg_n" != "$reconcile_src_n" ]]; then
        mismatches="${mismatches}  - 表 ${reconcile_table}：源 ${reconcile_src_n} 行，目标 ${reconcile_pg_n} 行"$'\n'
      fi
    done <<< "$src_counts"
    if [[ -n "$mismatches" ]]; then
      echo "❌ 迁移数据对账不一致（pgloader 已退出 0，但下列数据表行数对不上，切换将留下残缺库）："
      printf '%s' "$mismatches"
      return 1
    fi
    echo "✅ 迁移数据对账通过：${reconcile_tables} 张表源/目标行数一致"
    return 0
  }

  # 对账通道二（RA2-S-05）：pgloader 复核库复算——把
  # $pgloader_source 以迁移同法重装进一次性数据库
  # ovo_reconcile_scratch，逐表（复核库∪目标库表集并集）比行
  # 数。返回口径与通道一同构：0 一致／1 已数出不一致（点名差
  # 异表与两侧计数）／2 通道本身不可用（建库/重装/枚举任一步
  # 失败，或复核库侧逐表计数失败）。目标侧逐表计数失败按通道
  # 一同口径记不一致（fail-closed 在目标侧不变）。复核库在所
  # 有出口都尽力删除，删不掉时点名人工清理法。
  migrate_reconcile_row_counts_via_scratch() {
    local scratch_db="ovo_reconcile_scratch"
    local scratch_load_file="" scratch_rc=0
    echo "ℹ️ 对账通道一（容器内 sqlite 计数）不可用，改走通道二（pgloader 复核库复算）..."
    reconcile_scratch_drop() {
      docker exec "$PANEL_POSTGRES_CONTAINER" psql -U "$postgres_user" -d "$postgres_db" -At -v ON_ERROR_STOP=1 -c "DROP DATABASE IF EXISTS $scratch_db;" >/dev/null 2>&1
    }
    if ! reconcile_scratch_drop; then
      return 2
    fi
    if ! docker exec "$PANEL_POSTGRES_CONTAINER" psql -U "$postgres_user" -d "$postgres_db" -At -v ON_ERROR_STOP=1 -c "CREATE DATABASE $scratch_db;" >/dev/null 2>&1; then
      return 2
    fi
    scratch_load_file=$(mktemp) || { reconcile_scratch_drop || true; return 2; }
    chmod 600 "$scratch_load_file"
    # 连接串只落 0600 命令文件（与主迁移 R4B11-006 同口径）；
    # INTO 行尾分号同为 pgloader 语句终止符，不可省（F-R4-01）。
    cat > "$scratch_load_file" <<EOF
LOAD DATABASE
     FROM sqlite://${pgloader_source}
     INTO postgresql://${postgres_user}:${postgres_password}@postgres:5432/${scratch_db};
EOF
    docker run --rm --network "$network_name" -v "$sqlite_volume":/sqlite -v "$scratch_load_file":/tmp/ovo-reconcile.load:ro "$OVO_MIGRATE_PGLOADER_IMAGE" pgloader /tmp/ovo-reconcile.load >/dev/null 2>&1 || scratch_rc=$?
    rm -f "$scratch_load_file"
    if [[ $scratch_rc -ne 0 ]]; then
      reconcile_scratch_drop || true
      return 2
    fi
    local scratch_tables="" target_tables="" all_tables=""
    scratch_tables=$(docker exec "$PANEL_POSTGRES_CONTAINER" psql -U "$postgres_user" -d "$scratch_db" -At -v ON_ERROR_STOP=1 -c "SELECT tablename FROM pg_tables WHERE schemaname = 'public' ORDER BY tablename;" 2>/dev/null) || scratch_tables=""
    if [[ -z "$scratch_tables" ]]; then
      reconcile_scratch_drop || true
      return 2
    fi
    target_tables=$(docker exec "$PANEL_POSTGRES_CONTAINER" psql -U "$postgres_user" -d "$postgres_db" -At -v ON_ERROR_STOP=1 -c "SELECT tablename FROM pg_tables WHERE schemaname = 'public' ORDER BY tablename;" 2>/dev/null) || target_tables=""
    all_tables=$(printf '%s\n%s\n' "$scratch_tables" "$target_tables" | sort -u)
    local mismatches="" scratch_table scratch_n target_n scratch_tables_count=0
    while IFS= read -r scratch_table; do
      [[ -n "$scratch_table" ]] || continue
      scratch_tables_count=$((scratch_tables_count + 1))
      scratch_n=$(docker exec "$PANEL_POSTGRES_CONTAINER" psql -U "$postgres_user" -d "$scratch_db" -At -v ON_ERROR_STOP=1 -c "SELECT COUNT(*) FROM \"$scratch_table\";" 2>/dev/null | tr -d '[:space:]' || true)
      if [[ -z "$scratch_n" ]]; then
        reconcile_scratch_drop || true
        return 2
      fi
      target_n=$(docker exec "$PANEL_POSTGRES_CONTAINER" psql -U "$postgres_user" -d "$postgres_db" -At -v ON_ERROR_STOP=1 -c "SELECT COUNT(*) FROM \"$scratch_table\";" 2>/dev/null | tr -d '[:space:]' || true)
      if [[ -z "$target_n" ]]; then
        mismatches="${mismatches}  - 表 ${scratch_table}：复核库 ${scratch_n} 行，目标缺失或不可数"$'\n'
      elif [[ "$target_n" != "$scratch_n" ]]; then
        mismatches="${mismatches}  - 表 ${scratch_table}：复核库 ${scratch_n} 行，目标 ${target_n} 行"$'\n'
      fi
    done <<< "$all_tables"
    if ! reconcile_scratch_drop; then
      echo "⚠️ 复核库 $scratch_db 清理未成，可人工执行 DROP DATABASE $scratch_db 清理（不影响迁移结果）" >&2
    fi
    if [[ -n "$mismatches" ]]; then
      echo "❌ 迁移数据对账不一致（通道二：pgloader 复核库与目标库行数对不上，切换将留下残缺库）："
      printf '%s' "$mismatches"
      return 1
    fi
    echo "✅ 迁移数据对账通过（通道二：pgloader 复核库复算）：${scratch_tables_count} 张表复核库/目标行数一致"
    return 0
  }

  echo "🔄 执行 pgloader 迁移..."
  # R4B11-006: 目标连接串含 PG 口令，旧实现直接拼进 docker run 的进程
  # 参数，迁移持续的数分钟内可被本机 ps / docker inspect 读到明文。
  # 改走 pgloader 命令文件：连接串只落一张 0600 临时文件、只读挂载进
  # 容器，docker run 参数里只剩文件路径；无论成败用后立即删除。
  local pgloader_load_file pgloader_rc=0
  pgloader_load_file=$(mktemp)
  chmod 600 "$pgloader_load_file"
  # F-R4-01: INTO 行尾的分号是 pgloader 命令文件的语句终止符，不可省——
  # 缺失时现行 dimitri/pgloader:v3.6.7（原 latest≈3.6.7~devel，R18-A2-02
  # 已钉选 OVO_MIGRATE_PGLOADER_IMAGE）解析直接 KABOOM
  # （ESRAP-PARSE-ERROR），整个迁移不可用（真机三变体判别实验已证）。
  cat > "$pgloader_load_file" <<EOF
LOAD DATABASE
     FROM sqlite://${pgloader_source}
     INTO postgresql://${postgres_user}:${postgres_password}@postgres:5432/${postgres_db};
EOF
  docker run --rm --network "$network_name" -v "$sqlite_volume":/sqlite -v "$pgloader_load_file":/tmp/ovo-migrate.load:ro "$OVO_MIGRATE_PGLOADER_IMAGE" pgloader /tmp/ovo-migrate.load || pgloader_rc=$?
  rm -f "$pgloader_load_file"
  if [[ $pgloader_rc -ne 0 ]]; then
    echo "❌ pgloader 迁移失败（如报 28P01，可执行 docker volume rm $postgres_volume 后重试）"
    echo "↩️ 正在恢复迁移前的 .env 与 SQLite 服务..."
    migrate_restore_snapshot
    return 1
  fi

  # INV-9 对账门：切换 .env 之前核对行数（函数定义与口径见上方
  # pgloader 执行前的 migrate_reconcile_row_counts 头注）。
  local reconcile_rc=0
  migrate_reconcile_row_counts || reconcile_rc=$?
  if [[ $reconcile_rc -eq 1 ]]; then
    echo "↩️ 数据对账未过，正在恢复迁移前的 .env 与 SQLite 服务（源库未动，排查后可重试）..."
    migrate_restore_snapshot
    return 1
  fi
  if [[ $reconcile_rc -eq 2 ]]; then
    echo "⚠️ 迁移数据对账未能执行（源库计数双通道均不可用：通道一容器内 sqlite 计数、通道二 pgloader 复核库复算），本次迁移未经行数核对即切换；如需严格校验，请确认容器环境可安装 sqlite 或 pgloader 镜像可用后重试迁移"
  fi

  database_url="postgresql://${postgres_user}:${postgres_password}@postgres:5432/${postgres_db}?sslmode=disable"
  if ! upsert_env_var ".env" "DB_TYPE" "postgres" \
    || ! upsert_env_var ".env" "DATABASE_URL" "$database_url"; then
    echo "❌ 切换 .env 到 PostgreSQL（DB_TYPE/DATABASE_URL）失败，正在回滚 .env 并恢复迁移前的服务..."
    migrate_restore_snapshot
    return 1
  fi

  echo "🚀 启动迁移后的服务..."
  # L2-02（R5-FD）：此 up 旧实现是裸调用——非 0 时 set -e 在下方健康
  # 检查（及其回滚块）之前就退出，.env 已切 PG、服务半停。显式守卫
  # 后与健康检查失败共用同一回滚形态。
  if ! $DOCKER_CMD up -d postgres backend frontend; then
    echo "🛑 迁移后服务启动命令失败，正在回滚 .env 并恢复迁移前的服务..."
    migrate_restore_snapshot
    if wait_for_panel_healthy; then
      echo "✅ 已回滚：面板恢复为迁移前的 SQLite 部署（数据未动）。请排查 PostgreSQL 侧问题后重试迁移"
    else
      echo "❌ 回滚后服务仍未恢复，请人工检查：.env 已恢复为迁移前快照的内容（快照已删除），SQLite 数据在 $sqlite_volume 卷中未动"
    fi
    return 1
  fi

  echo "⏳ 等待服务启动..."
  if ! wait_for_panel_healthy; then
    # A11-132-04: 启动失败自动回滚 .env 到迁移前快照并恢复 SQLite 服务，
    # 不把面板留在「配置已切 PG、服务起不来」的坏状态。
    # L2-02（R5-FD）：回滚后删除快照，不留含密钥的陈旧副本。
    echo "🛑 迁移后服务启动失败，正在回滚 .env 并恢复迁移前的服务..."
    # L2-02＋RR4-F7-04：与统一回滚口同形态（恢复 .env、拉起迁移前
    # 服务、删快照、本次新建 PG 容器/卷清理），不再内联复制三步。
    migrate_restore_snapshot
    if wait_for_panel_healthy; then
      echo "✅ 已回滚：面板恢复为迁移前的 SQLite 部署（数据未动）。请排查 PostgreSQL 侧问题后重试迁移"
    else
      echo "❌ 回滚后服务仍未恢复，请人工检查：.env 已恢复为迁移前快照的内容（快照已删除），SQLite 数据在 $sqlite_volume 卷中未动"
    fi
    return 1
  fi

  rm -f "$env_snapshot"
  docker run --rm -v "$sqlite_volume":/sqlite "$OVO_MIGRATE_ALPINE_IMAGE" rm -f /sqlite/gost-migrate.db 2>/dev/null || true
  echo "✅ SQLite -> PostgreSQL 迁移完成"
  echo "ℹ️ 迁移遗留物（脚本不自动删除，确认 PostgreSQL 运行无误后可人工清理）："
  echo "   - $(pwd)/gost.db.bak：迁移前 SQLite 数据库的备份副本（含全量数据，权限 0600，请注意保管）"
  echo "   - SQLite 数据卷 $sqlite_volume：原库所在卷，原样保留未删；确认不再回迁 SQLite 后可执行 docker volume rm $sqlite_volume 回收空间"
}



# 卸载功能
uninstall_panel() {
  echo "🗑️ 开始卸载面板..."
  if ! check_docker noinstall; then
    # 没有 Docker 就不可能有容器化的面板部署：只清理本地残留配置文件，
    # 不为卸载反向安装 Docker，也不下载 compose 对空项目执行 down。
    # 但删除必须限定在已判定归属的部署文件上（AI-09）：旧实现在当前
    # 目录无条件 rm 两文件——他人部署残留在当前目录的配置文件会被无
    # 声删掉，与卸载其余路径的守卫口径不一致。现口径：先列清单；
    # 明确属于他人的一律不删；归属已证（Compose 的 image 行引用本
    # 面板镜像或 .env 专属名声明）才直接删；归属未证须显式确认，
    # 无输入（非交互）时不删。
    # A2-08：实例 id 硬守卫（cwd .env 形态）——非法 id 不删任何文件。
    panel_assert_instance_id_valid . || return 1
    echo "未检测到 Docker，本机没有容器化的面板部署，无需卸载。"
    # A2-06：清理集与 Docker 分支对齐（L2-14 已在该分支闭合、
    # 本分支漏补）——旧实现只认/只删 docker-compose.yml 与 .env
    # 两文件，backups/（含完整 DB 备份与 .env 密钥副本）、.env
    # 历史备份、强制重装的 compose 备份、PG 迁移快照、SQLite
    # 备份与更新临时文件全部残留，且仅剩这些残留时还谎称「无
    # 需清理」。现按同一集合先建清单逐项点名，再走下方归属门
    # （AI-09 口径不变），确认后整集删除、回执复述已删清单。
    # R2-SCR-F04：同一集合含面板内升级工件五件（.env.upgrade.bak
    # 等，见 Docker 分支同名注释），两分支逐字同集才算对齐。
    local -a nodocker_residuals=()
    local nodocker_item nodocker_match
    for nodocker_item in docker-compose.yml .env .env.pre-postgres-migration gost.db.bak .env.upgrade.bak docker-compose.yml.upgrade.bak upgrade.log .ovo_upgrade_status.json .ovo_upgrade_heartbeat; do
      if [[ -e "$nodocker_item" ]]; then
        nodocker_residuals+=("$nodocker_item")
      fi
    done
    if [[ -d backups ]]; then
      nodocker_residuals+=("backups/")
    fi
    shopt -s nullglob
    for nodocker_match in .env.bak.* docker-compose.yml.bak.* .docker-compose.yml.update.* .docker-compose.yml.install.*; do
      nodocker_residuals+=("$nodocker_match")
    done
    shopt -u nullglob
    if (( ${#nodocker_residuals[@]} == 0 )); then
      echo "当前目录没有残留的部署配置文件，无需清理。"
      return 0
    fi
    echo "当前目录残留部署配置文件："
    for nodocker_item in "${nodocker_residuals[@]}"; do
      echo "  - $nodocker_item"
    done
    # A-1/A-39-03：本次卸载还将删除本次安装所建的 swap（归属已确认
    # 时），先行点名——下方确认即覆盖该项（无 Docker 分支的两次
    # 确认都在此之后）。
    if managed_swap_owned_present "$OVO_PANEL_SWAP_SIDECAR"; then
      echo "ℹ️ 本次卸载还将删除本次面板安装所建的 swap（$OVO_SWAP_FILE）"
    fi
    if is_foreign_panel_deploy_dir .; then
      echo "❌ 上述文件明确属于另一套面板的部署（Compose 的 image 行未引用本面板镜像，或 .env 声明的后端名不属于本面板），本脚本不删除他人文件，未做任何修改。"
      return 1
    fi
    if ! panel_deploy_dir_is_ours "." ""; then
      local nodocker_confirm=""
      echo "⚠️ 上述文件可能含完整数据库备份与 .env 密钥副本（如 backups/ 与各 .bak 文件），删除后不可恢复。"
      read -p "无法确认上述文件属于本面板，仍要删除吗？(y/N): " nodocker_confirm || nodocker_confirm=""
      if [[ "$nodocker_confirm" != "y" && "$nodocker_confirm" != "Y" ]]; then
        echo "❌ 未确认，保留上述文件，未做任何修改"
        # 用户取消（C4-F04）：置标志，main 见标志不自删、退出 0；
        # 返回码维持 0 的干净 no-op 口径（AI-09）。
        PANEL_OP_CANCELLED="1"
        return 0
      fi
    else
      # 与 Docker 分支同口径：归属已证也须先 y/N 确认——残留集含
      # backups/（完整 DB 备份与 .env 密钥副本）等不可恢复内容，
      # 旧实现此分支零确认直删，Docker 临时不可用时误选菜单 3 即
      # 永久删光全部更新备份。
      local nodocker_confirm_ours=""
      # 警告走 echo 而非只挂 read -p：非 tty（管道/脚本/日志）下
      # -p 提示不显示，「不可恢复」警告必须在任何形态下可见。
      echo "⚠️ 即将删除上述全部残留文件：其中 backups/ 含完整数据库备份与 .env 密钥副本，删除后不可恢复。"
      read -p "确认删除上述全部残留文件吗？ (y/N): " nodocker_confirm_ours || nodocker_confirm_ours=""
      if [[ "$nodocker_confirm_ours" != "y" && "$nodocker_confirm_ours" != "Y" ]]; then
        echo "❌ 未确认，保留上述文件，未做任何修改"
        PANEL_OP_CANCELLED="1"
        return 0
      fi
    fi
    # R2-P2-05：Caddy 回收的归属判据（前端端口）须在删除 .env
    # 之前读出（.env 不在残留集时按缺省 6366 匹配）。
    local nodocker_caddy_port
    nodocker_caddy_port=$(panel_uninstall_frontend_port .env)
    echo "🧹 清理残留配置文件..."
    rm -rf "${nodocker_residuals[@]}"
    local nodocker_leftovers=""
    for nodocker_item in "${nodocker_residuals[@]}"; do
      if [[ -e "$nodocker_item" ]]; then
        nodocker_leftovers="$nodocker_leftovers $nodocker_item"
      fi
    done
    if [[ -n "$nodocker_leftovers" ]]; then
      echo "❌ 清理未完全完成，以下残留未能删除：$nodocker_leftovers（其余各项已删除），请人工处理"
      return 1
    fi
    # A-1/A-39-03：托管 Swap 清理（标记在 /etc，不在当前目录残留
    # 集内；残留文件已删完才动 swap）。清理失败或清理后仍有残留
    # 即报未完成，不印 ✅。
    MANAGED_SWAP_RETAINED=""
    MANAGED_SWAP_REMOVED=""
    if ! cleanup_managed_swap "$OVO_PANEL_SWAP_SIDECAR"; then
      echo "❌ 托管 Swap 清理未完成（见上 ⚠️ 行），请人工处理"
      return 1
    fi
    if [[ -z "$MANAGED_SWAP_RETAINED" ]]; then
      if [[ -e "$OVO_SWAP_FILE" ]] || [[ -e "${OVO_SWAP_FILE}.ovo-bak" ]] || managed_swap_fstab_line_present; then
        echo "❌ 托管 Swap 清理后仍有残留（$OVO_SWAP_FILE、其 fstab 托管行或陈旧备份），请人工处理"
        return 1
      fi
    fi
    echo "✅ 清理完成（已删除：${nodocker_residuals[*]}）"
    if [[ -n "$MANAGED_SWAP_RETAINED" ]]; then
      echo "ℹ️ 托管 Swap 已保留未删：$MANAGED_SWAP_RETAINED"
    fi
    # R2-P2-05：菜单 5/6 的 Caddy 站点块与 Docker 分支同口径回收。
    uninstall_caddy_panel_blocks "$nodocker_caddy_port"
    return 0
  fi

  # L2-14（R5-FD）：先定位部署目录再动手（与 update_panel 同口径）。
  # 旧实现全程以 cwd 为准、从不定位：cwd 无 compose 时反而下载一份
  # 新的、对空项目 down 并报「卸载完成」——真实部署毫发无损的假阴
  # 性。定位失败即终止，不做任何删除。
  if ! resolve_panel_deployment; then
    echo "❌ 未能定位面板部署目录，卸载终止（未删除任何内容）。请 cd 到部署目录后重试，或用 PANEL_DEPLOY_DIR=<目录> 指定"
    return 1
  fi
  # A2-08：实例 id 硬守卫（与 update 同律，位于部署目录 .env）。
  panel_assert_instance_id_valid || return 1
  if [[ ! -f "docker-compose.yml" ]]; then
    echo "❌ 部署目录 $PANEL_DEPLOY_DIR 缺少 docker-compose.yml，卸载终止（未删除任何内容）"
    return 1
  fi
  # 共存守卫（C2-01）：缺 .env 时 Compose 会回退到与同机其他面板相同
  # 的缺省容器/卷名，down --volumes 可能误删他人的数据卷。归属凭据
  # 不全一律终止，先于任何确认与删除。
  if [[ ! -f ".env" ]]; then
    echo "❌ 部署目录 $PANEL_DEPLOY_DIR 缺少 .env，无法确认要删除的容器和数据卷属于本面板，卸载终止（未删除任何内容）"
    echo "   缺少 .env 时 Compose 会回退到缺省资源名，可能误伤同机上另一套面板的数据卷；请先恢复该部署的 .env 后重试。"
    return 1
  fi

  echo "🎯 本次卸载目标：部署目录：$PANEL_DEPLOY_DIR，后端容器：${PANEL_BACKEND_CONTAINER:-未知}"
  # A-1/A-39-03：确认提示须写明将删除本次安装所建的 swap（归属已确认时）。
  local uninstall_swap_note=""
  if managed_swap_owned_present "$OVO_PANEL_SWAP_SIDECAR"; then
    uninstall_swap_note="，并删除本次安装所建的 swap（$OVO_SWAP_FILE）"
  fi
  read -p "确认卸载面板（部署目录：$PANEL_DEPLOY_DIR，后端容器：${PANEL_BACKEND_CONTAINER:-未知}）吗？此操作将停止并删除该部署的所有容器和数据${uninstall_swap_note} (y/N): " confirm
  if [[ "$confirm" != "y" && "$confirm" != "Y" ]]; then
    echo "❌ 取消卸载"
    # 用户取消（C4-F04）：置标志，main 见标志不自删、退出 0；
    # 返回码维持 0 的干净 no-op 口径（AI-09）。
    PANEL_OP_CANCELLED="1"
    return 0
  fi

  # R2-P2-05：Caddy 回收的归属判据（本部署前端端口）须在删除
  # .env 之前读出，卸载尾部按它摘除菜单 5/6 写入的站点块。
  local uninstall_caddy_port
  uninstall_caddy_port=$(panel_uninstall_frontend_port .env)

  echo "🛑 停止并删除容器、镜像、卷..."
  # L2-14（R5-FD）：down 失败不得被 set -e 无声吞掉后仍报完成。
  if ! $DOCKER_CMD down --rmi all --volumes --remove-orphans; then
    echo "❌ 停止并删除容器失败，卸载未完成（配置文件与备份均未动）"
    return 1
  fi
  # A-1/A-39-03：托管 Swap 清理（与 agent 侧 cleanupManagedSwap
  # 同口径，见 cleanup_managed_swap 函数头注）。归属标记在 /etc/
  # ovo-panel，不在部署目录内，删配置不会先删标记；仍放在删配置
  # 之前，先 swapoff、后断持久化、再删文件。失败不立即 return：残留由下方复
  # 核清单统一捕获、与配置残留同口径报未完成。
  MANAGED_SWAP_RETAINED=""
  MANAGED_SWAP_REMOVED=""
  local panel_swap_cleanup_failed=0
  cleanup_managed_swap "$OVO_PANEL_SWAP_SIDECAR" || panel_swap_cleanup_failed=1
  echo "🧹 删除配置文件与备份产物..."
  rm -f docker-compose.yml .env
  # L2-14（R5-FD）：「删除所有数据」的承诺须闭合——更新备份目录
  # backups/（含 .env 副本与完整 DB 备份）、.env 历史备份、强制重装
  # 的 compose 备份、PG 迁移快照、SQLite 备份与更新中的 compose 临
  # 时文件均含密钥/全量数据，一并清除，不留残口。
  rm -rf backups
  rm -f .env.bak.* docker-compose.yml.bak.* .env.pre-postgres-migration gost.db.bak
  rm -f .docker-compose.yml.update.* .docker-compose.yml.install.*
  # R2-SCR-F04：面板内升级（后端 helper）落在部署目录的工件不在
  # 上面的脚本更新面内、此前两卸载分支都漏——.env.upgrade.bak
  # 是含 JWT_SECRET 与数据库口令的完整 .env 副本（helper 仅在
  # 成功路径自删，失败/回滚终态刻意保留，正是卸载时最可能在场
  # 的状态）、compose 升级备份、升级日志与状态/心跳文件，一并
  # 清除，不留残口。
  rm -f .env.upgrade.bak docker-compose.yml.upgrade.bak upgrade.log .ovo_upgrade_status.json .ovo_upgrade_heartbeat
  # R2-P2-05：菜单 5/6 在 Caddyfile 里追加的面板/订阅前置站点块
  # 一并回收（按上文读出的前端端口判归属整块摘除，失败只告警、
  # 不推翻已完成的卸载）。
  uninstall_caddy_panel_blocks "$uninstall_caddy_port"
  # R18-A2-14：回执前验后置状态须与删除集一致——旧实现只验
  # docker-compose.yml/.env/backups 三项，密钥级 .bak 文件删
  # 不掉（如 chattr +i、只读挂载）时仍照印 ✅ 卸载完成。与
  # no-docker 分支同集：固定名逐项验、glob 集用 nullglob 展
  # 开，任一残留即报未完成并逐项点名。
  local uninstall_leftovers=""
  local uninstall_item uninstall_match
  for uninstall_item in docker-compose.yml .env backups .env.pre-postgres-migration gost.db.bak .env.upgrade.bak docker-compose.yml.upgrade.bak upgrade.log .ovo_upgrade_status.json .ovo_upgrade_heartbeat; do
    if [[ -e "$uninstall_item" ]]; then
      uninstall_leftovers="$uninstall_leftovers $uninstall_item"
    fi
  done
  shopt -s nullglob
  for uninstall_match in .env.bak.* docker-compose.yml.bak.* .docker-compose.yml.update.* .docker-compose.yml.install.*; do
    uninstall_leftovers="$uninstall_leftovers $uninstall_match"
  done
  shopt -u nullglob
  # A-1：托管 Swap 残留复核——已删的 swapfile、规范 fstab 行与陈旧
  # 备份须已不在位；清理时明确保留的不在此列（见下方回执）。清理
  # 步骤本身失败时同样进未完成清单（残留路径上行已捕获其一）。
  if [[ -z "$MANAGED_SWAP_RETAINED" ]]; then
    if [[ -e "$OVO_SWAP_FILE" ]]; then
      uninstall_leftovers="$uninstall_leftovers $OVO_SWAP_FILE"
    fi
    if [[ -e "${OVO_SWAP_FILE}.ovo-bak" ]]; then
      uninstall_leftovers="$uninstall_leftovers ${OVO_SWAP_FILE}.ovo-bak"
    fi
    if managed_swap_fstab_line_present; then
      uninstall_leftovers="$uninstall_leftovers $OVO_FSTAB_FILE(托管 Swap 行）"
    fi
  fi
  if [[ "$panel_swap_cleanup_failed" -eq 1 ]]; then
    uninstall_leftovers="$uninstall_leftovers （托管 Swap 清理失败，见上 ⚠️ 行）"
  fi
  if [[ -n "$uninstall_leftovers" ]]; then
    echo "❌ 卸载未完全完成，以下项目未能删除：$uninstall_leftovers，请人工处理（容器与数据卷已随 down 删除的部分不受影响）"
    return 1
  fi
  echo "✅ 卸载完成"
  if [[ -n "$MANAGED_SWAP_RETAINED" ]]; then
    echo "ℹ️ 托管 Swap 已保留未删：$MANAGED_SWAP_RETAINED"
  fi
}

# A2-07：进程锁——装/升/卸/迁移共用同一部署目录与 .env，两个
# panel_install.sh 进程并发（双终端、面板运维与自更新 re-exec
# 叠加等）会交错写同一批文件（钉键、compose 替换、迁移快照）。
# 入口以 flock 互斥：锁被占用即点名退出（返回 1）；flock 不存
# 在或锁文件不可打开时只告警继续，不因锁机制本身挡住全部运维
# （降级须点名，不静默）。锁路径可经 PANEL_INSTALL_LOCK_FILE
# 覆盖；锁随进程退出由内核自动释放，不留陈旧锁。注：迁移快照
# .env.pre-postgres-migration 是回滚契约的固定名，不在此改名，
# 其并发覆盖面由本锁闭合。
panel_acquire_run_lock() {
  local lock_file="${PANEL_INSTALL_LOCK_FILE:-/run/ovo-panel-install.lock}"
  if ! command -v flock >/dev/null 2>&1; then
    echo "⚠️ 未找到 flock，进程锁不可用（并发运行防护缺失），继续执行——请勿同时运行两个面板脚本进程"
    return 0
  fi
  if ! ( exec 9>>"$lock_file" ) 2>/dev/null; then
    echo "⚠️ 无法打开进程锁文件 $lock_file（目录不可写？），并发运行防护缺失，继续执行——请勿同时运行两个面板脚本进程"
    return 0
  fi
  exec 9>>"$lock_file"
  if ! flock -n 9; then
    echo "❌ 已有另一个 panel_install.sh 进程正在运行（锁：$lock_file），本次退出；请等其完成后再运行"
    return 1
  fi
}

# 主逻辑
main() {
  # F-125: 前置 root 检查。非 root 运行会在 apt/systemctl/docker 写操作
  # 处中途失败、留下半成品（已下载的 compose、改了一半的 daemon.json），
  # 这里在任何落盘动作之前 fail-fast。R18-A1-02：本检查须在自更新之
  # 前——root 检查是纯本地判断、零成本；旧顺序先跑自更新（断网时可
  # 耗尽数分钟联网预算）才拒绝非 root 调用，fail-fast 被架空。
  if [[ $EUID -ne 0 ]]; then
    echo "❌ panel_install.sh 需要 root 权限运行（涉及 Docker 与系统配置写入）"
    echo "   请使用 root 用户或 sudo 重新执行"
    exit 1
  fi

  # F-006: 自更新检查放在 main 入口（自更新依赖 resolve_version /
  # 路由助手 / download_verified，均已在上文定义）。放在 main 内
  # 而非顶层还有一层考虑：测试夹具以「截断到 main 之前 + source」方式
  # 加载本脚本的函数，顶层调用会误入夹具；main 不会被夹具调用。
  if [ "${SELF_UPDATE_SKIP:-}" != "1" ]; then
    self_update_check "$@"
  fi

  # A2-07：进程锁——在任何落盘动作之前取得（自更新已先行完
  # 成，其 re-exec 回到 main 时同样在此受锁），取不到即退出。
  if ! panel_acquire_run_lock; then
    exit 1
  fi

  # 显示交互式菜单
  while true; do
    show_menu
    read -p "请输入选项 (1-7): " choice

    # C4-F04：各分支以 install.sh 同款 `op || rc=$?` 捕获操作返回
    # 码并以其退出，delete_self 接收同一返回码分流（失败保留脚
    # 本、成功才自删）；不再靠 set -e 在调用点中止来保留失败现
    # 场。用户取消由操作函数置 PANEL_OP_CANCELLED 标志（其已打
    # 印取消说明）：不自删、退出 0。
    local rc=0
    PANEL_OP_CANCELLED=""
    case $choice in
      1)
        install_panel || rc=$?
        ;;
      2)
        update_panel || rc=$?
        ;;
      3)
        uninstall_panel || rc=$?
        ;;
      4)
        migrate_to_postgres || rc=$?
        ;;
      5)
        setup_domain_proxy || rc=$?
        ;;
      6)
        setup_subscription_front_domain || rc=$?
        ;;
      7)
        echo "👋 退出脚本"
        # 未执行任何操作，不走 delete_self——「退出」不是「操作
        # 已完成」，自删只属于成功的操作路径（与 install.sh 的
        # A3-05 同口径）；旧实现退出也删脚本且回执称「操作已完成」。
        exit 0
        ;;
      *)
        echo "❌ 无效选项，请输入 1-7"
        echo ""
        continue
        ;;
    esac
    if [[ "${PANEL_OP_CANCELLED:-}" == "1" ]]; then
      exit 0
    fi
    delete_self "$rc"
    exit "$rc"
  done
}

# 执行主函数
main "$@"
