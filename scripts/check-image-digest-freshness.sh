#!/usr/bin/env bash
# check-image-digest-freshness.sh — 镜像 digest pin 新鲜度门禁（A-P3-1）。
#
# 问题：A42B-NEW-01 刚把 5 处过期 digest pin 刷到上游当前值，但全仓
# 只有形态门禁（check-workflow-pins.mjs：引用带不带 @sha256:<64 位>），
# 没有值门禁——上游镜像重建后 pin 悄悄过期，形态门禁全程是绿的，
# 过期靠人工审计才发现；旧 manifest 被回收时则直接拉取失败。
#
# 本脚本：扫描 pin 文件里的全部 [host[:port]/]image[:tag]@sha256:<digest>
# （tag 可省，digest 大小写均可，带端口的 registry 前缀原样保留），
# 逐个向 Docker Hub registry 取该 tag 的当前清单 digest（manifest-list /
# OCI index 的 Docker-Content-Digest，即 pin 持有的多架构清单值），
# 不符即过期。只读不改写：本地跑就是 dry-run。
# 无 tag 的 pin 按 Docker 惯例取 latest 的现值比对；带非 Docker Hub
# registry host（含端口）的 pin 不在本脚本核对范围，直接点名拒绝，
# 绝不拿错仓库名去 Docker Hub 鉴权。
#
# 用法：
#   scripts/check-image-digest-freshness.sh            # 扫描默认 pin 文件
#   scripts/check-image-digest-freshness.sh <文件>...  # 只扫描给定文件
#                                                      # （反向验证：给一个
#                                                      #  含旧 digest 的文件）
#   scripts/check-image-digest-freshness.sh --help
#
# 退出码：0 = 全部 pin 新鲜；1 = 有过期 pin（逐个点名）或同一
# image:tag 在多处 pin 了不同 digest（分叉）；2 = registry 查不到
# （网络/鉴权失败，或非 Docker Hub registry pin 明确拒绝——均为
# “未核对”，非过期 verdict，与 A-R1-01 同口径分开报）。
# 输出同时写 GitHub Actions 注解（::error:: / ::notice::），CI 里
# 过期即红；本地跑看同一文本。
#
# 默认 pin 文件（A42B-NEW-01 的 8 类镜像、14 处 pin 全在内）：
#   .github/workflows/ci-build.yml、docker-build.yml、
#   docker-compose-v4.yml、docker-compose-v6.yml、
#   go-backend/Dockerfile、go-gost/Dockerfile、
#   vite-frontend/Dockerfile、panel_install.sh
# 新增 pin 文件须同步加进 DEFAULT_FILES，否则门禁看不见它。
set -euo pipefail

REGISTRY_HOST="registry-1.docker.io"
AUTH_HOST="auth.docker.io"

DEFAULT_FILES=(
  .github/workflows/ci-build.yml
  .github/workflows/docker-build.yml
  docker-compose-v4.yml
  docker-compose-v6.yml
  go-backend/Dockerfile
  go-gost/Dockerfile
  vite-frontend/Dockerfile
  panel_install.sh
)

usage() {
  sed -n '2,/^set -euo pipefail/p' "$0" | sed 's/^# \?//; $d'
  echo "usage: $0 [--help] [pin-file ...]"
}

if [[ "${1:-}" == "--help" || "${1:-}" == "-h" ]]; then
  usage
  exit 0
fi

# --- 定位仓库根（脚本在 scripts/ 下，CI 与本地都从根跑或任意目录跑）---
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
cd "${REPO_ROOT}"

FILES=("$@")
if [[ "${#FILES[@]}" -eq 0 ]]; then
  FILES=("${DEFAULT_FILES[@]}")
fi
for f in "${FILES[@]}"; do
  if [[ ! -f "$f" ]]; then
    echo "::error::pin 文件不存在：$f"
    exit 2
  fi
done

# --- 收集 pin：image[:tag] -> digest，及出处（文件:行）---
declare -A PIN_DIGEST=()   # "image[:tag]" -> digest（已转小写）
declare -A PIN_WHERE=()    # "image[:tag]" -> "file:line, ..."
conflict=0
while IFS= read -r hit; do
  # hit 形如 path:line:[host[:port]/]image[:tag]@sha256:hex
  file="${hit%%:*}"
  rest="${hit#*:}"
  lineno="${rest%%:*}"
  ref="${rest#*:}"
  image_tag="${ref%@*}"
  digest="${ref##*@}"
  # A-R2-NEW-01：digest 统一转小写再存——大写 hex 形态的 pin 与
  # 上游现值（规范恒小写）比对时不再因大小写误报过期；同一 tag
  # 一处大写一处小写也不再误判分叉。
  digest="${digest,,}"
  if [[ -v "PIN_DIGEST[${image_tag}]" ]] && [[ "${PIN_DIGEST[${image_tag}]}" != "${digest}" ]]; then
    echo "::error::digest 分叉：${image_tag} 在 ${PIN_WHERE[${image_tag}]} 钉 ${PIN_DIGEST[${image_tag}]}，在 ${file}:${lineno} 却钉 ${digest}——同一 tag 只能有一个 pin 值"
    conflict=1
  fi
  PIN_DIGEST["${image_tag}"]="${digest}"
  PIN_WHERE["${image_tag}"]+="${PIN_WHERE[${image_tag}]:+, }${file}:${lineno}"
# A-R2-NEW-01：tag 可省（(:[A-Za-z0-9._-]+)?），digest 允许大写 hex
# （[0-9a-fA-F]）；A-R2-NEW-02：可选的 host[:port]/ 前缀原样保留，
# 不再把 registry 前缀丢掉、把端口后的部分当仓库名。
done < <(grep -rHnoE '([A-Za-z0-9][A-Za-z0-9._-]*(:[0-9]+)?/)?[A-Za-z0-9][A-Za-z0-9._/-]*(:[A-Za-z0-9._-]+)?@sha256:[0-9a-fA-F]{64}' "${FILES[@]}" || true)

if [[ "${#PIN_DIGEST[@]}" -eq 0 ]]; then
  echo "::error::在 ${FILES[*]} 中没有找到任何 image[:tag]@sha256 pin——扫描面失效，不是全绿"
  exit 2
fi
if [[ "${conflict}" -ne 0 ]]; then
  exit 1
fi

# --- 取上游现值：token + manifest digest ---
# A-R1-01 同口径：下载/鉴权失败与 pin 过期分开报——取不到现值时
# 不得把“查不到”误报成“过期”。
upstream_digest() {
  local image_tag="$1" repo tag token digest first
  # A-R2-NEW-02：repo/tag 拆分只认最后一个 / 之后的冒号——host:port
  # 里的冒号不在最后一个 / 之后，绝不能当 tag 分隔符；无 tag 的 pin
  # 按 Docker 惯例取 latest。
  if [[ "${image_tag##*/}" == *:* ]]; then
    tag="${image_tag##*:}"
    repo="${image_tag%:*}"
  else
    tag="latest"
    repo="${image_tag}"
  fi
  # 本脚本只核对 Docker Hub：带 registry host（含端口）的 pin 不再
  # 拿错仓库名去 Docker Hub 鉴权，直接点名拒绝（return 3，未核对；
  # 与 return 2 的“registry 不可达”分开报，免得维护者去查网络）。
  first="${repo%%/*}"
  if [[ "${first}" == *.* || "${first}" == *:* || "${first}" == "localhost" ]]; then
    echo "不支持非 Docker Hub registry 的 pin：${image_tag}（registry ${first} 不在本脚本核对范围）" >&2
    return 3
  fi
  case "${repo}" in
    */*) : ;;
    *) repo="library/${repo}" ;;
  esac
  if ! token=$(curl -fsSL --retry 3 --retry-delay 2 --max-time 30 \
      "https://${AUTH_HOST}/token?service=registry.docker.io&scope=repository:${repo}:pull" \
      | grep -o '"access_token":"[^"]*"' | head -1 | cut -d'"' -f4); then
    echo "取 token 失败：${image_tag}" >&2
    return 2
  fi
  if [[ -z "${token}" ]]; then
    echo "取 token 为空：${image_tag}" >&2
    return 2
  fi
  if ! digest=$(curl -fsSL --retry 3 --retry-delay 2 --max-time 30 -o /dev/null -D - \
      -H "Authorization: Bearer ${token}" \
      -H "Accept: application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.index.v1+json" \
      "https://${REGISTRY_HOST}/v2/${repo}/manifests/${tag}" \
      | grep -i '^docker-content-digest:' | head -1 | tr -d '\r' | awk '{print $2}'); then
    echo "取 manifest 失败：${image_tag}" >&2
    return 2
  fi
  if [[ -z "${digest}" ]]; then
    echo "取 manifest digest 为空：${image_tag}" >&2
    return 2
  fi
  printf '%s' "${digest}"
  return 0
}

stale=0
unchecked=0
for image_tag in $(printf '%s\n' "${!PIN_DIGEST[@]}" | sort); do
  pinned="${PIN_DIGEST[${image_tag}]}"
  current=""
  up_rc=0
  current="$(upstream_digest "${image_tag}")" || up_rc=$?
  if [[ "${up_rc}" -ne 0 ]]; then
    if [[ "${up_rc}" -eq 3 ]]; then
      echo "::error::无法核对 ${image_tag} 的上游 digest（非 Docker Hub registry pin，不在本脚本核对范围；非 pin 过期 verdict）"
    else
      echo "::error::无法核对 ${image_tag} 的上游 digest（registry 不可达，非 pin 过期 verdict）：请检查网络后重新运行"
    fi
    unchecked=1
    continue
  fi
  if [[ "${current}" == "${pinned}" ]]; then
    echo "fresh: ${image_tag}@${pinned} （${PIN_WHERE[${image_tag}]}）"
  else
    echo "::error::digest pin 已过期：${image_tag} 钉 ${pinned}，上游现值 ${current}（${PIN_WHERE[${image_tag}]}）——请把 pin 刷到上游现值"
    stale=1
  fi
done

if [[ "${unchecked}" -ne 0 ]]; then
  exit 2
fi
if [[ "${stale}" -ne 0 ]]; then
  exit 1
fi
echo "全部 ${#PIN_DIGEST[@]} 类镜像 digest pin 新鲜"
exit 0
