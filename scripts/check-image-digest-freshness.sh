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
# 绝不拿错仓库名去 Docker Hub 鉴权——但 Docker Hub 自家域名
# （docker.io / registry-1.docker.io / index.docker.io）是例外，
# 去前缀后按 Docker Hub 核对（A-R3-NEW-02；大写域名与 :443
# 默认端口先归一化，A-R4-NEW-02）。畸形 pin 行
# （digest 非 64 位 hex、scheme 非小写 sha256:、缺冒号、缺
# sha256: 前缀、64 位 hex 后粘连多余字符、行首裸 @sha256: 缺少镜像名）不静默跳过，直接点名
# 报错（A-R3-NEW-01/03、A-R4-NEW-01、A-R5-NEW-01/02）。变量化镜像引用
# （${IMAGE}@…）长度正确时上游无法核对，按“无法核对” exit 2 点名（A-R5-NEW-02）。
#
# 用法：
#   scripts/check-image-digest-freshness.sh            # 扫描默认 pin 文件
#   scripts/check-image-digest-freshness.sh <文件>...  # 只扫描给定文件
#                                                      # （反向验证：给一个
#                                                      #  含旧 digest 的文件）
#   scripts/check-image-digest-freshness.sh --help
#
# 退出码：0 = 全部 pin 新鲜；1 = 有过期 pin（逐个点名）、同一
# image:tag 在多处 pin 了不同 digest（分叉），或 pin 行格式错误
# （digest 非 64 位 hex、scheme 非小写 sha256:、缺冒号、缺 sha256:
# 前缀、64 位 hex 后多余字符、行首裸 @sha256: 缺少镜像名——逐个点名，绝不静默跳过，
# A-R3-NEW-01/03、A-R4-NEW-01、A-R5-NEW-01/02）；2 = registry
# 查不到（网络/鉴权失败，或非 Docker Hub registry pin 明确拒绝，或变量化
# 镜像引用无法核对——均为“未核对”，非过期 verdict，与 A-R1-01 同口径分开报）。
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

# --- 畸形 pin 行预检（A-R3-NEW-01/03，A-R4-NEW-01，A-R5-NEW-01/02）：收集之前先扫一遍疑似 pin
# 行，畸形者逐个点名 exit 1，绝不静默跳过。若只靠收集正则，65 位
# hex 会被截成 64 位误判 fresh，短 digest / 大写 SHA256: / 无冒号
# @sha256<hex> / 裸 @<hex> 则根本进不了收集——四者都须在此被抓住。A-R4-NEW-01：64 位 hex 后紧跟字母数字尾巴（如 xyz、g）
# 同样会被截断误判 fresh，故预检 grep 的 sha256: 分支在 hex 串后
# 再吞一段尾巴，把尾巴收进 tok 交分支点名（分支 2 的 tail 判定）。
# A-R5-NEW-01：尾巴口径改为合法分隔符白名单——digest 后只允许引号
# （" ' `）、空白、逗号、括号/方括号/花括号、# 注释、行尾；其余字符
# （_ . - : / 等）紧跟 digest 后均为多余字符。grep 吞的尾巴是“非分隔符”
# 字符类 [^][:space:]"'`,(){}#[]*，分支 2 照常以 tail 点名；裸 hex
# 分支不加尾巴——@<64 位 hex>xyz 本就由分支 4 以“缺少 sha256: 前缀”
# 点名，加尾巴反会使分支 4 的全 hex 锚定失效。
# A-R5-NEW-02：预检须看见变量化镜像引用（${IMAGE}@… / $IMAGE@…）
# 与行首裸 @sha256: token。变量化引用畸形（长度/scheme 错）照常
# exit 1 点名，长度正确者放行到收集、再按“无法核对” exit 2 处理；
# 行首裸 @sha256: 后跟 hex 即处理（长度正确也报“缺少镜像名”），
# 后无 hex（如注释里孤立的 @sha256: 字面，panel_install.sh:258）
# 继续排除——裸分支要求冒号后至少一位 hex。裸 hex 须 ≥32 位且
# 非 40 位（40 位是 uses: 的 git SHA，不是 digest）。 ---
malformed=0
while IFS= read -r hit; do
  # hit 形如 path:line:[image[:tag]]@sha256:<hex> / @<hex>，或
  # ${IMAGE}@… / $IMAGE@…，或行首裸 @sha256:<hex> / @<hex>
  file="${hit%%:*}"
  rest="${hit#*:}"
  lineno="${rest%%:*}"
  tok="${rest#*:}"
  reason=""
  if [[ "${tok}" =~ ^@sha256:[0-9a-fA-F]{64}$ ]]; then
    reason="缺少镜像名：须写 <image>[:tag]@sha256:<64 位 hex>"
  elif [[ "${tok}" =~ ^.*@sha256:[0-9a-fA-F]{64}$ ]]; then
    continue # 有效 pin（含变量化镜像引用，长度正确者由收集后按“无法核对”处理）
  elif [[ "${tok}" =~ ^.*@[Ss][Hh][Aa]256:([0-9a-fA-F]*)([^0-9a-fA-F].*)?$ ]]; then
    hex="${BASH_REMATCH[1]}"
    tail="${BASH_REMATCH[2]:-}"
    if [[ "${tok}" != *@sha256:* ]]; then
      reason="scheme 须为小写 sha256:"
    elif [[ "${#hex}" -ne 64 ]]; then
      reason="digest 为 ${#hex} 位 hex（须为 64 位）"
    elif [[ -n "${tail}" ]]; then
      reason="digest 后有多余字符：@sha256: 后须恰为 64 位 hex"
    fi
  elif [[ "${tok}" =~ ^.*@[Ss][Hh][Aa]256[^[:space:]]*$ ]]; then
    reason="缺少冒号：须写 @sha256:<64 位 hex>"
  elif [[ "${tok}" =~ ^.*@([0-9a-fA-F]{32,})$ ]]; then
    hex="${BASH_REMATCH[1]}"
    if [[ "${#hex}" -ne 40 ]]; then
      reason="缺少 sha256: 前缀：须写 @sha256:<64 位 hex>"
    fi
    # 40 位 hex 是 uses: 的 git SHA（如 actions/checkout@<40 位>），
    # 不是镜像 digest，不报错。
  fi
  if [[ -n "${reason}" ]]; then
    echo "::error::digest 格式错误：${file}:${lineno} ${tok}——${reason}"
    malformed=1
  fi
done < <(grep -rHnoE '\${[A-Za-z_][A-Za-z0-9_]*}(:[A-Za-z0-9._-]+)?@[Ss][Hh][Aa]256:?[0-9a-fA-F]*[^][:space:]"'\''`,(){}#[]*|\$[A-Za-z_][A-Za-z0-9_]*(:[A-Za-z0-9._-]+)?@[Ss][Hh][Aa]256:?[0-9a-fA-F]*[^][:space:]"'\''`,(){}#[]*|[A-Za-z0-9][A-Za-z0-9._/:-]*@[Ss][Hh][Aa]256:?[0-9a-fA-F]*[^][:space:]"'\''`,(){}#[]*|@[Ss][Hh][Aa]256:?[0-9a-fA-F]+[^][:space:]"'\''`,(){}#[]*|\${[A-Za-z_][A-Za-z0-9_]*}@[0-9a-fA-F]{32,}|\$[A-Za-z_][A-Za-z0-9_]*@[0-9a-fA-F]{32,}|[A-Za-z0-9][A-Za-z0-9._/:-]*@[0-9a-fA-F]{32,}|@[0-9a-fA-F]{32,}' "${FILES[@]}" || true)
if [[ "${malformed}" -ne 0 ]]; then
  exit 1
fi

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
  # A-R5-NEW-01：收集正则右边界改为合法分隔符白名单
  # （[][:space:]"'`,(){}#[] 或行尾）——64 位 hex 后紧跟 _ . - : /
  # 等尾巴的 pin 不再被收集报 fresh；预检已先行 exit 1，此处
  # 是纵深防御（即使预检被绕过，带尾巴的 pin 也只会被跳过而非
  # 报 fresh）。A-R5-NEW-02：收集须看见变量化镜像引用
  # （${IMAGE}@… / $IMAGE@…），长度正确者进核对流程再按“无法
  # 核对”拒绝；行首裸 @sha256: 不收集（预检已 exit 1 点名）。
  # 右边界会把一位分隔符（如行尾引号、空格）吞进匹配：64 位 hex
  # 恒以 hex 字符结尾，分隔符恒为非 hex 字符，剥掉末尾一位非 hex
  # 字符即还原；行尾匹配时末尾本就是 hex，不动。
  digest="${digest%[^0-9a-fA-F]}"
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
# 不再把 registry 前缀丢掉、把端口后的部分当仓库名。A-R3-NEW-01：
# 本正则曾无右边界、65 位 hex 会被截成 64 位——但上方的畸形预检已
# 先把超长 digest 拦下 exit 1，到不了这里。A-R4-NEW-01：现补右
# 边界，64 位 hex 后紧跟字母数字的 pin 不再被截断收集（见上方的
# 剥分隔符注释）；预检仍是第一道门。A-R5-NEW-01：右边界收紧为
# 合法分隔符白名单，_ . - : / 尾巴不再算分隔符。A-R5-NEW-02：
# 增加变量化镜像引用分支（${IMAGE} / $IMAGE），长度正确者由
# upstream_digest 按“无法核对”拒绝（return 4）。
done < <(grep -rHnoE '((\${[A-Za-z_][A-Za-z0-9_]*}|\$[A-Za-z_][A-Za-z0-9_]*)(:[A-Za-z0-9._-]+)?|([A-Za-z0-9][A-Za-z0-9._-]*(:[0-9]+)?/)?[A-Za-z0-9][A-Za-z0-9._/-]*(:[A-Za-z0-9._-]+)?)@sha256:[0-9a-fA-F]{64}([][:space:]"'\''`,(){}#[]|$)' "${FILES[@]}" || true)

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
  local image_tag="$1" repo tag token digest first first_norm
  # A-R5-NEW-02：变量化镜像引用（${IMAGE} / $IMAGE）无法确定实际
  # 镜像名，上游无从核对——按“无法核对”处理（return 4，与 return 3
  # 的非 Docker Hub 拒绝同级 exit 2，文案点名实际引用）。
  case "${image_tag}" in
    *\$*)
      echo "变量化镜像引用无法核对：${image_tag}（镜像名含变量，无法确定实际镜像）" >&2
      return 4
      ;;
  esac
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
  # A-R3-NEW-02：Docker Hub 自家域名（docker.io / registry-1.
  # docker.io / index.docker.io）是例外——去前缀后按 Docker Hub
  # 核对，不拒绝。A-R4-NEW-02：registry host 不区分大小写，且
  # :443 是 Hub 默认端口——白名单比较前先归一化（转小写、剥
  # :443），否则 DOCKER.IO/… 与 docker.io:443/… 会被当非 Hub
  # 拒绝；归一化只用于白名单比较，报错文案仍用原始 first。
  first="${repo%%/*}"
  first_norm="${first,,}"
  first_norm="${first_norm%:443}"
  case "${first_norm}" in
    docker.io|registry-1.docker.io|index.docker.io)
      repo="${repo#*/}"
      ;;
    *.*|*:*|localhost)
      echo "不支持非 Docker Hub registry 的 pin：${image_tag}（registry ${first} 不在本脚本核对范围）" >&2
      return 3
      ;;
  esac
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
    elif [[ "${up_rc}" -eq 4 ]]; then
      echo "::error::无法核对 ${image_tag} 的上游 digest（变量化镜像引用，无法确定实际镜像；非 pin 过期 verdict）"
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
