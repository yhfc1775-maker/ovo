#!/usr/bin/env node
// check-workflow-pins.mjs — 工作流 action 钉版纪律门（R4-C4-01）。
//
// 仓库纪律：.github/workflows 里的每个外部 action 都按完整提交
// SHA 钉版（uses: owner/repo@<40 位 SHA> # vX）。R4 审计机械普查
// 出唯一例外——ci-build 的 actions/setup-python@v5 用可变大版本
// tag，而该作业随后 pip 安装依赖并跑 e2e，tag 被移动/污染即直
// 达执行面。此前此纪律无机械门守护（靠 Dependabot 与人工），
// 本门把全集普查常设化：任一 uses: 不是「本地路径（./ 开头，仓
// 内 reusable workflow）」或「完整 40 位 SHA 钉版」即点名红。
//
// RR4-C6-I02 / RR4-C4-02 口径补全（判定面对齐 GitHub 语义）：
//   - 带引号的 uses（uses: "owner/repo@<SHA>"）是合法 YAML 形态，
//     旧正则把引号算进 ref 一律判红（误红方向）——现先剥引号。
//   - docker:// 形态以 digest 钉版者（docker://image@sha256:<64
//     位 digest>，可带 tag 前缀）是不可变引用，与 SHA 钉版同等
//     接受；docker:// 无 digest 者仍是可变引用、照旧判红。
//   - 行尾 `# vX` 版本注释此前只在门头与失败文案里声称、不在校
//     验内——现 SHA 钉版行必须带 `# v<主版本>`（可带 .次/修订
//     段）注释，缺失或形态不对即点名红（注释是 Dependabot 更新
//     时保留可读版本的人读锚，纪律自述含它就必须验它）。
//
// A4-01 提取面补全（形态普查对位 GitHub 接受的全部写法）：旧实现
// 只有一行正则 `^\s*-?\s*uses:`，flow 映射形（- {uses: …}）与
// 块标量形（uses: >- 换行写 ref）根本不进普查——同一 PR 里换个
// 写法就能带可变 ref 绕过本门且计数都不增。现提取覆盖三形：
//   (a) 块映射形：`- uses: <ref>` / `uses: <ref>`（含引号）；
//   (b) flow 映射形：行内 `{uses: <ref>, …}` / `{ uses: <ref> }`；
//   (c) 块标量形：`uses: >-`（或 |、>+ 等）后首个非空行即 ref。
// 并加前提对账（premise）：逐文件以笨办法数「代码位 uses: 键出现
// 数」（整行注释不计、行尾注释段不计），必须与提取数逐文件相等，
// 否则 PREMISE FAIL（exit 2）点名文件——将来出现第四种写法时本门
// 先红在前提上，而不是静默漏计。
//
// A4-02：uses 普查加登记下限 USES_FLOOR（见常量处），0 命中与低于
// 下限一律前提失效 exit 2，杜绝真空 PASS。
// A4-03：普查面扩到容器镜像——Dockerfile 的 FROM、compose 的
// image:、workflow 的 docker run 镜像同守不可变引用纪律（一律
// @sha256: digest 钉版），下限 CONTAINER_FLOOR，细则见文末专节。
// R2-01-03：普查再扩一面——workflow 的 image: 键（job 的
// container: 与 services:），此前唯一在位实例（ci-build 的 PG
// 服务镜像）已钉 digest 却不在任何普查内、注释却声称受守护。
//
// 运行方法（仓库根目录）：
//   node scripts/check-workflow-pins.mjs [repoRoot]
// 退出码 0 = 全部钉版；1 = 有未钉版 uses:（逐行点名）；
// 2 = 前提失效（提取面与原文出现数对不上 / 普查为空，见 A4-02）。
import { readdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const root =
  process.argv[2] || join(dirname(fileURLToPath(import.meta.url)), "..");
const wfDir = join(root, ".github", "workflows");

// A4-02 普查下限：实测基线 56 处（2026-12-06：SHA 钉版 55＋仓内
// 本地 1，含 docker-pin-freshness.yml 新增的 checkout 1 处）。旧实现只看 failures 是否为空——提取面整体失效（目录
// 为空、正则将来被改坏、uses 换新写法）时 total=0 也照样 PASS，
// 是谓真空过。本下限与 K11-COUNT 同口径：合法增减 uses: 时同步
// 调整此数并在提交信息里写明；低于下限按前提失效 exit 2。
const USES_FLOOR = 56;

const failures = [];
const premiseFailures = [];
let total = 0;
let pinned = 0;
let dockerPinned = 0;
let local = 0;

// 代码位片段：整行注释（trim 后以 # 起头）整行不计；其余行取首个
// 「空白+#」之前的部分（行尾版本注释段不计入出现数）。
function codeSegment(line) {
  if (line.trimStart().startsWith("#")) return "";
  const idx = line.search(/\s#/);
  return idx >= 0 ? line.slice(0, idx) : line;
}

// 笨办法出现数：键位 uses（行首或空白/{/, 之后）出现几次。
function rawUsesCount(lines) {
  let n = 0;
  for (const line of lines) {
    const seg = codeSegment(line);
    const hits = seg.match(/(?:^|[\s{,])uses\s*:/g);
    if (hits) n += hits.length;
  }
  return n;
}

function judge(name, lineNo, ref, rest) {
  total += 1;
  // 引号化 uses：YAML 合法形态，剥成对引号后按同一口径判定。
  if (
    ref.length >= 2 &&
    ((ref.startsWith('"') && ref.endsWith('"')) ||
      (ref.startsWith("'") && ref.endsWith("'")))
  ) {
    ref = ref.slice(1, -1);
  }

  if (ref.startsWith("./")) {
    local += 1; // 仓内 reusable workflow，无外部引用可钉
    return;
  }
  if (ref.startsWith("docker://")) {
    // Docker action：仅 @sha256:<64 位 digest> 为不可变钉版；
    // 只带 tag 的 docker:// 与 @v4 同为可变引用，判红。
    if (/^docker:\/\/[\w./-]+(:[\w.-]+)?@sha256:[0-9a-fA-F]{64}$/.test(ref)) {
      dockerPinned += 1;
      return;
    }
    failures.push(
      `${name}:${lineNo} uses: ${ref} 为 docker:// 引用但未以 @sha256:<64 位 digest> 钉版`,
    );
    return;
  }
  if (/^[\w.-]+\/[\w./-]+@[0-9a-f]{40}$/.test(ref)) {
    // SHA 本体合格后还须验行尾版本注释（纪律自述含 `# vX`）：
    // 注释须紧随其后、以 # v 开头，后接主版本数字（可带 .次段）。
    if (!/#\s*v\d+(\.\d+){0,2}\b/.test(rest)) {
      failures.push(
        `${name}:${lineNo} uses: ${ref} 已 SHA 钉版但缺行尾版本注释（须 # vX，如 # v4）`,
      );
      return;
    }
    pinned += 1;
    return;
  }
  failures.push(
    `${name}:${lineNo} uses: ${ref} 未按完整 SHA 钉版（须 owner/repo@<40 位 SHA> # vX）`,
  );
}

let wfFiles;
try {
  wfFiles = readdirSync(wfDir).sort();
} catch (e) {
  console.log(
    `PREMISE FAIL  工作流目录 ${wfDir} 不可读（${e.code || e.message}）——普查对象缺失，禁止真空 PASS（A4-02）`,
  );
  console.log("RESULT: FAIL (premise)");
  process.exit(2);
}

for (const name of wfFiles) {
  if (!/\.ya?ml$/.test(name)) continue;
  const lines = readFileSync(join(wfDir, name), "utf8").split("\n");
  let extractedHere = 0;
  let pendingBlock = null; // { line } — 块标量形 uses: 等待下一非空行作 ref

  lines.forEach((line, i) => {
    if (pendingBlock) {
      if (line.trim() === "") return; // 块标量空行，继续等 ref 行
      const ref = line.trim().split(/\s+/)[0];
      const rest = line.trim().slice(ref.length);
      judge(name, pendingBlock.line, ref, rest);
      extractedHere += 1;
      pendingBlock = null;
      return;
    }
    if (line.trimStart().startsWith("#")) return;

    // (a) 块映射形：- uses: <ref> / uses: <ref>
    const plain = line.match(/^\s*-?\s*uses\s*:\s*(\S+)(.*)$/);
    if (plain) {
      const value = plain[1];
      if (/^[>|][+-]?$/.test(value)) {
        pendingBlock = { line: i + 1 }; // (c) 块标量形：ref 在后续行
        return;
      }
      judge(name, i + 1, value, plain[2] ?? "");
      extractedHere += 1;
      return;
    }
    // (b) flow 映射形：{uses: <ref>, …} / { uses: <ref> }
    const flow = line.match(
      /(?:\{\s*|,\s*)uses\s*:\s*("[^"]+"|'[^']+'|[^\s,}]+)(.*)$/,
    );
    if (flow) {
      judge(name, i + 1, flow[1], flow[2] ?? "");
      extractedHere += 1;
    }
  });

  const raw = rawUsesCount(lines);
  if (raw !== extractedHere) {
    premiseFailures.push(
      `${name}: 原始 uses: 键出现 ${raw} 处、门提取 ${extractedHere} 处——存在未识别的 uses 写法，提取面与原文对不上（A4-01 前提）`,
    );
  }
}

if (total === 0) {
  premiseFailures.push(
    "workflow-pins: uses 普查为 0 处——工作流目录为空或提取面整体失效，禁止真空 PASS（A4-02）",
  );
} else if (total < USES_FLOOR) {
  premiseFailures.push(
    `workflow-pins: uses 普查 ${total} 处低于登记下限 ${USES_FLOOR} 处——提取面失效或 uses 被整体删改（A4-02）；若为合法增减，同步更新 USES_FLOOR 并在提交信息写明`,
  );
}

/* ---------------- 容器镜像普查（A4-03） ----------------
 * 此前全仓唯一的供应链普查只看 workflow 的 uses:——Dockerfile 的
 * FROM、compose 的 image:、workflow 里的 docker run 镜像全是浮动
 * tag，无 digest 钉、无普查门、无 Dependabot 覆盖（dependabot.yml
 * 现已补 docker/docker-compose 生态负责更新 digest）。本节把同
 * 一「不可变引用」纪律扩到容器镜像三面：
 *   - 全部 Dockerfile（递归枚举，跳 .git/node_modules）的 FROM；
 *     阶段名引用（同文件 AS 定义）与 scratch 不计、只计数公示；
 *   - 仓库根 docker-compose*.yml 的 image:；带 ${…} 参数化者是本
 *     仓自产镜像（版本由部署参数决定，非上游基础镜像），跳过并
 *     计数公示；
 *   - workflow 中 docker run 的镜像参数（跳 flag 及其取值后首个
 *     位置参数）；
 *   - workflow 的 image: 键（job 的 container: 与 services: 下的
 *     镜像，R2-01-03 补面）；值带 ${…} 参数化者同自产口径跳过
 *     并计数公示。行首锚定提取：run 脚本串内的 image: 字样（如
 *     sed 改写 compose 的命令）不是 YAML 键、不入普查。
 * 全部须以 @sha256:<64 位 digest> 钉版。普查下限 CONTAINER_FLOOR
 * 与 USES_FLOOR 同口径：实测基线 12（FROM 7＋compose 2＋docker
 * run 2＋workflow image: 1，2026-11-05），合法增减时同步调整并
 * 在提交信息写明。 */
const CONTAINER_FLOOR = 12;
let containerTotal = 0;
let containerPinned = 0;
let stageSkipped = 0;
let paramSkipped = 0;

function judgeImage(where, ref) {
  containerTotal += 1;
  // A-R3-NEW-04：digest hex 大小写均可——新鲜度脚本早已归一化比对，
  // 形态门禁须同口径，大小写 hex pin 不得一门绿一门红。
  if (/@sha256:[0-9a-fA-F]{64}$/.test(ref)) {
    containerPinned += 1;
    return;
  }
  failures.push(
    `${where} 容器镜像 ${ref} 未以 @sha256:<64 位 digest> 钉版（A4-03）`,
  );
}

function walkDockerfiles(dir, out) {
  let entries;
  try {
    entries = readdirSync(dir, { withFileTypes: true });
  } catch {
    return out;
  }
  for (const e of entries) {
    if (e.name === ".git" || e.name === "node_modules") continue;
    const p = join(dir, e.name);
    if (e.isDirectory()) walkDockerfiles(p, out);
    else if (e.name === "Dockerfile" || e.name.startsWith("Dockerfile."))
      out.push(p);
  }
  return out;
}

for (const path of walkDockerfiles(root, [])) {
  const rel = path.slice(root.length + 1);
  const lines = readFileSync(path, "utf8").split("\n");
  const stages = new Set();
  for (const line of lines) {
    const m = line.match(/^\s*FROM\s+(?:--platform=\S+\s+)?\S+\s+AS\s+(\S+)/i);
    if (m) stages.add(m[1].toLowerCase());
  }
  lines.forEach((line, i) => {
    const m = line.match(/^\s*FROM\s+(?:--platform=\S+\s+)?(\S+)/i);
    if (!m) return;
    const ref = m[1];
    if (ref === "scratch" || stages.has(ref.toLowerCase())) {
      stageSkipped += 1;
      return;
    }
    judgeImage(`${rel}:${i + 1}`, ref);
  });
}

for (const name of readdirSync(root).sort()) {
  if (!/^docker-compose.*\.ya?ml$/.test(name)) continue;
  const lines = readFileSync(join(root, name), "utf8").split("\n");
  lines.forEach((line, i) => {
    const m = line.match(/^\s*image:\s*(\S+)\s*$/);
    if (!m) return;
    if (m[1].includes("${")) {
      paramSkipped += 1; // 本仓自产镜像，版本由部署参数决定
      return;
    }
    judgeImage(`${name}:${i + 1}`, m[1]);
  });
}

const DOCKER_RUN_VALUE_FLAGS = new Set([
  "-v", "--volume", "-e", "--env", "-w", "--workdir", "-u", "--user",
  "--name", "--network", "--net", "-p", "--publish", "--entrypoint",
  "--hostname", "--platform", "--pull", "-m", "--memory", "--cpus",
]);
for (const name of wfFiles) {
  if (!/\.ya?ml$/.test(name)) continue;
  const lines = readFileSync(join(wfDir, name), "utf8").split("\n");
  lines.forEach((line, i) => {
    const at = line.indexOf("docker run");
    if (at < 0 || line.trimStart().startsWith("#")) return;
    const toks = line.slice(at + "docker run".length).trim().split(/\s+/);
    let image = null;
    for (let k = 0; k < toks.length; k += 1) {
      const t = toks[k];
      if (t.startsWith("-")) {
        if (!t.includes("=") && DOCKER_RUN_VALUE_FLAGS.has(t)) k += 1;
        continue;
      }
      image = t.replace(/^["']|["']$/g, "");
      break;
    }
    if (image) judgeImage(`${name}:${i + 1} (docker run)`, image);
    else
      premiseFailures.push(
        `${name}:${i + 1} 含 docker run 但提取不到镜像参数——容器普查提取面失效（A4-03）`,
      );
  });
}

// R2-01-03：workflow 的 image: 键（container:/services:）普查。
// 此前容器普查只扫 Dockerfile FROM、根 compose image:、workflow
// docker run 三面，job container 与 services 的 image: 整面漏在
// 门外——ci-build.yml 的 PG 服务镜像虽已 digest 钉版，改回浮动
// tag 时无任何门会红。
for (const name of wfFiles) {
  if (!/\.ya?ml$/.test(name)) continue;
  const lines = readFileSync(join(wfDir, name), "utf8").split("\n");
  lines.forEach((line, i) => {
    if (!/^\s*image:/.test(line)) return;
    const m = line.match(/^\s*image:\s*(\S+)\s*$/);
    if (!m) {
      premiseFailures.push(
        `${name}:${i + 1} 含 image: 但提取不到镜像参数——容器普查提取面失效（A4-03/R2-01-03）`,
      );
      return;
    }
    const ref = m[1].replace(/^["']|["']$/g, "");
    if (ref.includes("${")) {
      paramSkipped += 1; // 参数化自产镜像，版本由表达式决定
      return;
    }
    judgeImage(`${name}:${i + 1} (workflow image:)`, ref);
  });
}

if (containerTotal === 0) {
  premiseFailures.push(
    "workflow-pins: 容器镜像普查为 0 处——Dockerfile/compose 缺失或提取面整体失效，禁止真空 PASS（A4-03）",
  );
} else if (containerTotal < CONTAINER_FLOOR) {
  premiseFailures.push(
    `workflow-pins: 容器镜像普查 ${containerTotal} 处低于登记下限 ${CONTAINER_FLOOR} 处——提取面失效或镜像引用被整体删改（A4-03）；若为合法增减，同步更新 CONTAINER_FLOOR 并在提交信息写明`,
  );
}
console.log(
  `workflow-pins: 容器镜像普查 ${containerTotal} 处（digest 钉版 ${containerPinned}、未钉版 ${containerTotal - containerPinned}、阶段引用跳过 ${stageSkipped}、参数化自产镜像跳过 ${paramSkipped}）`,
);

for (const f of premiseFailures) console.log(`PREMISE FAIL  ${f}`);
for (const f of failures) console.log(`FAIL  ${f}`);
console.log(
  `workflow-pins: uses 全集 ${total} 处（SHA 钉版 ${pinned}、docker digest 钉版 ${dockerPinned}、仓内本地 ${local}、未钉版 ${failures.length}）`,
);
if (premiseFailures.length > 0) {
  console.log("RESULT: FAIL (premise)");
  process.exit(2);
}
if (failures.length > 0) {
  console.log("RESULT: FAIL");
  process.exit(1);
}
console.log("RESULT: PASS");
