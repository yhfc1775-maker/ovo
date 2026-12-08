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
# （${IMAGE}@…）长度正确时上游无法核对，按“无法核对” exit 2 点名（A-R5-NEW-02）；
# 带参数展开的变量化引用（${IMAGE:-alpine}、${IMAGE:?err} 等）与命令替换
# （$(get_image)@…）同口径处理（A-R6-NEW-01）；含空格的变量化引用
# （$(get_image alpine)、${IMAGE:-foo bar}）同样按“无法核对” exit 2
# 点名，verdict 循环逐行读键、不做单词拆分，不崩溃（A-R7-NEW-01）。
# 注释里的 pin 不是在用 pin，预检与收集之前先剥离注释再扫描
# （A-R6-NEW-02）；剥离认引号与 $(…)——引号内与命令替换内的 # 不是
# 注释，不截行（A-R7-NEW-02）。digest 后除原有分隔符外，
# shell 分隔符 ; & | < > 同样合法（A-R6-NEW-03）。
# 行尾 \ 续行时引号/${…}/$(…) 状态带过续行（A-R8-NEW-01/02）：
# shell/Dockerfile 里行尾 \ 把下一物理行并入同一逻辑行，上一行
# 未闭合的引号/展开在续行上仍有效——行尾 \ 时把 sq/dq/bdepth/
# pdepth 原样带到下一行；仍逐行输出、行号不变，续行上的 pin 报
# 其物理行号。裸换行时 sq/dq/bdepth 同样保留（A-R9-NEW-01/02），
# 只有 pdepth 重置，见下。
# A-R9-NEW-01/02：无反斜杠的裸换行同样带状态——shell 里引号与
# ${…} 本就可跨裸换行（"foo 换行 bar#b"、${X:-foo 换行 a#b} 均
# 合法），行尾引号/展开仍开着时，下一行继续该状态再判定 #；只
# 有 $(…) 例外：真 bash 里未加引号的 # 在 $(…) 内就是注释（会吞
# 掉同一行的 )，故 pdepth 仍在裸换行处重置（R7 既定模型，不重审）。
# 裸换行上展开闭合的特殊处理（k20/k23 模型）：上一行打开的
# ${ 或 $( 跨裸换行在本行闭合时，# 视为注释——即 "${…}" /
# "$(…)" 作一个整体，展开闭合处同时闭合随它一起跨行的引号；该
# 判定只在本行是裸换行进入（非 \ 续行）且闭合的是跨行带来的展开
# （bdepth/pdepth 在行首已 >0）时成立，本行内新开新闭的展开不
# 算，单行形态不受影响（"v=${X} #tag" 里的 # 仍受引号保护）。
# A-R10-NEW-01：expclosed 只在闭合事件本身有效——展开闭合后同行
# 出现的第一个双引号（即随展开跨行的那个引号的闭合处，或无引号
# 携带时新开引号的开引号）把它消费掉，之后同行内容重新按正常
# 引号/深度状态判定；否则粘滞的 expclosed 会把闭合后新开引号内
# 的 # 也当注释截行（"bar}" "x" "a#b" 里的 # 本受引号保护）。单
# 引号不消费 expclosed：单引号内的 # 本就由 sq 保护，闭合后行尾
# 的 # 仍须按 R9 模型截行。
# 代价（R9 复审设计警告）：整文件带状态会反过来影响 Dockerfile/
# YAML 的指令边界——行首未闭合引号会污染后续行；默认 8 文件实测
# 不受影响（panel_install.sh 26 个裸换行带入区域内含 # 的行 42 行、
# 含 @sha256: 的行 0 行，15 处 pin 行无一落在区域内；其余 7 个
# 文件 0 处裸跨行），自检 70 变体全绿、默认全量 exit 0。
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

# --- 剥离注释（A-R6-NEW-02，A-R7-NEW-02）：注释里的 pin 不是在用 pin——预检与
# 收集之前先把各文件逐行剥离注释后写进临时目录再扫描。行首可缩进
# 的 # 开头行整行剥掉；# 前有代码的行只剥 # 之后的部分（shell /
# YAML / Dockerfile 的 # 注释均如此，panel_install.sh 等 shell
# 文件的常见形态正在此列）。但 ${…} 参数展开里的 # 是运算符（如
# ${IMAGE#alpine}，A-R6-NEW-01），不是注释，须保留；$(…) 命令替换
# 里的 # 同样不是注释（A-R7-NEW-02），须保留；单/双引号里的 # 也
# 不是注释（如 "a#b"，A-R7-NEW-02），须保留——剥离用 awk 按
# ${…} 嵌套深度、$(…) 嵌套深度与单/双引号状态逐字扫描，只在三者
# 皆为 0/关时 # 才起注释；反斜杠转义的下一字符不参与判定（如 \" 不
# 闭合双引号，单引号内反斜杠不转义）。逐行剥离、行号
# 不变，报错仍指向原文件原行；临时文件按 FILES 下标命名，命中里的
# 临时路径据下标映射回原文件。剥离只删文字、不断行、不拼行，不会造
# 出新的 pin 命中；镜像名/tag/digest 里本就没有 #，在用 pin 不会被剥掉。
# A-R8-NEW-01/02：状态跨行保留——上一物理行以行尾 \（忽略行尾 CR）
# 结尾时，下一行是同一逻辑行的续行，sq/dq/bdepth/pdepth 不重置。
# A-R9-NEW-01/02：无反斜杠的裸换行同样带状态——sq/dq/bdepth 在
# 裸换行处也不重置（shell 里引号/${…} 本就可跨裸换行）；只有
# pdepth 在裸换行处重置（真 bash 里未加引号的 # 在 $(…) 内就是
# 注释）。裸换行上跨行展开闭合时（行首 bdepth/pdepth 已 >0，本行
# } / ) 使其归零），# 视为注释——"${…}" / "$(…)" 作一个整体，
# 展开闭合处同时闭合随它跨行的引号（k20/k23）。续行判定只看行尾
# \，不数 \ 个数：shell 里 "foo\\ 换行仍在双引号内、$(…)/${…} 本
# 就可跨行，带状态是最贴近 shell 语义的做法；状态全为 0 的续行
# 带与不带结果相同，故 YAML 等无 \ 续行语义的文件不受影响。---
STRIP_DIR="$(mktemp -d)"
trap 'rm -rf "${STRIP_DIR}"' EXIT
STRIPPED_FILES=()
for _i in "${!FILES[@]}"; do
  awk -v SQ="'" '
    BEGIN { bdepth=0; pdepth=0; sq=0; dq=0; cont=0; peol=0 }
    {
      if (!cont) { pdepth=0; expclosed=0; bcarried=(bdepth>0); preset=(peol>0) } else { expclosed=0; bcarried=0; preset=0 }
      out=""
      for (i=1; i<=length($0); i++) { c=substr($0,i,1); n=substr($0,i+1,1); if (!sq && c=="\\") { out=out c n; i++; continue } if (c==SQ && !dq) { sq=!sq; out=out c; continue } if (c=="\"" && !sq) { dq=!dq; expclosed=0; out=out c; continue } if (!sq && bdepth==0 && pdepth==0 && (dq==0 || expclosed) && c=="#") break; if (!sq && c=="$" && n=="{") { bdepth++; out=out c n; i++; continue } if (!sq && c=="$" && n=="(") { pdepth++; preset=0; out=out c n; i++; continue } if (!sq && bdepth>0 && c=="}") { bdepth--; if (bdepth==0 && bcarried) expclosed=1 } else if (!sq && pdepth>0 && c=="(") pdepth++; else if (!sq && pdepth>0 && c==")") pdepth--; else if (!sq && bdepth==0 && pdepth==0 && preset && c==")") { expclosed=1; preset=0 } out=out c }
      print out
      peol=pdepth
      n=length($0)
      if (n>0 && substr($0,n,1)=="\r") n--
      cont=(n>0 && substr($0,n,1)=="\\")
    }' "${FILES[$_i]}" > "${STRIP_DIR}/${_i}"
  STRIPPED_FILES+=("${STRIP_DIR}/${_i}")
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
# 字符类 [^][:space:]"'`,(){}#;&|<>[]*，分支 2 照常以 tail 点名；裸 hex
# 分支不加尾巴——@<64 位 hex>xyz 本就由分支 4 以“缺少 sha256: 前缀”
# 点名，加尾巴反会使分支 4 的全 hex 锚定失效。
# A-R6-NEW-03：白名单加 shell 分隔符 ; & | < >（被扫文件含 shell，
# panel_install.sh 一行里 digest 后可直接跟 ; / && / | / < / >）；
# 尾巴字符类与收集右边界同步加 ;&|<>；= ! ? * ~ 不是分隔符，维持拒绝。
# 注意：字符类里字面的 [ 必须放最后（紧贴收尾 ]）——放中间时其后
# 的 & < > 会被 glibc 正则解析器误认，整条 grep 直接失配（R6 实测）；
# 新分隔符一律加在 # 之后、[ 之前。
# A-R5-NEW-02：预检须看见变量化镜像引用（${IMAGE}@… / $IMAGE@…）
# 与行首裸 @sha256: token。变量化引用畸形（长度/scheme 错）照常
# exit 1 点名，长度正确者放行到收集、再按“无法核对” exit 2 处理；
# 行首裸 @sha256: 后跟 hex 即处理（长度正确也报“缺少镜像名”），
# 后无 hex（如注释里孤立的 @sha256: 字面，panel_install.sh:258）
# 继续排除——裸分支要求冒号后至少一位 hex。裸 hex 须 ≥32 位且
# 非 40 位（40 位是 uses: 的 git SHA，不是 digest）。
# A-R6-NEW-01：变量分支允许 ${VAR 后跟参数展开运算符直至 }（:- / - /
# :? / := / :+ / # / % 等）以及 $(…) 命令替换；长度正确者走现有
# return 4 路径，长度错误者仍 exit 1 点名位数。嵌套展开（如
# ${IMAGE:-${DEFAULT}}）与嵌套命令替换不在模式内，会落到裸 @ 分支
# 的“缺少镜像名”——该形态在被扫文件里无现实写法，暂不覆盖。
# A-R6-NEW-02：裸 @ 分支只认行首（可缩进）或紧贴非空白字符的 @——
# 散文提及（空格后的 @，如 note @sha256:<64> here）不再命中；行首
# 分支吞进的前导空白与紧贴分支吞进的前置字符（如 =@… 的 =）由循环
# 剥掉后再走分支判定。
# A-R9-NEW-03：行中空格分隔的 @ 不再一律放过——跟在 FROM / image:
# 关键字后的 @ 是 pin 语境（FROM @sha256:<64>、FROM alpine
# @sha256:<64>、image: postgres @sha256:<64>），关键字感知分支点名
# “缺少镜像名”，混合文件里也不再静默跳过；无关键字的散文提及
# （note @sha256:<64> here）仍排除——两者用局部模式无法区分，
# 关键字是唯一的区分信号。关键字分支只认 @ 前至少一个空白分隔
# （≥1 个空白，含 Tab 与多空格；FROM @ / FROM <任意词数> @ / image: <词> @），
# 紧贴 @ 的合法 pin
# （alpine:3.22@sha256:…）不受影响；裸 hex 形态（FROM @<64 位>）
# 同口径处理，40 位 git SHA 仍排除。
# A-R10-NEW-02：关键字全字母大小写不敏感（IMAGE: 与 FROM 同口径，
# 此前 image: 只认首字母大小写）；FROM / image: 与 @ 之间最多允许
# 两个词（FROM a b @…），此前只允许至多一个词。
# A-R11-NEW-01：关键字与 @ 之间词数不限（FROM a b c @…、IMAGE: a b c @…
# 同口径点名）——{0,2} 上界仍漏 ≥3 词，改走“关键字后任意词数”。---
malformed=0
while IFS= read -r hit; do
  # hit 形如 path:line:[image[:tag]]@sha256:<hex> / @<hex>，或
  # ${IMAGE}@… / $IMAGE@…，或行首裸 @sha256:<hex> / @<hex>；path 是
  # 临时剥离文件（STRIP_DIR/<FILES 下标>），据下标映射回原文件再点名。
  _tmp="${hit%%:*}"
  file="${FILES[${_tmp##*/}]}"
  rest="${hit#*:}"
  lineno="${rest%%:*}"
  tok="${rest#*:}"
  # A-R6-NEW-02：裸 @ 分支的匹配可能含行首缩进空白（行首分支）或
  # 一个紧贴的前置字符（紧贴分支，如 =@…、!@…），点名前先剥掉，还原
  # 为以 @ 开头的 token；字母数字开头的 token 是分支 3 的合法镜像名
  # （如 a@…），绝不在此剥——只剥非字母数字的前置字符。
  tok="${tok#"${tok%%[![:space:]]*}"}"
  if [[ "${tok}" =~ ^[^A-Za-z0-9@]@ ]]; then
    tok="${tok:1}"
  fi
  reason=""
  # A-R9-NEW-03：关键字语境下的空格分隔裸 @（FROM @ / FROM <任意词数> @ /
  # image: <词> @；A-R10-NEW-02：IMAGE: 全大写；A-R11-NEW-01：FROM 与 @ 之间
  # 词数不限）——必须是链的第一个分支：分支 2 会把
  # ^.*@sha256:<64>$ 当有效 pin 放行，关键字 tok 绝不能落到那里。
  # 关键字后的 @ 缺镜像名（sha256: 形态）或缺 sha256: 前缀（裸
  # hex 形态）；40 位 git SHA 不报错，落到链尾自然放过。
  if [[ "${tok}" =~ (^|[[:space:]])([Ff][Rr][Oo][Mm]|[Ii][Mm][Aa][Gg][Ee]:)[[:space:]]+([^[:space:]#]+[[:space:]]+)*@ ]]; then
    if [[ "${tok}" =~ @[Ss][Hh][Aa]256: ]]; then
      reason="缺少镜像名：须写 <image>[:tag]@sha256:<64 位 hex>"
    elif [[ "${tok}" =~ @([0-9a-fA-F]{32,})$ ]]; then
      hex="${BASH_REMATCH[1]}"
      if [[ "${#hex}" -ne 40 ]]; then
        reason="缺少 sha256: 前缀：须写 @sha256:<64 位 hex>"
      fi
    fi
  elif [[ "${tok}" =~ ^@sha256:[0-9a-fA-F]{64}$ ]]; then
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
done < <(grep -rHnoE '\${[A-Za-z_][A-Za-z0-9_]*[^}]*}(:[A-Za-z0-9._-]+)?@[Ss][Hh][Aa]256:?[0-9a-fA-F]*[^][:space:]"'\''`,(){}#;&|<>[]*|\$[A-Za-z_][A-Za-z0-9_]*(:[A-Za-z0-9._-]+)?@[Ss][Hh][Aa]256:?[0-9a-fA-F]*[^][:space:]"'\''`,(){}#;&|<>[]*|\$\([^)]*\)(:[A-Za-z0-9._-]+)?@[Ss][Hh][Aa]256:?[0-9a-fA-F]*[^][:space:]"'\''`,(){}#;&|<>[]*|[A-Za-z0-9][A-Za-z0-9._/:-]*@[Ss][Hh][Aa]256:?[0-9a-fA-F]*[^][:space:]"'\''`,(){}#;&|<>[]*|^[[:space:]]*@[Ss][Hh][Aa]256:?[0-9a-fA-F]+[^][:space:]"'\''`,(){}#;&|<>[]*|[^[:space:]]@[Ss][Hh][Aa]256:?[0-9a-fA-F]+[^][:space:]"'\''`,(){}#;&|<>[]*|\${[A-Za-z_][A-Za-z0-9_]*[^}]*}@[0-9a-fA-F]{32,}|\$[A-Za-z_][A-Za-z0-9_]*@[0-9a-fA-F]{32,}|\$\([^)]*\)@[0-9a-fA-F]{32,}|[A-Za-z0-9][A-Za-z0-9._/:-]*@[0-9a-fA-F]{32,}|^[[:space:]]*@[0-9a-fA-F]{32,}|[^[:space:]]@[0-9a-fA-F]{32,}|([Ff][Rr][Oo][Mm]|[Ii][Mm][Aa][Gg][Ee]:)[[:space:]]+([^[:space:]#]+[[:space:]]+)*@[Ss][Hh][Aa]256:?[0-9a-fA-F]*[^][:space:]"'\''`,(){}#;&|<>[]*|([Ff][Rr][Oo][Mm]|[Ii][Mm][Aa][Gg][Ee]:)[[:space:]]+([^[:space:]#]+[[:space:]]+)*@[0-9a-fA-F]{32,}' "${STRIPPED_FILES[@]}" || true)
if [[ "${malformed}" -ne 0 ]]; then
  exit 1
fi

# --- 收集 pin：image[:tag] -> digest，及出处（文件:行）---
declare -A PIN_DIGEST=()   # "image[:tag]" -> digest（已转小写）
declare -A PIN_WHERE=()    # "image[:tag]" -> "file:line, ..."
conflict=0
while IFS= read -r hit; do
  # hit 形如 path:line:[host[:port]/]image[:tag]@sha256:hex；path 是
  # 临时剥离文件（STRIP_DIR/<FILES 下标>），据下标映射回原文件。
  _tmp="${hit%%:*}"
  file="${FILES[${_tmp##*/}]}"
  rest="${hit#*:}"
  lineno="${rest%%:*}"
  ref="${rest#*:}"
  image_tag="${ref%@*}"
  digest="${ref##*@}"
  # A-R5-NEW-01：收集正则右边界改为合法分隔符白名单
  # （[][:space:]"'`,(){}#;&|<>[] 或行尾）——64 位 hex 后紧跟 _ . - : /
  # 等尾巴的 pin 不再被收集报 fresh；预检已先行 exit 1，此处
  # 是纵深防御（即使预检被绕过，带尾巴的 pin 也只会被跳过而非
  # 报 fresh）。A-R6-NEW-03：右边界白名单加 shell 分隔符 ; & | < >。
  # A-R5-NEW-02：收集须看见变量化镜像引用
  # （${IMAGE}@… / $IMAGE@…），长度正确者进核对流程再按“无法
  # 核对”拒绝；行首裸 @sha256: 不收集（预检已 exit 1 点名）。
  # A-R6-NEW-01：变量分支增加参数展开（${VAR<运算符>…}，直至 }）
  # 与命令替换 $(…) 形态；A-R6-NEW-02：收集只扫剥离注释后的临时
  # 文件，注释 pin 不进收集。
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
# upstream_digest 按“无法核对”拒绝（return 4）。A-R6-NEW-01：
# 变量分支增加参数展开（${VAR…}，[^}]* 直至 }）与命令替换 $(…)
# 形态，长度正确者同样走 return 4。A-R6-NEW-03：右边界白名单加
# shell 分隔符 ; & | < >；= ! ? * ~ 仍不在白名单内，维持拒绝。
done < <(grep -rHnoE '((\${[A-Za-z_][A-Za-z0-9_]*[^}]*}|\$[A-Za-z_][A-Za-z0-9_]*|\$\([^)]*\))(:[A-Za-z0-9._-]+)?|([A-Za-z0-9][A-Za-z0-9._-]*(:[0-9]+)?/)?[A-Za-z0-9][A-Za-z0-9._/-]*(:[A-Za-z0-9._-]+)?)@sha256:[0-9a-fA-F]{64}([][:space:]"'\''`,(){}#;&|<>[]|$)' "${STRIPPED_FILES[@]}" || true)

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
  # A-R6-NEW-01：带参数展开（${IMAGE:-alpine} 等）与命令替换
  # （$(get_image)）的引用同样含 $，走同一 case 分支。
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
# A-R7-NEW-01：键逐行读，绝不做单词拆分——变量化镜像引用里可含空格
# （如 $(get_image alpine)、${IMAGE:-foo bar}），for ... in $(...)
# 会把一个键拆成多词，随后在 set -u 下对不存在的键报 unbound
# variable、整轮零 verdict。while read 逐行读 sort 后的键，键原样
# 进下标；含空格的引用仍由 upstream_digest 按“无法核对” exit 2
# 点名，不崩溃。
while IFS= read -r image_tag; do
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
done < <(printf '%s\n' "${!PIN_DIGEST[@]}" | sort)

if [[ "${unchecked}" -ne 0 ]]; then
  exit 2
fi
if [[ "${stale}" -ne 0 ]]; then
  exit 1
fi
echo "全部 ${#PIN_DIGEST[@]} 类镜像 digest pin 新鲜"
exit 0
