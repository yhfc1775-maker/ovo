#!/usr/bin/env bash
# check-doc-consistency.sh — 文档与代码一致性只读检查（审计 B1 批引入）。
#
# 覆盖：
#   2. skills/ovo-api 接口清单 vs handler.go＋router.go 路由集 diff（整域缺失即失败）
#   3. 技能包版本字面量三处一致（SKILL.md / package.json / doc/ai-skill.md 发布示例）
#   24. F1-N2 回归测试在场门（R2-R4 G-R4-03）：test-install-scripts-
#      proxy.sh 须含 report_compose_up_failure 双分支回归测试且已
#      在文件末尾的执行清单里注册——测试被删或漏注册即红（CI
#      install-scripts job 跑本文件，测试本身即执行面）。
#   25. S05 前端计量默认门（D-R7-01 常设门）：转跑
#      scripts/check-hist-metering.sh——新建入站表单 emptyForm 须默认
#      ssSubscriptionUsers=false（原地计量显式 opt-in）且 toPayload 须
#      按 SS＋Xray/sing-box 适格性设防（伴生时代的 meteringEnabled 默
#      认开门已随伴生退役）；本门此前全仓无接线，在此转跑才有 CI 执行点。
#   8. 超时预算登记表 vs 产品代码（R8 T-GATE 常设门：转跑
#      scripts/check-timeout-budgets.sh，前端超时/服务端放宽/后端界三层
#      与 doc/audit/timeout-budgets.tsv 逐格对账，漂移点名失败）。
#   8b. nginx 代理超时 vs 服务端写截止（N06 常设门：转跑
#      scripts/check-nginx-timeouts.py，25 路按 nginx 最长匹配逐路
#      对账，服务端值取自 write_deadline.go / gh_mirror.go 具名常量）。
#   9. 安装脚本打印的文档站链接 vs doc 路由表（X05-001 常设门：
#      panel_install.sh / install.sh 中本站 github.io 链接逐个按
#      doc 结构 + cleanUrls 规则映射，映射不到即失败——成功提示曾
#      打印 guide.html，该地址在 cleanUrls 下必然 404）。
#   10. 易漂移计数对账（X05-OPT-01 / R3-K11 常设门）：文档与注释中写死的
#      TestPostgres* 用例数、go-gost/x 有/无测试包数，须以方括号标记
#      [K11-COUNT:<键>=<数字>] 声明（标记藏于 HTML/YAML 注释内、渲染
#      不可见），本门机械实数与声称值对账，不符即失败。新机制合入若
#      新增同类写死计数，必须改用标记形态并在本门登记对账键；裸数字
#      计数无机械门可守，只能靠审计枚举人工复扫（立此规矩防 K10 式
#      「新增 4 个 PG 契约用例、文档仍写 6 个」的静默漂移复发）。
#      x 包计数需 go 工具链（go list）：CI 的 frontend job 跑本门时
#      GitHub 托管镜像自带 go；本地无 go 时该子项以 PENDING 显式报告
#      未核（不计失败、不得静默跳过）。TestPostgres 子项自修复轮 7
#      起同理由 doc-extract 按编译集（go/ast＋构建约束）统计，无
#      go 时同样 PENDING 未核（R7-27；此前为纯 grep 恒硬核）。
#   11. panel_install.sh SCRIPT_VERSION 字面量门（L2-30 常设门）：
#      self_update_check 以 SCRIPT_VERSION 相等为「无更新」短路，字
#      面量缺失/重复/格式漂移会让脚本自更新静默失效。硬核：定义恰
#      一处、格式 YYYYMMDD.NN 定宽、日期段为合法年月日。install.sh
#      无此概念（版本跟随 PINNED_VERSION），不在本门。
#   12. 私网段集常设门（R8-004 / R8-022）：转跑
#       scripts/check-private-ranges.sh，私网拦截正本段集两处拷贝
#       逐段一致才算通过。
#   13. 站内锚点对账门（R8-L7-02 常设门）：VitePress 构建不校验锚点，
#      链接 slug 写错时页面可达但落不到节。转跑
#      scripts/check-doc-anchors.mjs：机械复算 doc 全部标题 id 集，
#      与全部站内链接的目标锚点逐条对账，差集非空即失败。需 node
#      运行时；无 node 时以 PENDING 显式报告未核（不计失败、不得
#      静默跳过），判定本身不变。
#   14. 前端 check 全集（A-F-01 常设门）：转跑
#      vite-frontend/scripts/run-checks.mjs——机械枚举
#      vite-frontend/scripts/check-*.mjs 全集逐个执行（纯 ENC 预设、
#      敏感键、质量历史条、toPayload 设防、隧道质量开关、路由三清
#      单、文字对比度），任一红即本门红。此前前端 check 无统一入
#      口、门禁清单只跑仓库根 scripts/，check-pure-enc-preset 在集
#      成树上红而无人看见，故立此转跑项；无 node 时以 PENDING 显
#      式报告未核（不计失败、不得静默跳过），判定本身不变。前端
#      check 需 vite-frontend 的 node_modules（typescript）：CI 前
#      端 job 先 pnpm install 再跑本门，本地未装依赖时子脚本会以
#      非零码失败并点名，按其输出先装依赖再复跑。
#   15. 迁移预处理字面量对账门（RR-LIVE-01 常设门）：panel_install.sh
#      迁移预处理在副本上删的函数索引名与 schema_migration 版本字
#      面量，必须与后端 migration_k10_v5.go 的常量
#      usernameFoldIndexName / migrationK10V5Version 逐字一致——任
#      一侧改名而另一侧未跟，预处理会删错/漏删：漏删索引 pgloader
#      仍 KABOOM、漏删版本记录则 PG 侧函数索引静默缺失。
#   16. 技能包示例面对账门（R1-11-01 常设门）：§2 只核端点路径存
#      在性，示例里写错方法/虚构配置键时旧门全绿。本项两面：
#      (a) 技能包文档中的方法声明（标题行、`**Method:**` 行、
#      内联代码 `METHOD /api/v1/…`、curl `-X` 行）必须落入该路由
#      handler 的接受方法集——方法集由 doc-extract routemethods
#      按 AST 机械推导（守卫/switch/无语句=ANY），不许手抄清单；
#      参数化文档路径按最长已注册尾斜杠前缀路由归属。(b)
#      references/config.md 中呈现的配置键（反引号蛇形标识 + JSON
#      示例键）除信封白名单外必须全部 ∈ doc-extract configkeys
#      给出的 config_policy 分类键并集——虚构键（如旧文档的
#      site_name）即红。无 go 时两面同 §10 口径 PENDING 显式未核。
#   26. 技能包例文形态门（E-05-NEW-1/2 常设门）：tunnels.md
#      tunnel/create 例文的 inNodeId/outNodeId 须为含 nodeId 的对象
#      （裸数字会被后端 asMapSlice 静默丢弃致“入口不能为空”，面板
#      B live 复现）；forwards.md forward/create 例文不得含 speedId
#      （普通用户在场即拒，面板 B live 复现），字段表须标 admin-only。
#   27. 内核视图字段对齐门（E-02 常设门）：后端 kernelView 新增字段
#      须同步前端 KernelApiItem 类型与一处渲染点——companionSplitNote
#      三侧同在，后端加字段而前端无类型／无渲染即红。
#   29. 请求体例文地址门（R4D-01 常设门）：forward/create 类请求体
#      例文与 ai-skill.md 对话例的 remoteAddr／目标地址不得为私网
#      地址（普通用户照抄即 403 "resolves to internal IP"）；auth.md
#      的 list 响应回显（R4D-02 已裁定非问题）排除在外。
#   30. 改密请求体对齐门（R18-A5-01 常设门）：auth.md 的
#      updatePassword 请求体例文键集合须与后端 changePasswordRequest
#      的 json tag 集合一致（旧例文的 oldPassword 键后端根本不读，
#      缺 3 个必填字段，照抄即报“新用户名不能为空”）；skills 内不
#      得再出现 oldPassword。
#   31. 迁移镜像 digest 钉选门（R18-A2-02 常设门）：panel_install.sh
#      内全部 docker run 镜像引用必须带 digest——字面形态须含
#      @sha256:，或引用 OVO_MIGRATE_*_IMAGE 常量（常量定义本身须
#      为含 @sha256: 的钉选值）；任一 docker run 行不满足即红。
#   32. 安装预检回归测试在场门（R18-A2-06 常设门）：2.1.18 共存
#      改造交付的预检函数组（panel_preflight_install_conflicts
#      及其 5 个探活/点名/选口助手）须在 test-install-scripts-
#      proxy.sh 中有非注释行按词引用——新增 panel_* 函数须有同
#      名测试引用，防再次漏测。只守本函数组：全仓 panel_* 函数
#      的通用门会把历史上大量无测试的助手一并判红，不属本项范围。
#   33. v6 判别锚对账门（R18-A2-11 常设门）：panel_install.sh
#      以 fd00:dead:beef 字面量判别部署是否 v6 世代，该锚须与
#      docker-compose-v6.yml 的 IPv6 子网前缀逐字一致；模板改
#      子网后存量 v6 部署更新时会误判为 v4、下载错世代 compose。
#   36. 裸管道安装指导语门（A-NEW-01 常设门）：panel_install.sh /
#      install.sh / doc / skills 不得出现未经校验的 curl|sh /
#      curl|bash（及 wget 同型）安装指导——用户最可能照抄的恰是
#      安装失败时打印的手动命令，旧提示直接教 curl -fsSL
#      https://get.docker.com | sh，与 F-050「下载→pin 校验→通
#      过才执行」立场自相矛盾。下载后校验再执行本地文件的写法
#      （| sha256sum -c - && sh /tmp/...）不在此限；shell 注释行
#      （F-050 对旧实现的说明、A3-05 的管道执行注记）只描述旧实
#      现、不是教用户跑，排除在外。
#
# 退出码：0 = 全部硬检查通过；1 = 存在不一致。只读，不修改任何文件。
set -u
cd "$(dirname "$0")/.." || exit 2

FAIL=0
note_fail() { echo "FAIL: $*"; FAIL=1; }
note_ok()   { echo "OK:   $*"; }
note_pend() { echo "PENDING(known, F-064): $*"; }

# 提取助手 doc-extract（修复轮 7，R7-27 / G-C4-10 机制处置）：
# §1 前提、§7 事件集、§10(a) 计数原以 awk 词法剥注释（go_strip）
# ＋grep 提取——剥离器保留原始字符串内容、文件枚举不认构建约
# 束，原始字符串里的声明形文本与 //go:build ignore 文件的文本
# 都能冒充编译集成员（把真实常量/函数搬进原始字符串、调用点改
# 字面量，集合与计数不变而真身已漂移）。本轮改走真解析器：
# scripts/doc-extract.go 以 go/ast 取声明、go/build 按构建约束
# 定文件集（即编译集本身）。无 go 工具链时三项以 PENDING 显式
# 报告未核（口径与 §10(b)/§12/§14 一致，不计失败、不得静默跳
# 过）；go 在场但助手构建失败属门禁自身缺陷，按前提失效硬红。
# go_strip 随三处提取面迁毕一并退役。
DOC_EXTRACT=""
EXTRACT_TMP=""
if command -v go >/dev/null 2>&1; then
  EXTRACT_TMP="$(mktemp -d)"
  trap 'rm -rf "$EXTRACT_TMP"' EXIT
  if go build -o "$EXTRACT_TMP/doc-extract" scripts/doc-extract.go 2>/dev/null; then
    DOC_EXTRACT="$EXTRACT_TMP/doc-extract"
  fi
fi

# sh_strip_comments：shell 词法剥注释（awk 状态机：单引号、双引
# 号、反斜杠转义；# 仅在词首——行首或空白/分隔符之后——起注
# 释）。供 §4 菜单提取：注释掉的 echo 行整体消失、与删除同效
# （修复轮 7，R7-08 / G-C4-02：§4 是轮 6 迁移时的枚举漏项，
# 当时只迁了 §1/§7/§10(a) 的 Go 面、本节 shell 面未迁）。
sh_strip_comments() {
  awk '
    BEGIN { sq = sprintf("%c", 39) }
    {
      line = $0; out = ""; n = length(line); st = 0
      for (i = 1; i <= n; i++) {
        c = substr(line, i, 1); nx = substr(line, i + 1, 1)
        if (st == 0) {
          if (c == "#") {
            prev = (i == 1) ? " " : substr(line, i - 1, 1)
            if (prev ~ /[[:space:];|&()]/) break
            out = out c
          } else if (c == sq) { st = 1; out = out c }
          else if (c == "\"") { st = 2; out = out c }
          else if (c == "\\") { out = out c nx; i++ }
          else out = out c
        } else if (st == 1) {
          out = out c
          if (c == sq) st = 0
        } else if (st == 2) {
          out = out c
          if (c == "\\") { out = out nx; i++ }
          else if (c == "\"") st = 0
        }
      }
      print out
    }'
}

# ── 2. 技能包接口覆盖：注册面全部 /api/v1 路由必须在技能包或 ai-skill.md 中被引用
HANDLER="go-backend/internal/http/handler/handler.go"
ROUTER="go-backend/internal/http/router.go"
GH_MIRROR_GO="go-backend/internal/http/handler/gh_mirror.go"
# 路由提取四路并集：
#  (a) 逐行字面量 mux.HandleFunc("/api/v1/...", ...)——handler.go 与
#      router.go 两文件同扫（AG-04 起扩面：此前只扫 handler.go，
#      router.go 若新增 /api/v1 注册，AST 分类普查会强制其分类、
#      本门却不红，技能覆盖完备性靠约定兜底；router.go 现有注册
#      仅 /system-info 一条 mux.Handle，非 /api/v1 不入集）；
#  (a2) router.go 的 mux.Handle("...", ...) 字面量同理（与分类普查
#      的 .Handle/.HandleFunc 双算口径对齐）；
#  (b) 路由表清单行 {"/api/v1/...", h.<fn>}——B14-002 起备份端点改由同一
#      清单循环注册，逐行字面量提取识别不到表行（Phase E 补齐此路）；
#  (c) 表行派生的双前缀别名：循环体对每个表行另注册 "/api/v1"+path，
#      与表行同源派生——删一行则规范路径与其别名同时从路由集消失，
#      门禁两侧（未覆盖/幽灵）都应点名报红。
# 残余依赖（AG-04 明示）：本门是文本提取，只认字面量形态；注册面
# 之所以不会绕开本门，是因为 AST 分类普查（route_classification_
# test.go）以文件清扫＋非字面量白名单逐一相等守住「注册只许出现
# 在 handler.go/router.go 且必须字面量」——若将来有人放宽那道门
# 的注册面规则，必须同步扩本门提取面，否则技能覆盖会静默漏检。
table_routes=$(grep -oP '\{\s*"\K/api/v1/[^"]+(?="\s*,\s*h\.)' "$HANDLER" | sort -u)
routes=$( { grep -oP 'mux\.HandleFunc\("\K[^"]+' "$HANDLER";
            grep -oP 'mux\.HandleFunc\("\K[^"]+' "$ROUTER";
            grep -oP 'mux\.Handle\("\K[^"]+' "$ROUTER";
            echo "$table_routes";
            echo "$table_routes" | grep . | sed 's|^|/api/v1|';
            grep -oP 'ghMirrorPath\s*=\s*"\K[^"]+' "$GH_MIRROR_GO"; } | grep '^/api/v1/' | sort -u )
refs=$(grep -rhoP '/api/v1/[a-zA-Z0-9/_-]+' skills/ovo-api/ doc/ai-skill.md | sort -u)
missing=$(comm -23 <(echo "$routes") <(echo "$refs"))
if [ -n "$missing" ]; then
  n=$(echo "$missing" | wc -l)
  note_fail "技能包未覆盖 $n 条路由："
  echo "$missing" | sed 's/^/    - /'
else
  note_ok "技能包覆盖 handler.go＋router.go 全部 $(echo "$routes" | wc -l) 条 /api/v1 路由"
fi
# 反向：技能包不得引用不存在的路由（幽灵接口）
ghost=$(comm -13 <(echo "$routes") <(echo "$refs"))
if [ -n "$ghost" ]; then
  note_fail "技能包引用了不存在的路由："
  echo "$ghost" | sed 's/^/    - /'
fi

# ── 3. 技能包版本三处一致（SKILL.md / package.json / ai-skill.md 发布示例 tag）
v_skill=$(grep -oP 'version:\s*"\K[^"]+' skills/ovo-api/SKILL.md | head -1)
v_pkg=$(grep -oP '"version":\s*"\K[^"]+' skills/ovo-api/package.json | head -1)
v_example=$(grep -oP 'git tag \K[0-9][0-9.]*' doc/ai-skill.md | head -1)
if [ -n "$v_skill" ] && [ "$v_skill" = "$v_pkg" ] && [ "$v_skill" = "$v_example" ]; then
  note_ok "技能包版本三处一致：$v_skill"
else
  note_fail "技能包版本不一致：SKILL.md=$v_skill package.json=$v_pkg ai-skill.md示例=$v_example"
fi

# ── 8. 超时预算常设门（R8 T-GATE）：转跑 check-timeout-budgets.sh
# R5-D-01：该脚本 exit 2 为前提失效（/tmp 容量、node/typescript
# 缺失等），不是预算不一致——须按 exit 码分流：exit 2 报
# PENDING 未核、不计 FAIL；仅 exit 1（漂移/缺格）才报 FAIL。
# 此前不分 exit 码一律 note_fail，btrfs 上 inode 前置恒 exit 2
# 致全套 doc 门在磁盘 TMPDIR 下恒 FAIL。
bash scripts/check-timeout-budgets.sh > /tmp/.timeout-budgets.out 2>&1
tb_rc=$?
if [ "$tb_rc" -eq 0 ]; then
  note_ok "超时预算登记表与产品代码逐格一致（$(grep -oP 'timeout-budgets: \K[0-9]+' /tmp/.timeout-budgets.out) 格）"
elif [ "$tb_rc" -eq 2 ]; then
  echo "PENDING: 超时预算门前提失效（exit 2），预算一致性未核：$(grep -m1 '^FAIL: 前提失效' /tmp/.timeout-budgets.out | sed 's/^FAIL: 前提失效，//')；请按明细处理前提后复跑，不计 FAIL"
  sed 's/^/    /' /tmp/.timeout-budgets.out
else
  note_fail "超时预算登记表与产品代码不一致（明细见下）"
  sed 's/^/    /' /tmp/.timeout-budgets.out
fi
rm -f /tmp/.timeout-budgets.out

# ── 8b. nginx 代理超时与服务端写截止对账（N06，AUDIT-HIST L7）：
# 转跑 check-nginx-timeouts.py（25 路：N06 失配 13 条＋已对齐 12 条
# 回归网）。服务端值取自 write_deadline.go / gh_mirror.go 具名常量，
# 代理值按 nginx 最长匹配取 location 的 proxy 超时。
if python3 scripts/check-nginx-timeouts.py > /tmp/.nginx-timeouts.out 2>&1; then
  note_ok "nginx 代理超时与服务端写截止逐路对齐（$(grep -oP 'nginx-timeouts: OK \(\K[0-9]+' /tmp/.nginx-timeouts.out) 路）"
else
  note_fail "nginx 代理超时与服务端写截止失配（明细见下）"
  sed 's/^/    /' /tmp/.nginx-timeouts.out
fi
rm -f /tmp/.nginx-timeouts.out

# ── 9. 脚本文档站链接须命中 doc 路由表（X05-001）
# 路由映射规则（cleanUrls=true、base=/ovo/）：站点根 → doc/index.md；
# 路径 <p> → doc/<p>.md 或 doc/<p>/index.md；doc/public 下同名静态文件亦可。
# 映射不到即 404（如旧值 guide.html：doc 下无 guide.md、亦无同名静态文件）。
site_urls=$(grep -hoP 'https://yhfc1775-maker\.github\.io/ovo[^"'\'' ]*' panel_install.sh install.sh | sort -u)
if [ -z "$site_urls" ]; then
  note_fail "安装脚本中未找到文档站链接（检查前提失效，请人工复核）"
else
  bad_urls=""
  while IFS= read -r u; do
    rel=${u#https://yhfc1775-maker.github.io/ovo}
    rel=${rel#/}
    rel=${rel%/}
    if [ -z "$rel" ]; then
      [ -f doc/index.md ] || bad_urls="$bad_urls $u"
    elif [ -f "doc/public/$rel" ] || [ -f "doc/$rel.md" ] || [ -f "doc/$rel/index.md" ]; then
      :
    else
      bad_urls="$bad_urls $u"
    fi
  done <<SITEEOF
$site_urls
SITEEOF
  if [ -n "$bad_urls" ]; then
    note_fail "安装脚本打印的文档站链接无法映射到 doc 路由（线上将 404）：$bad_urls"
  else
    note_ok "安装脚本文档站链接全部命中 doc 路由表（$(echo "$site_urls" | wc -l) 条）"
  fi
fi

# ── 10. 易漂移计数对账（X05-OPT-01 / R3-K11）：TestPostgres* 用例数 + x 包计数
# 声称值只认 [K11-COUNT:<键>=<数字>] 标记（可多处声明，各处须彼此一致且等于实数）。
# (a) TestPostgres* 契约用例数：文档声称 vs tests/contract 的 func TestPostgres* 实数。
# 计数由 doc-extract 按编译集统计（R7-27：go/ast 数顶层 FuncDecl、
# go/build 按构建约束定文件集；注释掉的测试函数、原始字符串里
# 的函数形文本、构建排除文件均不计入——R6-C4-13 的注释口径并
# 入编译集口径）。自修复轮 9（R9-26）起递归子目录包，与
# go test ./... 的执行面一致（testdata 与 _/. 前缀目录两面同
# 跳过）。无 go 时 PENDING 未核（口径同 §10(b)）。
tp_actual=""
if [ -n "$DOC_EXTRACT" ]; then
  tp_actual=$("$DOC_EXTRACT" testfns go-backend/tests/contract TestPostgres 2>/dev/null | tr -d ' ')
elif command -v go >/dev/null 2>&1; then
  note_fail "计数对账前提失效：doc-extract 助手构建失败，TestPostgres* 用例数未核"
else
  echo "PENDING: 计数对账 TestPostgres* 子项未核（当前环境无 go 工具链，用例数需编译集提取）；请在装有 Go 的环境复跑本门"
fi
tp_claims=$(grep -rhoP '\[K11-COUNT:testpostgres=\K[0-9]+' AGENTS.md 2>/dev/null | sort -u)
if [ -z "$DOC_EXTRACT" ]; then
  : # 未核处置已在上方按环境分流报告（PENDING 或构建失败硬红）。
elif [ -z "$tp_actual" ] || [ "$tp_actual" = "0" ]; then
  note_fail "计数对账前提失效：go-backend/tests/contract 未数到 TestPostgres* 用例"
elif [ -z "$tp_claims" ]; then
  note_fail "计数对账：AGENTS.md 未声明 [K11-COUNT:testpostgres=N] 标记（实数 $tp_actual，裸数字计数不受门守）"
elif [ "$tp_claims" != "$tp_actual" ]; then
  note_fail "计数对账：TestPostgres* 文档声称「$(echo "$tp_claims" | tr '\n' ' ')」≠ 实数 $tp_actual（doc-extract 编译集统计 go-backend/tests/contract）"
else
  note_ok "计数对账：TestPostgres* 用例数文档声称与实数一致（$tp_actual）"
fi
# (b) go-gost/x 包计数：ci-build.yml 注释声称 vs go list 实数（TestGoFiles+XTestGoFiles）。
if command -v go >/dev/null 2>&1; then
  x_total=$(cd go-gost/x && go list ./... 2>/dev/null | wc -l | tr -d ' ')
  x_tested=$(cd go-gost/x && go list -f '{{if or .TestGoFiles .XTestGoFiles}}1{{end}}' ./... 2>/dev/null | grep -c 1 | tr -d ' ')
  if [ -z "$x_total" ] || [ "$x_total" = "0" ]; then
    note_fail "计数对账前提失效：go list 无法枚举 go-gost/x 包"
  else
    x_untested=$((x_total - x_tested))
    x_claims_t=$(grep -hoP '\[K11-COUNT:x-tested=\K[0-9]+' .github/workflows/ci-build.yml | sort -u)
    x_claims_u=$(grep -hoP '\[K11-COUNT:x-untested=\K[0-9]+' .github/workflows/ci-build.yml | sort -u)
    if [ -z "$x_claims_t" ] || [ -z "$x_claims_u" ]; then
      note_fail "计数对账：ci-build.yml 未声明 [K11-COUNT:x-tested/x-untested=N] 标记（实数 有测试 $x_tested / 无测试 $x_untested / 共 $x_total）"
    elif [ "$x_claims_t" = "$x_tested" ] && [ "$x_claims_u" = "$x_untested" ]; then
      note_ok "计数对账：x 模块包计数与 go list 实数一致（有测试 $x_tested / 无测试 $x_untested / 共 $x_total）"
    else
      note_fail "计数对账：x 包计数声称 tested=${x_claims_t} untested=${x_claims_u} ≠ 实数 tested=$x_tested untested=$x_untested（共 $x_total）"
    fi
  fi
else
  note_pend "计数对账：当前环境无 go 工具链，x 模块包计数未核（TestPostgres 子项已在 (a) 处单独 PENDING）；请在装有 Go 的环境复跑本门"
fi

# ── 11. panel_install.sh SCRIPT_VERSION 字面量门（L2-30）
# 提取口径与 check-script-version-bump.sh 的 stamp_at 统一
# （RR4-C6-I01）：认 ^SCRIPT_VERSION= 前缀行、值剥可选双引号。
# 旧口径本项只数带引号行、无引号的第二行不入计数，而 bump 门
# 把它当印记行处理——两门盲区互补，第二定义可双双逃逸；统一
# 后任何第二行 SCRIPT_VERSION= 定义（带不带引号）都使计数为 2。
sv_count=$(grep -c '^SCRIPT_VERSION=' panel_install.sh)
sv_value=$(grep -m1 '^SCRIPT_VERSION=' panel_install.sh | sed 's/^SCRIPT_VERSION=//; s/^"//; s/"$//')
if [ "$sv_count" != "1" ]; then
  note_fail "SCRIPT_VERSION 门：panel_install.sh 中定义应恰一处，实数 $sv_count"
elif ! printf '%s' "$sv_value" | grep -qE '^[0-9]{8}\.[0-9]{2}$'; then
  note_fail "SCRIPT_VERSION 门：字面量格式须为 YYYYMMDD.NN 定宽，实际「$sv_value」"
else
  sv_y=$(printf '%s' "$sv_value" | cut -c1-4)
  sv_m=$(printf '%s' "$sv_value" | cut -c5-6)
  sv_d=$(printf '%s' "$sv_value" | cut -c7-8)
  if ! date -d "2000-01-01" >/dev/null 2>&1; then
    # BSD date 等不支持 GNU -d 的环境无从判定日期合法性：按本脚本
    # 惯例（同上计数对账项）降级 PENDING，不硬失败；判定本身不变，
    # 请在装有 GNU date 的环境复跑本门。
    note_pend "SCRIPT_VERSION 门：当前环境 date 不支持 -d，日期合法性未核（$sv_value）；请在装有 GNU date 的环境复跑本门"
  elif date -d "$sv_y-$sv_m-$sv_d" >/dev/null 2>&1; then
    note_ok "SCRIPT_VERSION 门：panel_install.sh 字面量格式合法（$sv_value，恰一处）"
  else
    note_fail "SCRIPT_VERSION 门：日期段不是合法年月日（$sv_value）"
  fi
fi

# ── 12. 私网段集常设门（R8-004 / R8-022）：转跑 check-private-ranges.sh
if bash scripts/check-private-ranges.sh > /tmp/.private-ranges.out 2>&1; then
  note_ok "私网拦截正本段集两处拷贝逐段一致（$(grep -oP 'private-ranges: \K[0-9]+' /tmp/.private-ranges.out) 段）"
else
  note_fail "私网拦截正本段集两处拷贝不一致（明细见下）"
  sed 's/^/    /' /tmp/.private-ranges.out
fi
rm -f /tmp/.private-ranges.out

# ── 13. 站内锚点对账（R8-L7-02 常设门，转跑 check-doc-anchors.mjs）
if command -v node >/dev/null 2>&1; then
  if node scripts/check-doc-anchors.mjs doc; then
    note_ok "站内锚点对账门：doc 全部站内链接锚点命中标题 id 集"
  else
    note_fail "站内锚点对账门：存在失效锚点（见上）"
  fi
else
  echo "PENDING: 站内锚点对账门未核（当前环境无 node 运行时）；请在装有 node 的环境复跑本门"
fi

# ── 14. 前端 check 全集（A-F-01 常设门，转跑 vite-frontend/scripts/run-checks.mjs）
if command -v node >/dev/null 2>&1; then
  if (cd vite-frontend && node scripts/run-checks.mjs); then
    note_ok "前端 check 全集门：vite-frontend/scripts/check-*.mjs 全数通过"
  else
    note_fail "前端 check 全集门：存在失败项（见上）"
  fi
else
  echo "PENDING: 前端 check 全集门未核（当前环境无 node 运行时）；请在装有 node 的环境复跑本门"
fi

# ── 15. 迁移预处理字面量对账（RR-LIVE-01 常设门）：脚本侧删除目标
#    vs 后端 v5 迁移常量（索引名 + 版本字面量逐字一致）。
mig_go_file="go-backend/internal/store/repo/migration_k10_v5.go"
mig_go_index=$(grep -o 'usernameFoldIndexName = "[^"]*"' "$mig_go_file" | head -n1 | cut -d'"' -f2)
mig_go_version=$(grep -o 'migrationK10V5Version = "[^"]*"' "$mig_go_file" | head -n1 | cut -d'"' -f2)
# 脚本侧 DELETE 语句嵌在单引号 docker 载荷里，SQL 引号以 '"'"' 转
# 义形态出现，先剥掉转义序列再按普通形态提取版本字面量。
mig_sh_version=$(grep -m1 'DELETE FROM schema_migration' panel_install.sh | sed "s/'\"'\"'/'/g" | grep -o "version='[^']*'" | sed "s/.*version='//; s/'$//")
if [ -z "$mig_go_index" ] || [ -z "$mig_go_version" ]; then
  note_fail "迁移预处理字面量门：后端 $mig_go_file 中 usernameFoldIndexName / migrationK10V5Version 常量提取失败"
elif ! grep -o 'DROP INDEX IF EXISTS [A-Za-z0-9_]*' panel_install.sh | awk '{print $NF}' | grep -Fxq "$mig_go_index"; then
  note_fail "迁移预处理字面量门：panel_install.sh 预处理未删后端函数索引 $mig_go_index（与 usernameFoldIndexName 不一致或缺失）"
elif [ "$mig_sh_version" != "$mig_go_version" ]; then
  note_fail "迁移预处理字面量门：panel_install.sh 预处理删除的 schema_migration 版本字面量「$mig_sh_version」与后端 migrationK10V5Version「$mig_go_version」不一致"
else
  note_ok "迁移预处理字面量门：panel_install.sh 删除目标与后端 v5 常量逐字一致（$mig_go_index / $mig_go_version）"
fi

# ── 16. 技能包示例面对账（R1-11-01 常设门）：方法声明 vs 路由方法集
#    ＋ config.md 示例键 vs config_policy 键集。
if [ -n "$DOC_EXTRACT" ]; then
  route_methods=$("$DOC_EXTRACT" routemethods go-backend/internal/http/handler 2>/dev/null)
  if [ -z "$route_methods" ]; then
    note_fail "技能包示例面门：doc-extract routemethods 提取为空（前提失效）"
  else
    # 文档方法声明提取（四形态）：标题行、`**Method:**` 行（归属
    # 于同文件最近标题路径）、内联代码 `METHOD /api/v1/…`、curl
    # `-X METHOD` 同行 URL。
    method_claims=$(for f in $(find skills/ovo-api -name '*.md' | sort); do
      awk -v file="$f" '
        /^#{2,4} / {
          cur = ""
          if (match($0, /(GET|POST|PUT|DELETE|HEAD)[[:space:]]+\/api\/v1\/[A-Za-z0-9\/._<>{}-]+/)) {
            s = substr($0, RSTART, RLENGTH); split(s, a, /[[:space:]]+/); cur = a[2]
            print file "\t" a[1] "\t" a[2]
          }
          next
        }
        /\*\*Method:\*\*/ {
          if (cur != "" && match($0, /(GET|POST|PUT|DELETE|HEAD)/))
            print file "\t" substr($0, RSTART, RLENGTH) "\t" cur
          next
        }
        /`(GET|POST|PUT|DELETE|HEAD) \/api\/v1\// {
          if (match($0, /(GET|POST|PUT|DELETE|HEAD)[[:space:]]+\/api\/v1\/[A-Za-z0-9\/._<>{}-]+/)) {
            s = substr($0, RSTART, RLENGTH); split(s, a, /[[:space:]]+/)
            print file "\t" a[1] "\t" a[2]
          }
          next
        }
        /-X (GET|POST|PUT|DELETE|HEAD)/ {
          m = $0; sub(/.*-X /, "", m); sub(/[^A-Z].*/, "", m)
          if (match($0, /\/api\/v1\/[A-Za-z0-9\/._<>{}-]+/))
            print file "\t" m "\t" substr($0, RSTART, RLENGTH)
        }
      ' "$f"
    done | sort -u)
    method_bad=0
    while IFS="$(printf '\t')" read -r cfile cmethod cpath; do
      [ -n "$cpath" ] || continue
      # 归属解析：精确命中优先；否则按最长已注册前缀（尾斜杠前
      # 缀路由承接 <param> 段）逐级回退。
      probe="$cpath"; set_found=""
      while [ -n "$probe" ]; do
        set_found=$(printf '%s\n' "$route_methods" | awk -F '\t' -v p="$probe" '$1 == p {print $2; exit}')
        [ -n "$set_found" ] && break
        case "$probe" in */*) probe="${probe%/*}" ;; *) probe="" ;; esac
        # 回退一层后只接受以 / 结尾的已注册前缀路由
        if [ -n "$probe" ]; then
          cand=$(printf '%s\n' "$route_methods" | awk -F '\t' -v p="$probe/" '$1 == p {print $2; exit}')
          if [ -n "$cand" ]; then set_found="$cand"; break; fi
        fi
      done
      if [ -z "$set_found" ]; then
        note_fail "技能包示例面门：$cfile 声明 $cmethod $cpath，但该路径无从归属任何注册路由"
        method_bad=1
      elif [ "$set_found" != "ANY" ] && ! printf '%s' "$set_found" | tr ',' '\n' | grep -Fxq "$cmethod"; then
        note_fail "技能包示例面门：$cfile 声明 $cmethod $cpath，但 handler 接受方法集为 $set_found"
        method_bad=1
      fi
    done <<EOF_CLAIMS
$method_claims
EOF_CLAIMS
    if [ "$method_bad" -eq 0 ]; then
      note_ok "技能包示例面门：$(printf '%s\n' "$method_claims" | grep -c .) 条方法声明全部落入路由方法集"
    fi
  fi

  config_keys_truth=$("$DOC_EXTRACT" configkeys go-backend/internal/store/repo/config_policy.go 2>/dev/null)
  if [ -z "$config_keys_truth" ]; then
    note_fail "技能包示例面门：doc-extract configkeys 提取为空（前提失效）"
  else
    # config.md 呈现键：反引号蛇形标识全集 + JSON 示例中行首
    # "key": 形态；信封/通用字段白名单不计。
    doc_config_keys=$( { grep -oP '`[a-z][a-z0-9_]+`' skills/ovo-api/references/config.md | tr -d '`';
                         grep -oP '^\s*"\K[a-z][a-z0-9_]+(?="\s*:)' skills/ovo-api/references/config.md; } | sort -u )
    key_allow="code data enabled id msg name time ts value"
    key_bad=0
    for k in $doc_config_keys; do
      case " $key_allow " in *" $k "*) continue ;; esac
      if ! printf '%s\n' "$config_keys_truth" | grep -Fxq "$k"; then
        note_fail "技能包示例面门：config.md 呈现了产品不存在的配置键「$k」（不在 config_policy 分类键集内）"
        key_bad=1
      fi
    done
    if [ "$key_bad" -eq 0 ]; then
      note_ok "技能包示例面门：config.md 呈现的 $(printf '%s\n' "$doc_config_keys" | grep -c .) 个键全部 ∈ config_policy 键集（$(printf '%s\n' "$config_keys_truth" | grep -c .) 键）"
    fi
  fi
else
  echo "PENDING: 技能包示例面门未核（当前环境无 go 工具链，routemethods/configkeys 无法提取）；请在装有 go 的环境复跑本门"
fi

# ── 24. F1-N2 回归测试在场门（R2-R4 G-R4-03）：test-install-scripts-
# proxy.sh 须含 report_compose_up_failure 双分支回归测试且已在文件
# 末尾的执行清单里注册——测试被删或漏注册即红（CI install-scripts
# job 跑本文件，测试本身即执行面）。
R4_TEST="test_report_compose_up_failure_branches"
r4_calls=$(grep -c "report_compose_up_failure" test-install-scripts-proxy.sh || true)
if [ "$r4_calls" -lt 2 ]; then
  note_fail "F1-N2 回归测试钉子：test-install-scripts-proxy.sh 内 report_compose_up_failure 调用少于 2 处（实数 $r4_calls，双分支回归测试缺失）"
elif ! grep -q "Pool overlaps" test-install-scripts-proxy.sh; then
  note_fail "F1-N2 回归测试钉子：测试内无 Pool overlaps 夹具（overlap 分支无输入）"
elif ! grep -q "镜像拉取失败" test-install-scripts-proxy.sh; then
  note_fail "F1-N2 回归测试钉子：测试内无「镜像拉取失败」断言（拉取失败分支无断言）"
elif ! grep -q "^$R4_TEST$" test-install-scripts-proxy.sh; then
  note_fail "F1-N2 回归测试钉子：$R4_TEST 未在文件末尾执行清单里注册（测试写了也不跑）"
else
  note_ok "F1-N2 回归测试钉子：report_compose_up_failure 双分支回归测试在场且已注册"
fi

# ── 25. S05 前端计量默认门（D-R7-01 常设门）：转跑 check-hist-metering.sh
# AUDIT-HIST S05（已随伴生退役，见 check-hist-metering.sh 头注）：新建
# 入站表单 emptyForm 须默认 ssSubscriptionUsers=false（原地计量显式
# opt-in；默认开会断掉站主裸分享链接，V Q1），meteringEnabled 须默认
# false（伴生时代遗留只读位），且 toPayload 不得发送 meteringEnabled、
# 须按 SS＋Xray/sing-box 适格性设防后才发送 ssSubscriptionUsers。前端
# 无测试基建，本门以 grep 断言钉死 presets.ts；后端一半由 Go 测试
# TestS05CreateDefaultsInplaceMeteringOff 兜底。
# 本门此前存在但全仓无任何接线（bc70a117 未接线：未入 ci-build、
# 未被本门转跑、run-checks 只枚举 .mjs），回归时 CI 无信号——故在
# 此转跑（CI 前端 job 跑本门即跑到），变异自检见
# scripts/check-hist-metering-selftest.sh（CI gate-selftests job）。
# exit 码口径与 §8 同法：exit 2 为前提失效报 PENDING 不计 FAIL，
# 仅 exit 1（漂移）报 FAIL。
bash scripts/check-hist-metering.sh > /tmp/.hist-metering.out 2>&1
hm_rc=$?
if [ "$hm_rc" -eq 0 ]; then
  note_ok "S05 前端计量默认门（hist-metering）：原地计量默认关且 toPayload 设防"
elif [ "$hm_rc" -eq 2 ]; then
  echo "PENDING: S05 前端计量默认门前提失效（exit 2），计量默认关未核：$(grep -m1 '^FAIL: 前提失效' /tmp/.hist-metering.out | sed 's/^FAIL: 前提失效，//')；请按明细处理前提后复跑，不计 FAIL"
  sed 's/^/    /' /tmp/.hist-metering.out
else
  note_fail "S05 前端计量默认门漂移（明细见下）"
  sed 's/^/    /' /tmp/.hist-metering.out
fi
rm -f /tmp/.hist-metering.out

# ── 26. 技能包例文形态门（E-05-NEW-1/2 常设门）
# E-05-NEW-1：tunnels.md tunnel/create 例文的 inNodeId/outNodeId 项须
# 为含 nodeId 的对象——后端 asMapSlice 静默丢弃非对象项，照抄裸数字
# 例文必得“入口不能为空”（面板 B live 复现）。双侧：文档侧查无裸
# 数字项且例文含 nodeId 对象；代码侧查 asMapSlice 的对象守卫仍在
# （机制锚点，防实现改直通后文档反成错口径）。
TUN_MD="skills/ovo-api/references/tunnels.md"
if grep -Eq '"(in|out|chain)NodeId": \[[0-9]' "$TUN_MD"; then
  note_fail "E-05-NEW-1：tunnels.md 仍有裸数字节点 id 例文（in/out/chainNodeId 项须为含 nodeId 的对象）"
elif ! grep -Fq '"inNodeId": [{"nodeId": 3}]' "$TUN_MD" \
     || ! grep -Fq '"outNodeId": [{"nodeId": 4}]' "$TUN_MD" \
     || ! grep -Fq '"inNodeId":[{"nodeId":1}]' "$TUN_MD" \
     || ! grep -Fq '"outNodeId":[{"nodeId":2}]' "$TUN_MD"; then
  note_fail "E-05-NEW-1：tunnels.md tunnel/create 例文缺 nodeId 对象项（create JSON 与 assign curl 各一处）"
elif ! grep -Fq 'func asMapSlice' go-backend/internal/http/handler/mutations.go \
     || ! grep -Fq 'if m, ok := it.(map[string]interface{}); ok {' go-backend/internal/http/handler/mutations.go; then
  note_fail "E-05-NEW-1：mutations.go 的 asMapSlice 对象守卫不在场（前提失效，请人工复核）"
else
  note_ok "E-05-NEW-1：tunnels.md 例文节点项均为 nodeId 对象，asMapSlice 对象守卫在场"
fi
# E-05-NEW-2：forwards.md forward/create 例文不得含 speedId——普通
# 用户只要键在场（任意值，含 0）即被拒“普通用户无法设置限速规则”
# （面板 B live 复现）；字段表须标 admin-only。双侧：文档侧查例文
# 无 speedId 且字段表标 admin-only；代码侧查拒绝锚点仍在。
FWD_MD="skills/ovo-api/references/forwards.md"
if grep -Fq '"speedId"' "$FWD_MD" && ! grep -Fq 'Admin-only' "$FWD_MD"; then
  note_fail "E-05-NEW-2：forwards.md 含 speedId 却未标 admin-only（前提失效，请人工复核）"
elif grep -Eq '"speedId": [0-9]' "$FWD_MD"; then
  note_fail "E-05-NEW-2：forwards.md 例文仍含 speedId（普通用户照抄即拒）"
elif ! grep -Fq 'if speedIDVal, ok := req["speedId"]; ok && speedIDVal != nil {' go-backend/internal/http/handler/mutations.go \
     || ! grep -Fq '普通用户无法设置限速规则' go-backend/internal/http/handler/mutations.go; then
  note_fail "E-05-NEW-2：mutations.go 的 speedId 普通用户拒绝锚点不在场（前提失效，请人工复核）"
else
  note_ok "E-05-NEW-2：forwards.md 例文无 speedId 且标 admin-only，普通用户拒绝锚点在场"
fi

# ── 27. 内核视图字段对齐门（E-02 常设门）
# 后端 kernelView 新增字段须同步前端 KernelApiItem 类型与一处渲染点：
# companionSplitNote 三侧同在——后端只发不显（节点页永不显示）即红。
if ! grep -Fq 'CompanionSplitNote string' go-backend/internal/http/handler/kernel.go; then
  note_fail "E-02：kernel.go 的 kernelView 缺 companionSplitNote 字段（前提失效，请人工复核）"
elif ! grep -Fq 'companionSplitNote?: string' vite-frontend/src/api/types.ts; then
  note_fail "E-02：KernelApiItem 缺 companionSplitNote 字段（后端已发、前端类型未同步）"
elif ! grep -Fq 'k.companionSplitNote' vite-frontend/src/pages/inbound/kernel-panel.tsx; then
  note_fail "E-02：节点页内核行无 companionSplitNote 渲染点（类型已同步、页面仍不显示）"
else
  note_ok "E-02：companionSplitNote 后端字段／前端类型／节点页渲染三侧同在"
fi

# ── 27b. repush 回执 note 退役门（R3-E-LOW-02 常设门，已随伴生退役）
# 伴生删除（58e60c3a）后 repush 回执不再带 companionSplitNote：已无
# 伴生实例可 pending，note 的三侧（后端发送／前端类型／弹窗读取）须
# 同退——任一侧残留即漂移（半截回退会复活死字段或死读）。
if grep -Fq 'data["companionSplitNote"]' go-backend/internal/http/handler/connlog_readiness.go; then
  note_fail "R3-E-LOW-02：connlog-repush 回执仍发 companionSplitNote（伴生已删，该字段须同退）"
elif grep -A20 'interface NodeConnLogRepushResult' vite-frontend/src/api/types.ts | grep -Fq 'companionSplitNote?: string'; then
  note_fail "R3-E-LOW-02：NodeConnLogRepushResult 仍带 companionSplitNote 字段（后端已不发、类型须同退）"
elif grep -Fq 'data?.companionSplitNote' vite-frontend/src/pages/node/connlog-modal.tsx; then
  note_fail "R3-E-LOW-02：连接日志弹窗仍读回执 companionSplitNote（死读，须同退）"
else
  note_ok "R3-E-LOW-02：repush 回执 companionSplitNote 三侧同退（伴生已删）"
fi

# ── 29. 请求体例文地址门（R4D-01 常设门）
# forward/create 类请求体例文与 ai-skill.md 对话例的目标地址不得为
# 私网地址——普通用户照抄即 403 "resolves to internal IP"（R3-E-LOW-03
# 只改了 192.168.1.100 三处，漏了 10.0.0.1 三处＋对话例两处）。
# auth.md:196 的 10.0.0.1 是 list 响应回显（R4D-02 已裁定非问题），
# 本门排除该行；docs/superpowers/plans 下历史方案的测试夹具不在本门
# 范围内（非用户照抄面）。双侧：文档侧查例文无私网地址；代码侧查
# IsSafeRemoteAddr 守卫仍在（mutations.go create/update 两处调用）。
PRIV_IP_RE='(10\.[0-9]+\.[0-9]+\.[0-9]+|172\.(1[6-9]|2[0-9]|3[01])\.[0-9]+\.[0-9]+|192\.168\.[0-9]+\.[0-9]+)'
BAD_REMOTE=$(grep -rn -E "\"remoteAddr\": \"[^\"]*${PRIV_IP_RE}" skills/ovo-api/references/ doc/ai-skill.md 2>/dev/null | grep -v 'skills/ovo-api/references/auth.md' || true)
BAD_DIALOG=$(grep -n -E "(转发到|目标地址) ?${PRIV_IP_RE}" doc/ai-skill.md || true)
if [ -n "$BAD_REMOTE" ]; then
  note_fail "R4D-01：请求体例文 remoteAddr 仍含私网地址（照抄即 403）：$(echo "$BAD_REMOTE" | head -3 | tr '\n' ';')"
elif [ -n "$BAD_DIALOG" ]; then
  note_fail "R4D-01：ai-skill.md 对话例目标地址仍为私网地址（经 skill 调用同机制 403）：$(echo "$BAD_DIALOG" | head -3 | tr '\n' ';')"
elif [ "$(grep -c 'IsSafeRemoteAddr(remoteAddr)' go-backend/internal/http/handler/mutations.go)" -lt 2 ]; then
  note_fail "R4D-01：mutations.go 的 IsSafeRemoteAddr 守卫不足两处（create/update 各一处；前提失效，请人工复核）"
else
  note_ok "R4D-01：请求体例文 remoteAddr 与 ai-skill 对话例目标地址均无私网地址，IsSafeRemoteAddr 守卫两处在场"
fi

# ── 30. 改密请求体对齐门（R18-A5-01 常设门）
# auth.md 的 updatePassword 请求体例文键集合须与后端
# changePasswordRequest 的 json tag 集合一致。旧例文只写
# oldPassword/newPassword：oldPassword 键后端根本不读（全仓无读取
# 点），缺 newUsername/currentPassword/confirmPassword 三个必填字
# 段，照抄即在首检报“新用户名不能为空”，且受限 token 的唯一逃生
# 口正是该端点。双侧机械对账，不许手抄清单。
A5_AUTH="skills/ovo-api/references/auth.md"
A5_HANDLER="go-backend/internal/http/handler/handler.go"
a5_doc_keys=$(awk '/^## POST \/api\/v1\/user\/updatePassword/{f=1; next} f && /^## /{exit} f' "$A5_AUTH" \
  | awk '/^```json/{f=1; next} f && /^```/{exit} f' \
  | grep -o '"[A-Za-z][A-Za-z0-9]*":' | tr -d '":' | sort -u | tr '\n' ' ')
a5_code_keys=$(awk '/^type changePasswordRequest struct \{/{f=1; next} f && /^\}/{exit} f' "$A5_HANDLER" \
  | grep -o 'json:"[A-Za-z][A-Za-z0-9]*"' | sed 's/json:"//; s/"//' | sort -u | tr '\n' ' ')
a5_old=$(grep -rn 'oldPassword' skills/ || true)
if [ -z "$a5_doc_keys" ] || [ -z "$a5_code_keys" ]; then
  note_fail "R18-A5-01：改密请求体对齐前提失效（文档键为空或后端 tag 为空，请人工复核）"
elif [ "$a5_doc_keys" != "$a5_code_keys" ]; then
  note_fail "R18-A5-01：auth.md updatePassword 例文键（${a5_doc_keys}) 与后端 changePasswordRequest（${a5_code_keys}) 不一致"
elif [ -n "$a5_old" ]; then
  note_fail "R18-A5-01：skills 内仍有 oldPassword（后端不读该键）：$(echo "$a5_old" | head -3 | tr '\n' ';')"
else
  note_ok "R18-A5-01：auth.md updatePassword 例文键与后端 changePasswordRequest 一致（${a5_code_keys})，skills 内无 oldPassword"
fi

# ── 31. 迁移镜像 digest 钉选门（R18-A2-02 常设门）
# panel_install.sh 内全部 docker run 镜像引用必须带 digest：字面
# 形态须含 @sha256:，或引用 OVO_MIGRATE_*_IMAGE 常量（常量定义
# 本身须含 @sha256: 的 64 位十六进制 digest，大小写 hex 均可
# （A-R3-NEW-04：与新鲜度脚本的归一化口径一致，大写 hex pin 不得
# 在此门判未钉版）。任一 docker run 行
# 不满足即红；常量定义缺失/未钉 digest 同样红（前提失效）。
MIG_IMG_BAD=$(grep -n 'docker run -' panel_install.sh | grep -v 'OVO_MIGRATE_\(ALPINE\|PGLOADER\)_IMAGE' | grep -v '@sha256:' || true)
if [ -n "$MIG_IMG_BAD" ]; then
  note_fail "R18-A2-02：panel_install.sh 存在未钉 digest 的 docker run 镜像引用：$(echo "$MIG_IMG_BAD" | head -3 | tr '\n' ';')"
elif ! grep -q '^OVO_MIGRATE_ALPINE_IMAGE="[^"]*@sha256:[0-9a-fA-F]\{64\}"' panel_install.sh \
  || ! grep -q '^OVO_MIGRATE_PGLOADER_IMAGE="[^"]*@sha256:[0-9a-fA-F]\{64\}"' panel_install.sh; then
  note_fail "R18-A2-02：迁移镜像常量 OVO_MIGRATE_ALPINE_IMAGE / OVO_MIGRATE_PGLOADER_IMAGE 必须定义为含 @sha256: 的钉选值（前提失效，请人工复核）"
else
  note_ok "R18-A2-02：panel_install.sh 全部 docker run 镜像引用均已钉 digest（字面或迁移镜像常量）"
fi

# ── 32. 安装预检回归测试在场门（R18-A2-06 常设门）
# 预检函数组 6 个须在 test-install-scripts-proxy.sh 中有非注释
# 行按词引用（grep -Fw：test_panel_find_free_port_* 这类测试函数
# 名本身不算引用，须是真正的调用/断言行；纯注释行不算）。只守
# 本函数组，不扩到全仓 panel_* 函数。
PREFLIGHT_FUNCS="panel_preflight_install_conflicts panel_find_free_port panel_port_is_listening panel_port_container_owners panel_port_listener_owner panel_port_listener_text"
PREFLIGHT_UNTESTED=""
for _pf in $PREFLIGHT_FUNCS; do
  if ! grep -Fw "$_pf" test-install-scripts-proxy.sh | grep -v '^[[:space:]]*#' | grep -q .; then
    PREFLIGHT_UNTESTED="$PREFLIGHT_UNTESTED $_pf"
  fi
done
if [ -n "$PREFLIGHT_UNTESTED" ]; then
  note_fail "R18-A2-06：安装预检函数在测试套件中无引用（须补回归测试）：$PREFLIGHT_UNTESTED"
else
  note_ok "R18-A2-06：安装预检函数组 6 个均在 test-install-scripts-proxy.sh 中有测试引用"
fi

# ── 33. v6 判别锚对账门（R18-A2-11 常设门）
# panel_install.sh 以 fd00:dead:beef 字面量判别部署是否 v6 世代
# （update_panel 内 grep docker-compose.yml 的判别行）；该锚须
# 与 docker-compose-v6.yml 的 IPv6 子网前缀逐字一致。锚提取限
# 定到含 docker-compose.yml 的判别行——脚本另有 fd00::/80
#（docker daemon fixed-cidr-v6），裸 grep 会先命中它。
V6_ANCHOR=$(grep 'fd00:' panel_install.sh | grep 'docker-compose.yml' | grep -o 'fd00:[0-9a-f:]*' | head -n 1 || true)
V6_SUBNET=$(grep -o 'fd00:[0-9a-f:]*::/[0-9]*' docker-compose-v6.yml | head -n 1 || true)
V6_PREFIX=${V6_SUBNET%%::/*}
if [[ -z "$V6_ANCHOR" || -z "$V6_PREFIX" ]]; then
  note_fail "R18-A2-11：v6 判别锚对账前提失效（脚本锚：${V6_ANCHOR:-缺失}，模板子网：${V6_SUBNET:-缺失}），请人工复核"
elif [[ "$V6_ANCHOR" != "$V6_PREFIX" ]]; then
  note_fail "R18-A2-11：panel_install.sh 的 v6 判别锚 $V6_ANCHOR 与 docker-compose-v6.yml 的 IPv6 子网前缀 $V6_PREFIX 不一致"
else
  note_ok "R18-A2-11：v6 判别锚与 docker-compose-v6.yml 的 IPv6 子网前缀一致（$V6_ANCHOR）"
fi

# ── 34. 发版 Release notes Quick Install 校验门（R18-A4-02 常设门）：
# docker-build.yml 的 create-release 作业在 --notes 里印 4 条 Quick
# Install 命令（定版 ×2、latest ×2）；每条须先下同名 .sha256 再
# sha256sum -c、失败即中止，与 README 的校验纪律同形。只下载即执
# 行是未校验路径（Release 资产被换即投毒），故逐条计数点名。
A4_WF=".github/workflows/docker-build.yml"
a4_p_cmds=$(grep -cF 'panel_install.sh -o panel_install.sh' "$A4_WF" || true)
a4_p_ok=$(grep -cF 'sha256sum -c panel_install.sh.sha256' "$A4_WF" || true)
a4_n_cmds=$(grep -cF 'install.sh -o install.sh' "$A4_WF" || true)
a4_n_ok=$(grep -cF 'sha256sum -c install.sh.sha256' "$A4_WF" || true)
if [ "$a4_p_cmds" -ne 2 ] || [ "$a4_n_cmds" -ne 2 ]; then
  note_fail "R18-A4-02：发版 Release notes Quick Install 命令前提失效（面板 $a4_p_cmds 条、节点 $a4_n_cmds 条，期望各 2 条，请人工复核）"
elif [ "$a4_p_ok" -ne 2 ] || [ "$a4_n_ok" -ne 2 ]; then
  note_fail "R18-A4-02：发版 Release notes Quick Install 有未校验 sha256 的安装命令（面板校验 $a4_p_ok/2 条、节点校验 $a4_n_ok/2 条），与 README 校验纪律打架"
else
  note_ok "R18-A4-02：发版 Release notes Quick Install 4 条命令均先下 .sha256 再 sha256sum -c"
fi

# ── 35. proxy 套件测试注册普查门（R18-A4-04 常设门）：机械提取
# test-install-scripts-proxy.sh 的测试函数定义集（行首 test_…()，
# 含 () ( 与 () { 两种形态）与裸调用集（行首 test_…、文件内各段
# 执行清单），定义未调用 / 调用未定义 / 重复定义任一差集非空即
# FAIL 并点名。手写清单漏注册即静默不跑，本门是唯一机械防线
# （§24 的 F1-N2 钉子只守单个测试）。
A4_SUITE="test-install-scripts-proxy.sh"
if [ ! -f "$A4_SUITE" ]; then
  note_fail "R18-A4-04：proxy 套件测试注册普查前提失效（$A4_SUITE 缺失，请人工复核）"
else
  a4_census_tmp=$(mktemp -d)
  grep -oE '^test_[a-z_0-9]+ *\(\)' "$A4_SUITE" | sed 's/ *()$//' | sort > "$a4_census_tmp/defs" || true
  grep -oE '^test_[a-z_0-9]+$' "$A4_SUITE" | sort > "$a4_census_tmp/calls" || true
  a4_n_defs=$(wc -l < "$a4_census_tmp/defs" | tr -d ' ')
  a4_n_calls=$(wc -l < "$a4_census_tmp/calls" | tr -d ' ')
  a4_def_dup=$(uniq -d "$a4_census_tmp/defs" | tr '\n' ' ')
  a4_call_dup=$(uniq -d "$a4_census_tmp/calls" | tr '\n' ' ')
  a4_unrun=$(comm -23 "$a4_census_tmp/defs" "$a4_census_tmp/calls" | tr '\n' ' ')
  a4_undef=$(comm -13 "$a4_census_tmp/defs" "$a4_census_tmp/calls" | tr '\n' ' ')
  if [ "$a4_n_defs" -eq 0 ]; then
    note_fail "R18-A4-04：proxy 套件测试注册普查前提失效（定义提取为空，提取式漂移，请人工复核）"
  elif [ -n "$a4_def_dup" ]; then
    note_fail "R18-A4-04：proxy 套件有重复定义的测试函数：$a4_def_dup"
  elif [ -n "$a4_call_dup" ]; then
    note_fail "R18-A4-04：proxy 套件有重复调用的测试函数：$a4_call_dup"
  elif [ -n "$a4_unrun" ]; then
    note_fail "R18-A4-04：proxy 套件有定义未调用的测试（写了也不跑）：$a4_unrun"
  elif [ -n "$a4_undef" ]; then
    note_fail "R18-A4-04：proxy 套件有调用未定义的测试：$a4_undef"
  else
    note_ok "R18-A4-04：proxy 套件测试定义与调用普查一致（定义 $a4_n_defs 个＝调用 $a4_n_calls 个，无重复/漏注册）"
  fi
  rm -rf "$a4_census_tmp"
fi

# ── 36. 裸管道安装指导语门（A-NEW-01 常设门）
# 用户最可能照抄的恰是安装失败时打印的手动命令：旧提示直接教
# curl -fsSL https://get.docker.com | sh，以 root 执行未经校验
# 的上游脚本，与本仓库 F-050「下载→pin 校验→通过才执行」的立
# 场自相矛盾。扫描面：两安装脚本＋ doc/ ＋ skills/；shell 注释
# 行排除（F-050 注释与 A3-05 注释只是在描述旧实现，不是教用户
# 跑）；校验后执行本地文件的写法（| sha256sum -c - && sh
# /tmp/...）不在此限——管道目标是 sha256sum 不是 shell。
A36_BAD=$( { grep -nE '(curl|wget)[^|]*\|[[:space:]]*(sudo[[:space:]]+)?([A-Za-z0-9_./-]*/)?(sh|bash)([[:space:]]|$|"|;)' panel_install.sh install.sh 2>/dev/null; grep -rnE '(curl|wget)[^|]*\|[[:space:]]*(sudo[[:space:]]+)?([A-Za-z0-9_./-]*/)?(sh|bash)([[:space:]]|$|"|;)' --include='*.md' --include='*.html' doc/ skills/ 2>/dev/null; } | grep -vE '^[^:]+:[0-9]+:[[:space:]]*#' || true )
if [ -n "$A36_BAD" ]; then
  note_fail "A-NEW-01：存在未经校验的管道安装指导语（curl|sh / curl|bash 或 wget 同型，须改为下载→sha256 校验→再执行）：$(echo "$A36_BAD" | head -3 | tr '\n' ';')"
else
  note_ok "A-NEW-01：安装脚本与文档中无未经校验的管道安装指导语（curl|sh / curl|bash / wget 同型）"
fi

echo "----"
if [ "$FAIL" -eq 0 ]; then
  echo "RESULT: PASS（known-pending 项不计失败）"
else
  echo "RESULT: FAIL"
fi
exit "$FAIL"
