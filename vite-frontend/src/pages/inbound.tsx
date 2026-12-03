import type { RemoteSourceItem } from "@/api";
import type {
  BatchOperationFailure,
  InboundApiItem,
  KernelApiItem,
  KernelCapabilitiesApiData,
  NodeApiItem,
} from "@/api/types";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import toast from "react-hot-toast";
import { Copy, LayoutGrid, List } from "lucide-react";
import { useNavigate } from "react-router-dom";

import {
  batchDeleteInbounds,
  batchToggleInbounds,
  deleteInbound,
  getInboundDecryptFailures,
  getInboundList,
  getKernelCapabilities,
  getKernelList,
  getNodeList,
  getRemoteSources,
  probeInbounds,
  regenerateInbound,
  resetInboundTraffic,
  toggleInbound,
} from "@/api";
import {
  AnimatedPage,
  StaggerItem,
  StaggerList,
} from "@/components/animated-page";
import { BatchActionResultModal } from "@/components/batch-action-result-modal";
import { extractBatchFailures } from "@/api/error-message";
import { PageLoadingState } from "@/components/page-state";
import { SearchBar } from "@/components/search-bar";
import { useLocalStorageState } from "@/hooks/use-local-storage-state";
import { useTargetIdemKey } from "@/hooks/useIdemKey";
import { useVisiblePolling } from "@/hooks/use-visible-polling";
import { latestProbe } from "@/utils/latest-probe";
import {
  GroupHeader,
  groupItems,
  groupKeyOf,
  groupLabelOf,
  groupRank,
  useCollapsed,
} from "@/pages/inbound/group";
import { ActionSheet } from "@/pages/inbound/action-sheet";
import { SplitModal } from "@/pages/inbound/split-modal";
import {
  EXTERNAL_LABEL,
  ExternalEditModal,
  ImportModal,
} from "@/pages/inbound/external";
import { InboundFormModal } from "@/pages/inbound/inbound-form-modal";
import { type NodeHubState } from "@/pages/node-hub";
import { RelayModal } from "@/pages/inbound/relay-modal";
import { RemoteSourcesSection } from "@/pages/inbound/sources";
import { ShareModal, SubscriptionCard, copyText } from "@/pages/inbound/share";
import {
  type InboundForm,
  KERNEL_LABELS,
  KERNEL_STATUS,
  describeInbound,
  emptyForm,
  formFromItem,
  isIeplForm,
} from "@/pages/inbound/presets";
import { Button } from "@/shadcn-bridge/heroui/button";
import { Card, CardBody } from "@/shadcn-bridge/heroui/card";
import { Checkbox } from "@/shadcn-bridge/heroui/checkbox";
import { Chip } from "@/shadcn-bridge/heroui/chip";
import {
  Modal,
  ModalBody,
  ModalContent,
  ModalFooter,
  ModalHeader,
} from "@/shadcn-bridge/heroui/modal";
import { Switch } from "@/shadcn-bridge/heroui/switch";
import { formatTraffic } from "@/utils/traffic";

const modalBase =
  "!w-[calc(100%-32px)] !mx-auto sm:!w-full rounded-2xl overflow-hidden";

type ConfirmAction = "delete" | "regenerate" | "reset";

interface BatchResultModalState {
  failures: BatchOperationFailure[];
  open: boolean;
  summary: string;
  title: string;
}

const EMPTY_BATCH_RESULT_MODAL_STATE: BatchResultModalState = {
  failures: [],
  open: false,
  summary: "",
  title: "",
};

type PageTab = "inbounds" | "sources" | "sub";

const TAB_KEY = "ovo_inbound_tab";

/** Remembers the selected tab; a convenience only, so storage errors are ignored. */
function usePageTab(): [PageTab, (t: PageTab) => void] {
  const [tab, setTabState] = useState<PageTab>(() => {
    try {
      const v = localStorage.getItem(TAB_KEY);

      return v === "sources" ? v : "inbounds";
    } catch {
      return "inbounds";
    }
  });
  const setTab = useCallback((t: PageTab) => {
    setTabState(t);
    try {
      localStorage.setItem(TAB_KEY, t);
    } catch {
      // Ignored.
    }
  }, []);

  return [tab, setTab];
}

const CONFIRM_TEXT: Record<
  ConfirmAction,
  { title: string; body: string; button: string; color: "danger" | "warning" }
> = {
  delete: {
    title: "删除入站",
    body: "删除后节点上的该服务会立即停止，且无法恢复。",
    button: "确认删除",
    color: "danger",
  },
  regenerate: {
    title: "重新生成密钥",
    body: "会重新生成 UUID / 密码 / Reality 密钥，已有客户端需要重新导入配置。",
    button: "重新生成",
    color: "warning",
  },
  reset: {
    title: "重置流量",
    body: "将该入站的上传和下载流量清零。",
    button: "重置",
    color: "warning",
  },
};

function detailRows(item: InboundApiItem): Array<[string, string]> {
  // DB-2: shareAddress is the backend-resolved address for the inbound's
  // chosen mode (auto / node IPv4 / node IPv6 / custom).
  const host = item.shareAddress || item.shareHost || item.nodeServerIp;

  if (item.importedParams) {
    return [
      ["地址", host],
      ["端口", String(item.port)],
      ["协议", describeInbound(item)],
      ...item.importedParams,
    ];
  }
  const rows: Array<[string, string]> = [
    ["地址", host],
    ["端口", String(item.port)],
    ["协议", describeInbound(item)],
  ];
  const s = item.settings;
  const t = item.transport;
  const sec = item.security;

  if (s.uuid) rows.push(["UUID", s.uuid]);
  if (s.username) rows.push(["用户名", s.username]);
  if (s.flow) rows.push(["Flow", s.flow]);
  // IRL-6：「参数」面自述供手动配置，ENC 入站却整段缺席——照表手配
  // （encryption=none）必然握手失败。这里如实列 ENC 状态，并把客户端
  // encryption 派生串的唯一出处点名（服务端密钥单向派生，前端与本表
  // 都给不出该串），不许用户照着一张缺行的表去手配。
  if (s.encryptionAuth) {
    const authLabel =
      s.encryptionAuth === "mlkem768"
        ? "ML-KEM-768（后量子）"
        : s.encryptionAuth === "x25519"
          ? "X25519"
          : s.encryptionAuth;
    const modeLabel =
      { native: "native 原生", xorpub: "xorpub 公钥混淆", random: "random 全随机" }[
        s.encryptionMode ?? "native"
      ] ?? s.encryptionMode;

    rows.push(["VLESS 加密（ENC）", `已开启 · ${authLabel} · ${modeLabel}`]);
    rows.push([
      "客户端 encryption",
      "由服务端密钥派生，本参数表不含该串；请用「分享」的链接/二维码导入，照表手配（encryption=none）连不上",
    ]);
  }
  if (s.method) rows.push(["加密方式", s.method]);
  if (s.password) rows.push(["密码", s.password]);
  if (s.masquerade) rows.push(["伪装网站", s.masquerade]);
  if (s.portHopping) rows.push(["端口跳跃", `${s.portHopping}（UDP）`]);
  if (t.path) rows.push(["路径", t.path]);
  if (t.host) rows.push(["Host", t.host]);
  if (t.serviceName) rows.push(["serviceName", t.serviceName]);
  if (t.mode) rows.push(["XHTTP 模式", t.mode]);
  if (sec.sni) {
    rows.push([
      sec.type === "shadowtls" ? "ShadowTLS 伪装网站" : "SNI",
      sec.sni,
    ]);
  }
  if (sec.shadowTlsPassword) {
    rows.push(["ShadowTLS 密码", sec.shadowTlsPassword]);
    rows.push(["ShadowTLS 版本", "3"]);
  }
  if (sec.fingerprint) rows.push(["指纹 (fp)", sec.fingerprint]);
  if (sec.realityPublicKey)
    rows.push(["Reality 公钥 (pbk)", sec.realityPublicKey]);
  if (sec.realityShortIds?.length) {
    rows.push(["shortId (sid)", sec.realityShortIds[0]]);
  }
  if (sec.type === "tls" && sec.certMode === "self") {
    rows.push(["证书", "自签（客户端需允许不安全证书或固定证书）"]);
  }
  if (sec.type === "tls" && sec.certMode === "acme") {
    rows.push([
      "证书",
      `自动申请（${sec.acmeDns ? `${sec.acmeDns} DNS 验证` : "HTTP 验证"}）`,
    ]);
  }

  return rows;
}

// R3-P1-1：坏行待重录字段的面板文案——后端 EncryptedFields 只给
// 字段名（不含值），这里翻成用户能看懂的名字；自签私钥表单里没
// 有录入框，须单独点名出路（改投证书文件/自动申请，或删除重建）。
const RERECORD_FIELD_LABELS: Record<string, string> = {
  "settings.encryptionSecret": "服务端密钥",
  "security.realityPrivateKey": "Reality 私钥",
  "security.keyPem": "自签证书私钥",
  "security.acmeDnsKey": "ACME DNS Key",
  "security.acmeDnsSecret": "ACME DNS Secret",
};

function rerecordLabels(item: InboundApiItem): string[] {
  return (item.encryptedFields ?? []).map(
    (f) => RERECORD_FIELD_LABELS[f] ?? f,
  );
}

function rerecordNotice(item: InboundApiItem): string {
  const labels = rerecordLabels(item);
  const base =
    labels.length > 0
      ? `此行服务端密钥无法用当前密钥解密，请重新录入${labels.join("、")}后保存，留空保存会被拒绝。`
      : "此行服务端密钥无法用当前密钥解密，请重新录入密钥后保存，留空保存会被拒绝。";
  return (item.encryptedFields ?? []).includes("security.keyPem")
    ? `${base}其中自签证书私钥在表单里没有录入框：改投证书文件或自动申请，或删除此行重建。`
    : base;
}

export default function InboundPage() {
  const [loading, setLoading] = useState(true);
  const [caps, setCaps] = useState<KernelCapabilitiesApiData | null>(null);
  // IRL-3：能力/列表加载失败必须与「真空」可区分——capsFailed 驱动表单
  // 弹窗内的明示，loadFailed 驱动页级横幅与空状态改判（失败不装空）。
  const [capsFailed, setCapsFailed] = useState(false);
  const [loadFailed, setLoadFailed] = useState(false);
  // R3-P1-1：密钥解不开的坏行（列表 fail-closed 时的逃生口）。null =
  // 未拉取/已清除（列表正常或失败原因不是密钥）；[] = 拉到了但
  // 为空（坏行可能已被删）；failed = 发现口本身没取到。
  const [decryptFailures, setDecryptFailures] = useState<
    InboundApiItem[] | null
  >(null);
  const [decryptFailuresFailed, setDecryptFailuresFailed] = useState(false);
  // R3-P1-1：从坏行表打开重录时，编辑框顶部的待重录提示；正常
  // 新建/编辑不带。
  const [decryptNotice, setDecryptNotice] = useState<string | null>(null);
  const [nodes, setNodes] = useState<NodeApiItem[]>([]);
  const [kernels, setKernels] = useState<KernelApiItem[]>([]);
  const [inbounds, setInbounds] = useState<InboundApiItem[]>([]);
  const [viewMode, setViewMode] = useLocalStorageState<"list" | "grid">(
    "inbound-view-mode",
    "list",
  );
  const [isCollapsed, toggleCollapsed] = useCollapsed();
  const [searchKeyword, setSearchKeyword] = useLocalStorageState(
    "inbound-search-keyword",
    "",
  );
  const [isSearchVisible, setIsSearchVisible] = useState(false);
  const [nodeFilter, setNodeFilter] = useState("");
  const [tab, setTab] = usePageTab();
  const navigate = useNavigate();
  const [sheetFor, setSheetFor] = useState<number | null>(null);
  const [importOpen, setImportOpen] = useState(false);
  const [externalEdit, setExternalEdit] = useState<InboundApiItem | null>(null);

  const [formOpen, setFormOpen] = useState(false);
  const [formInitial, setFormInitial] = useState<InboundForm>(() =>
    emptyForm(null),
  );
  const [details, setDetails] = useState<InboundApiItem | null>(null);
  const [sharing, setSharing] = useState<InboundApiItem | null>(null);
  const [relaying, setRelaying] = useState<InboundApiItem | null>(null);
  const [splitting, setSplitting] = useState<InboundApiItem | null>(null);
  const [confirm, setConfirm] = useState<{
    action: ConfirmAction;
    item: InboundApiItem;
  } | null>(null);
  const [confirmLoading, setConfirmLoading] = useState(false);
  // C1-06：重新生成密钥（凭据轮换）的幂等键，按入站目标绑定——
  // 超时后在同一弹窗重试复用同键，后端回放首轮回执不二次轮换。
  const { keyFor: regenKeyFor, clearTargetIdemKey: clearRegenKey } =
    useTargetIdemKey();
  const [toggling, setToggling] = useState<number | null>(null);
  const [selectMode, setSelectMode] = useState(false);
  const [selectedIds, setSelectedIds] = useState<Set<number>>(new Set());
  const [batchDeleteOpen, setBatchDeleteOpen] = useState(false);
  const [batchResultModal, setBatchResultModal] =
    useState<BatchResultModalState>(EMPTY_BATCH_RESULT_MODAL_STATE);
  const [batchDeleting, setBatchDeleting] = useState(false);
  const [batchToggling, setBatchToggling] = useState(false);
  const [probing, setProbing] = useState(false);
  const [sources, setSources] = useState<RemoteSourceItem[]>([]);

  // loadData 代次：并发调用时只有最新一次的结果可以落 state，防旧快照乱序覆盖
  const loadSeqRef = useRef(0);
  // initial 代次单独计数：loading 只由最新一次 initial 调用清除，
  // 非初始调用顶替数据代次时不能把 loading 永久留住
  const loadInitialSeqRef = useRef(0);

  const loadData = useCallback(
    async (initial = false) => {
      const seq = (loadSeqRef.current += 1);
      const initialSeq = initial ? (loadInitialSeqRef.current += 1) : 0;

      if (initial) setLoading(true);
      try {
        const [capsRes, nodeRes, kernelRes, inboundRes, sourceRes] =
          await Promise.all([
            getKernelCapabilities(),
            getNodeList(),
            getKernelList(),
            getInboundList(),
            getRemoteSources(),
          ]);

        if (loadSeqRef.current !== seq) {
          return;
        }

        // R3-P1-1：入站列表因密钥解不开而 fail-closed 时（回执点名
        // 密钥），自动拉坏行发现口，页上给出逐行删除/重录逃生口；
        // 列表正常或失败原因不是密钥时，不留旧表。
        if (inboundRes.code !== 0 && (inboundRes.msg ?? "").includes("密钥")) {
          try {
            const failRes = await getInboundDecryptFailures();

            if (loadSeqRef.current !== seq) {
              return;
            }
            if (failRes.code === 0) {
              setDecryptFailures(failRes.data ?? []);
              setDecryptFailuresFailed(false);
            } else {
              setDecryptFailures(null);
              setDecryptFailuresFailed(true);
            }
          } catch {
            if (loadSeqRef.current !== seq) {
              return;
            }
            setDecryptFailures(null);
            setDecryptFailuresFailed(true);
          }
        } else {
          setDecryptFailures(null);
          setDecryptFailuresFailed(false);
        }

        if (capsRes.code === 0) setCaps(capsRes.data);
        // IRL-3：能力加载失败不再静默——置位后表单弹窗明示、页级横幅
        // 点名；任一次加载成功即清除（轮询自愈）。静默轮询失败且已有
        // 旧 caps 时不翻标记（选项仍按旧数据可用，不假报不可用）。
        if (capsRes.code === 0) {
          setCapsFailed(false);
        } else if (initial) {
          setCapsFailed(true);
        }
        if (initial) {
          setLoadFailed(
            [capsRes, nodeRes, kernelRes, inboundRes, sourceRes].some(
              (r) => r.code !== 0,
            ),
          );
        }
        if (sourceRes.code === 0) setSources(sourceRes.data ?? []);
        if (nodeRes.code === 0) setNodes(nodeRes.data || []);
        if (kernelRes.code === 0) setKernels(kernelRes.data || []);
        if (inboundRes.code === 0) {
          const rows = inboundRes.data || [];

          // DB-4：列表回包可能比刚完成的手动/重连探测旧——按
          // checkedAt 取新合并，旧快照不覆盖更新的探测结果。
          setInbounds((prev) => {
            const previous = new Map(prev.map((i) => [i.id, i]));

            return rows.map((i) => ({
              ...i,
              probe: latestProbe(i.probe, previous.get(i.id)?.probe),
            }));
          });
          setSelectedIds((prev) => {
            if (prev.size === 0) return prev;
            const alive = new Set(rows.map((i) => i.id));

            return new Set([...prev].filter((id) => alive.has(id)));
          });
        } else if (initial) {
          // 非初始（轮询/操作后刷新）失败静默，避免故障期每 30s toast 刷屏
          toast.error(inboundRes.msg || "获取入站列表失败");
        }
      } catch {
        if (initial && loadSeqRef.current === seq) {
          toast.error("加载数据失败");
          setCapsFailed(true);
          setLoadFailed(true);
        }
      } finally {
        if (initial && loadInitialSeqRef.current === initialSeq) {
          setLoading(false);
        }
      }
    },
    [setTab],
  );

  useEffect(() => {
    loadData(true);
  }, [loadData]);

  // DB-3：15 秒可见性轮询（原 30 秒
  // 无条件轮询）——页面隐藏/离线时不刷，回前台立即补一次。
  useVisiblePolling(useCallback(() => loadData(false), [loadData]));

  const nodeOptions = useMemo(() => {
    const map = new Map<string, string>();

    for (const i of inbounds) {
      map.set(groupKeyOf(i), groupLabelOf(i));
    }

    return [...map.entries()].sort((a, b) => a[1].localeCompare(b[1], "zh-CN"));
  }, [inbounds]);

  const filtered = useMemo(() => {
    const kw = searchKeyword.trim().toLowerCase();

    return inbounds.filter(
      (i) =>
        (!nodeFilter || groupKeyOf(i) === nodeFilter) &&
        (!kw ||
          [i.name, i.nodeName, i.protocol, String(i.port), i.remark]
            .join(" ")
            .toLowerCase()
            .includes(kw)),
    );
  }, [inbounds, searchKeyword, nodeFilter]);

  // Grouped by server, imported nodes last; one group shows as a flat list.
  const inboundGroups = groupItems(filtered, groupKeyOf, (_key, i) =>
    groupLabelOf(i),
  ).sort((a, b) => groupRank(a.key) - groupRank(b.key));
  const grouped = new Set(inbounds.map(groupKeyOf)).size > 1;

  const openCreate = () => {
    setDecryptNotice(null);
    const firstKernelNode = kernels[0]?.nodeId;

    setFormInitial(
      emptyForm(caps, firstKernelNode ? String(firstKernelNode) : ""),
    );
    setFormOpen(true);
  };

  const openEdit = (item: InboundApiItem) => {
    setDecryptNotice(null);
    setFormInitial(formFromItem(item));
    setFormOpen(true);
  };

  // R3-P1-1：坏行重录——发现口回包与列表同形（含非密钥快照），可
  // 直接用已有编辑框、走已有重录口；快照不完整（snapshotOk 为
  // false）或导入行不给重录入口（见坏行表），这里不再二次拦截。
  const openRerecord = (item: InboundApiItem) => {
    setDecryptNotice(rerecordNotice(item));
    setFormInitial(formFromItem(item));
    setFormOpen(true);
  };

  // Kernels live under 节点 → 内核.
  const handleInstallFromForm = useCallback(
    (nodeId: number, kernelType: string) => {
      setFormOpen(false);
      navigate("/node", {
        state: { install: { nodeId, kernelType } } satisfies NodeHubState,
      });
    },
    [navigate],
  );

  const handleToggle = async (item: InboundApiItem) => {
    setToggling(item.id);
    try {
      const res = await toggleInbound(item.id, !item.enabled);

      if (res.code !== 0) {
        toast.error(res.msg || "操作失败");
      } else if (res.msg && res.msg !== "操作成功") {
        toast(res.msg, { icon: "⚠️" });
      }
      await loadData(false);
    } finally {
      setToggling(null);
    }
  };

  const runConfirm = async () => {
    if (!confirm || confirmLoading) return;
    setConfirmLoading(true);
    try {
      const { action, item } = confirm;
      const res =
        action === "delete"
          ? await deleteInbound(item.id)
          : action === "regenerate"
            ? await regenerateInbound(item.id, regenKeyFor(item.id))
            : await resetInboundTraffic(item.id);

      if (res.code !== 0) {
        toast.error(res.msg || "操作失败");

        return;
      }
      if (action === "regenerate") clearRegenKey();
      if (res.msg && res.msg !== "操作成功") {
        toast(res.msg, { icon: "⚠️" });
      } else {
        toast.success("操作成功");
      }
      setConfirm(null);
      await loadData(false);
    } finally {
      setConfirmLoading(false);
    }
  };

  const allFilteredSelected =
    filtered.length > 0 && filtered.every((i) => selectedIds.has(i.id));

  const toggleSelect = (id: number) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);

      if (next.has(id)) next.delete(id);
      else next.add(id);

      return next;
    });
  };

  const toggleSelectAll = () => {
    setSelectedIds((prev) => {
      const next = new Set(prev);

      for (const i of filtered) {
        if (allFilteredSelected) next.delete(i.id);
        else next.add(i.id);
      }

      return next;
    });
  };

  const exitSelectMode = () => {
    setSelectMode(false);
    setSelectedIds(new Set());
  };

  const runBatchDelete = async () => {
    // F-L6-01 自复扫补遗：与 forward/tunnel 批量删除同口径补入口复核
    // （此前只有确认按钮的 isLoading 渲染状态）。
    if (selectedIds.size === 0 || batchDeleting) return;
    setBatchDeleting(true);
    try {
      const res = await batchDeleteInbounds([...selectedIds]);

      if (res.code !== 0) {
        toast.error(res.msg || "删除失败");

        return;
      }
      const { successCount = 0, failCount = 0 } = res.data ?? {};
      // 后端逐条回填 failures（id/name/reason）：部分失败时必须把明细
      // 呈现给用户，只报计数无法定位失败项与原因（与 forward/tunnel
      // 页的 BatchActionResultModal 范式对齐）。
      const failures = extractBatchFailures(res.data);

      if (res.msg && res.msg !== "操作成功") {
        toast(res.msg, { icon: "⚠️" });
      } else if (failCount > 0) {
        toast(`已删除 ${successCount} 个，${failCount} 个失败`, {
          icon: "⚠️",
        });
      } else {
        toast.success(`已删除 ${successCount} 个入站`);
      }
      if (failCount > 0 && failures.length > 0) {
        setBatchResultModal({
          failures,
          open: true,
          summary: `成功 ${successCount} 项，失败 ${failCount} 项`,
          title: "批量删除结果",
        });
      }
      setBatchDeleteOpen(false);
      exitSelectMode();
      await loadData(false);
    } catch {
      toast.error("删除失败");
    } finally {
      setBatchDeleting(false);
    }
  };

  const runBatchToggle = async (enabled: boolean) => {
    if (selectedIds.size === 0 || batchToggling) return;
    setBatchToggling(true);
    try {
      const res = await batchToggleInbounds([...selectedIds], enabled);

      if (res.code !== 0) {
        toast.error(res.msg || "操作失败");

        return;
      }
      const { successCount = 0, failCount = 0 } = res.data ?? {};
      const verb = enabled ? "启用" : "停用";
      const failures = extractBatchFailures(res.data);

      if (res.msg && res.msg !== "操作成功") {
        toast(res.msg, { icon: "⚠️" });
      } else if (failCount > 0) {
        toast(`已${verb} ${successCount} 个，${failCount} 个失败`, {
          icon: "⚠️",
        });
      } else {
        toast.success(`已${verb} ${successCount} 个入站`);
      }
      if (failCount > 0 && failures.length > 0) {
        setBatchResultModal({
          failures,
          open: true,
          summary: `成功 ${successCount} 项，失败 ${failCount} 项`,
          title: enabled ? "批量启用结果" : "批量停用结果",
        });
      }
      exitSelectMode();
      await loadData(false);
    } catch {
      toast.error("操作失败");
    } finally {
      setBatchToggling(false);
    }
  };

  const hasExternal = inbounds.some((i) => i.external);

  const runProbe = async () => {
    setProbing(true);
    try {
      const res = await probeInbounds();

      if (res.code !== 0) {
        toast.error(res.msg || "检测失败");

        return;
      }
      const allResults = Object.values(res.data ?? {});
      const results = allResults.filter((p) => !p.skipped);
      const down = results.filter((p) => !p.ok).length;

      // E2-05：全部结果被 skipped（UDP-only 协议不支持面板侧探测）
      // 时旧分支落进成功文案，报出「0 个导入节点都能连接」的虚假
      // 成功——未实测任何节点不得报可达，先按实测数分流。
      if (results.length === 0) {
        toast(
          allResults.length === 0
            ? "没有可检测的导入节点"
            : `全部 ${allResults.length} 个导入节点均不支持面板侧探测（UDP 协议），未实际检测`,
          { icon: "⚠️" },
        );
      } else if (down > 0) {
        toast(`${results.length - down} 个可连接，${down} 个连不上`, {
          icon: "⚠️",
        });
      } else {
        toast.success(`${results.length} 个导入节点都能连接`);
      }
      await loadData(false);
    } catch {
      toast.error("检测失败");
    } finally {
      setProbing(false);
    }
  };

  const listGridClass =
    viewMode === "grid"
      ? "grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-3"
      : "grid grid-cols-1 2xl:grid-cols-2 gap-2";

  const renderInbound = (item: InboundApiItem) => {
    // R15-X-02 修复中发现：外部入站首轮探测未完成时 probe 为 null；
    // 旧式 `!item.probe?.skipped` 在 probe=null 时为真，会把 null 原样
    // 赋给 probe，随后 `probe !== undefined && !probe.ok` 读 null.ok
    // 抛错、整页空白。null 与 undefined 在此同义为“暂无探测结果”。
    const probe =
      item.external && item.probe && !item.probe.skipped
        ? item.probe
        : undefined;
    const unreachable = item.enabled && probe !== undefined && !probe.ok;
    // IRL-2：导入入站没有面板侧内核状态，无可用探测结果（从未检测，
    // 或后端对 UDP 类恒 skipped）时旧推导靠 `item.external ||` 恒真报
    // 「运行中」绿点——未实测冒充在跑。改为：external 的 running 必须
    // 有真实 probe.ok 背书；无背书时呈「未实测」中性警告态。
    const untested = item.external && item.enabled && !probe;
    const probeSkipped = Boolean(item.probe?.skipped);
    const running =
      item.enabled &&
      !unreachable &&
      (item.external
        ? probe !== undefined
        : item.kernelStatus === "running");
    const kernelBad =
      item.enabled && !item.external && item.kernelStatus !== "running";
    // The group header already names the server.
    const where = item.external
      ? grouped
        ? item.listen
        : EXTERNAL_LABEL
      : grouped
        ? (KERNEL_LABELS[item.kernelType] ?? item.kernelType)
        : item.nodeName;

    const selected = selectMode && selectedIds.has(item.id);
    const activate = () =>
      selectMode ? toggleSelect(item.id) : setSheetFor(item.id);
    const dotClass = unreachable
      ? "bg-danger"
      : running
        ? "bg-success"
        : item.enabled
          ? "bg-warning"
          : "bg-default-300";
    const stateText = unreachable
      ? probe?.error || "连不上"
      : running
        ? probe
          ? `可连接 · ${probe.latencyMs} ms`
          : "运行中"
        : untested
          ? probeSkipped
            ? "未实测（不支持探测）"
            : "未实测"
          : item.enabled
            ? `内核${KERNEL_STATUS[item.kernelStatus]?.label ?? "异常"}`
            : "已停用";

    if (viewMode === "grid") {
      return (
        <div
          key={item.id}
          aria-pressed={selectMode ? selected : undefined}
          className={`flex cursor-pointer flex-col gap-3 rounded-2xl border p-4 text-left shadow-sm transition-colors ${
            selected
              ? "border-primary bg-primary-500/10"
              : "glass-card hover:bg-white/40"
          }`}
          role="button"
          tabIndex={0}
          onClick={activate}
          onKeyDown={(e) => {
            if (e.target !== e.currentTarget) return;
            if (e.key === "Enter" || e.key === " ") {
              e.preventDefault();
              activate();
            }
          }}
        >
          <div className="flex items-start gap-2">
            {selectMode && (
              <div
                className="flex shrink-0 pt-0.5"
                role="presentation"
                onClick={(e) => e.stopPropagation()}
              >
                <Checkbox
                  aria-label={`选择 ${item.name}`}
                  isSelected={selected}
                  onValueChange={() => toggleSelect(item.id)}
                />
              </div>
            )}
            <div className="min-w-0 flex-1">
              <div className="truncate font-semibold">{item.name}</div>
              <div className="mt-0.5 flex items-center gap-1.5 text-xs font-semibold text-foreground">
                <span className={`h-2 w-2 shrink-0 rounded-full ${dotClass}`} />
                <span
                  className={`truncate ${unreachable ? "text-danger-700" : kernelBad || untested ? "text-warning-700" : ""}`}
                >
                  {stateText}
                </span>
              </div>
            </div>
            {!selectMode && (
              <div
                className="shrink-0"
                role="presentation"
                onClick={(e) => e.stopPropagation()}
              >
                <Switch
                  aria-label={`${item.enabled ? "停用" : "启用"} ${item.name}`}
                  isDisabled={toggling === item.id}
                  isSelected={item.enabled}
                  size="sm"
                  onValueChange={() => handleToggle(item)}
                />
              </div>
            )}
          </div>
          <div className="flex flex-wrap gap-1.5">
            <Chip color="primary" size="sm" variant="flat">
              {describeInbound(item)}
            </Chip>
            {isIeplForm(item) && (
              <Chip color="danger" size="sm" variant="flat">
                IEPL专用
              </Chip>
            )}
            <span className="rounded-full bg-tray px-2 py-0.5 text-xs font-semibold text-foreground">
              端口 {item.port}
            </span>
            {where && (
              <span className="max-w-full truncate rounded-full bg-tray px-2 py-0.5 text-xs font-semibold text-foreground">
                {where}
              </span>
            )}
            {item.outboundIpStrategy && item.outboundIpStrategy !== "auto" && (
              <Chip color="primary" size="sm" variant="flat">
                {
                  {
                    ipv4_only: "IPv4 出站",
                    ipv6_only: "IPv6 出站",
                    prefer_ipv4: "优先 IPv4",
                    prefer_ipv6: "优先 IPv6",
                  }[item.outboundIpStrategy]
                }
              </Chip>
            )}
            {item.relayCount > 0 && (
              <Chip color="secondary" size="sm" variant="flat">
                {item.relayCount} 条中转
              </Chip>
            )}
            {(item.relayInvalidCount ?? 0) > 0 && (
              <Chip
                color="warning"
                size="sm"
                title="底层转发已删除或已停用，这些中转不会产生流量"
                variant="flat"
              >
                {item.relayInvalidCount} 条中转已失效
              </Chip>
            )}
            {item.outboundId > 0 &&
              (item.outboundMissing ? (
                <Chip
                  className="max-w-full"
                  color="danger"
                  size="sm"
                  variant="flat"
                >
                  出站节点已删除
                </Chip>
              ) : (
                <>
                  <Chip color="success" size="sm" variant="flat">
                    链式
                  </Chip>
                  {item.outboundName && (
                    <Chip
                      className="max-w-full"
                      color="success"
                      size="sm"
                      title={item.outboundName}
                      variant="light"
                    >
                      <span className="truncate">{item.outboundName}</span>
                    </Chip>
                  )}
                </>
              ))}
            {item.splitRules?.length > 0 && (
              <Chip color="primary" size="sm" variant="flat">
                分流 {item.splitRules.length} 条
              </Chip>
            )}
            {item.relayOnly && (
              <span className="rounded-full bg-tray px-2 py-0.5 text-xs font-semibold text-foreground">
                仅中转
              </span>
            )}
            {item.acceptProxyProtocol && (
              <Chip size="sm" variant="flat">
                真实 IP
              </Chip>
            )}
            {item.relayWhitelist && (
              <Chip color="warning" size="sm" variant="flat">
                白名单
              </Chip>
            )}
            {item.meteringActive && (
              <Chip color="success" size="sm" variant="flat">
                计量中
              </Chip>
            )}
          </div>
          {!item.external && (
            <div className="grid grid-cols-2 gap-2 text-center font-mono text-xs font-semibold">
              <div className="rounded-lg glass-inset py-1.5">
                ↑ {formatTraffic(item.uploadBytes)}
              </div>
              <div className="rounded-lg glass-inset py-1.5">
                ↓ {formatTraffic(item.downloadBytes)}
              </div>
            </div>
          )}
          {!selectMode && (
            <div
              className={`grid gap-2 ${item.external ? "grid-cols-3" : "grid-cols-4"}`}
              role="presentation"
              onClick={(e) => e.stopPropagation()}
            >
              <Button
                color="primary"
                size="sm"
                variant="flat"
                onPress={() => setSharing(item)}
              >
                分享
              </Button>
              <Button
                color="secondary"
                size="sm"
                variant="flat"
                onPress={() => setRelaying(item)}
              >
                中转
              </Button>
              <Button
                size="sm"
                variant="flat"
                onPress={() => setSheetFor(item.id)}
              >
                更多
              </Button>
            </div>
          )}
        </div>
      );
    }

    return (
      <div
        key={item.id}
        aria-pressed={selectMode ? selected : undefined}
        className={`group flex w-full cursor-pointer items-center gap-3 rounded-xl border px-3 py-2.5 text-left transition-colors ${
          selected
            ? "border-primary bg-primary-500/10"
            : "glass-card hover:bg-white/40"
        }`}
        role="button"
        tabIndex={0}
        onClick={activate}
        onKeyDown={(e) => {
          if (e.target !== e.currentTarget) return;
          if (e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            activate();
          }
        }}
      >
        {selectMode && (
          <div
            className="flex shrink-0"
            role="presentation"
            onClick={(e) => e.stopPropagation()}
          >
            <Checkbox
              aria-label={`选择 ${item.name}`}
              isSelected={selected}
              onValueChange={() => toggleSelect(item.id)}
            />
          </div>
        )}
        <span
          className={`h-2 w-2 shrink-0 rounded-full ${
            unreachable
              ? "bg-danger"
              : running
                ? "bg-success"
                : item.enabled
                  ? "bg-warning"
                  : "bg-default-300"
          }`}
          title={
            unreachable
              ? `连不上：${probe?.error ?? ""}`
              : running
                ? probe
                  ? `可连接 · ${probe.latencyMs} ms`
                  : "运行中"
                : untested
                  ? probeSkipped
                    ? "未实测（UDP 类入站不支持面板探测）"
                    : "未实测（点「检测」实测连通性）"
                  : item.enabled
                    ? `内核${KERNEL_STATUS[item.kernelStatus]?.label ?? "异常"}`
                    : "已停用"
          }
        />
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5">
            <span className="truncate font-medium">{item.name}</span>
            {isIeplForm(item) && (
              <Chip
                className="shrink-0 whitespace-nowrap"
                color="danger"
                size="sm"
                variant="flat"
              >
                IEPL专用
              </Chip>
            )}
            {item.outboundIpStrategy && item.outboundIpStrategy !== "auto" && (
              <Chip
                className="shrink-0 whitespace-nowrap"
                color="primary"
                size="sm"
                variant="flat"
              >
                {
                  {
                    ipv4_only: "IPv4 出站",
                    ipv6_only: "IPv6 出站",
                    prefer_ipv4: "优先 IPv4",
                    prefer_ipv6: "优先 IPv6",
                  }[item.outboundIpStrategy]
                }
              </Chip>
            )}
            {item.relayCount > 0 && (
              <Chip
                className="shrink-0 whitespace-nowrap"
                color="secondary"
                size="sm"
                variant="flat"
              >
                {item.relayCount} 中转
              </Chip>
            )}
            {(item.relayInvalidCount ?? 0) > 0 && (
              <Chip
                className="shrink-0 whitespace-nowrap"
                color="warning"
                size="sm"
                title="底层转发已删除或已停用，这些中转不会产生流量"
                variant="flat"
              >
                {item.relayInvalidCount} 条已失效
              </Chip>
            )}
            {item.outboundId > 0 &&
              (item.outboundMissing ? (
                <Chip
                  className="shrink-0 whitespace-nowrap"
                  color="danger"
                  size="sm"
                  title="出站节点已删除"
                  variant="flat"
                >
                  出站已删除
                </Chip>
              ) : (
                <>
                  <Chip
                    className="shrink-0 whitespace-nowrap"
                    color="success"
                    size="sm"
                    title={`经 ${item.outboundName} 出站`}
                    variant="flat"
                  >
                    链式
                  </Chip>
                  {item.outboundName && (
                    <Chip
                      className="max-w-40 shrink-0 whitespace-nowrap"
                      color="success"
                      size="sm"
                      title={item.outboundName}
                      variant="light"
                    >
                      <span className="truncate">{item.outboundName}</span>
                    </Chip>
                  )}
                </>
              ))}
            {item.splitRules?.length > 0 && (
              <Chip
                className="shrink-0 whitespace-nowrap"
                color="primary"
                size="sm"
                variant="flat"
              >
                分流
              </Chip>
            )}
            {item.relayOnly && (
              <Chip
                className="shrink-0 whitespace-nowrap"
                size="sm"
                variant="flat"
              >
                仅中转
              </Chip>
            )}
            {item.acceptProxyProtocol && (
              <Chip
                className="shrink-0 whitespace-nowrap"
                size="sm"
                variant="flat"
              >
                真实 IP
              </Chip>
            )}
            {item.relayWhitelist && (
              <Chip
                className="shrink-0 whitespace-nowrap"
                color="warning"
                size="sm"
                variant="flat"
              >
                白名单
              </Chip>
            )}
            {item.meteringActive && (
              <Chip
                className="shrink-0 whitespace-nowrap"
                color="success"
                size="sm"
                variant="flat"
              >
                计量中
              </Chip>
            )}
            {kernelBad && (
              <Chip color="warning" size="sm" variant="flat">
                内核{KERNEL_STATUS[item.kernelStatus]?.label ?? "异常"}
              </Chip>
            )}
            {unreachable && (
              <Chip
                className="shrink-0 whitespace-nowrap"
                color="danger"
                size="sm"
                variant="flat"
              >
                {probe?.error || "连不上"}
              </Chip>
            )}
          </div>
          <div className="truncate text-xs font-semibold text-foreground">
            {describeInbound(item)} · {item.port}
            {where ? ` · ${where}` : ""}
            {item.enabled && probe?.ok ? ` · ${probe.latencyMs} ms` : ""}
            <span className="sm:hidden">
              {" "}
              · {formatTraffic(item.uploadBytes + item.downloadBytes)}
            </span>
          </div>
        </div>
        <div className="hidden shrink-0 text-right font-mono text-xs font-semibold text-foreground sm:block">
          <div>↑ {formatTraffic(item.uploadBytes)}</div>
          <div>↓ {formatTraffic(item.downloadBytes)}</div>
        </div>
        <div
          className={`hidden shrink-0 gap-1 opacity-0 transition-opacity focus-within:opacity-100 group-hover:opacity-100 ${selectMode ? "" : "md:flex"}`}
          role="presentation"
          onClick={(e) => e.stopPropagation()}
        >
          <Button
            color="primary"
            size="sm"
            variant="flat"
            onPress={() => setSharing(item)}
          >
            分享
          </Button>
          <Button
            color="secondary"
            size="sm"
            variant="flat"
            onPress={() => setRelaying(item)}
          >
            中转
          </Button>
        </div>
        <div
          className={`shrink-0 ${selectMode ? "hidden" : ""}`}
          role="presentation"
          onClick={(e) => e.stopPropagation()}
        >
          <Switch
            isDisabled={toggling === item.id}
            isSelected={item.enabled}
            size="sm"
            onValueChange={() => handleToggle(item)}
          />
        </div>
      </div>
    );
  };

  if (loading) {
    return <PageLoadingState message="正在加载..." />;
  }

  const sheetItem = inbounds.find((i) => i.id === sheetFor) ?? null;
  // Sheet state chip mirrors the grid header's stateText logic exactly
  // (same probe / running / kernelBad derivation as renderInbound), so the
  // sheet face carries the running-state badge the other two faces have.
  // R16-X-01：与 renderInbound 同形——probe=null 与 undefined 同义为
  // “暂无探测结果”；旧式 `!sheetItem.probe?.skipped` 在 probe=null 时为真，
  // 会把 null 原样赋给 sheetProbe，随后 `sheetProbe !== undefined &&
  // !sheetProbe.ok` 读 null.ok，详情页崩溃。
  const sheetProbe =
    sheetItem?.external && sheetItem.probe && !sheetItem.probe.skipped
      ? sheetItem.probe
      : undefined;
  const sheetUnreachable =
    !!sheetItem?.enabled && sheetProbe !== undefined && !sheetProbe.ok;
  // IRL-2：导入入站没有面板侧内核状态可依，无可用探测结果时不得报
  // 「运行中」——未实测就是未实测（skipped＝UDP 类不支持面板探测）。
  const sheetUntested =
    !!sheetItem?.external && !!sheetItem?.enabled && !sheetProbe;
  const sheetProbeSkipped = Boolean(sheetItem?.probe?.skipped);
  const sheetRunning =
    !!sheetItem?.enabled &&
    !sheetUnreachable &&
    (sheetItem?.external
      ? sheetProbe !== undefined
      : sheetItem?.kernelStatus === "running");
  const sheetKernelBad =
    !!sheetItem?.enabled &&
    !sheetItem?.external &&
    sheetItem?.kernelStatus !== "running";
  const sheetStateText = sheetUnreachable
    ? sheetProbe?.error || "连不上"
    : sheetRunning
      ? sheetProbe
        ? `可连接 · ${sheetProbe.latencyMs} ms`
        : "运行中"
      : sheetUntested
        ? sheetProbeSkipped
          ? "未实测（不支持探测）"
          : "未实测"
        : sheetItem?.enabled
          ? `内核${KERNEL_STATUS[sheetItem.kernelStatus]?.label ?? "异常"}`
          : "已停用";
  const tabs: Array<{ key: PageTab; label: string; badge?: React.ReactNode }> =
    [
      { key: "inbounds", label: "入站", badge: inbounds.length || undefined },
      { key: "sub", label: "订阅" },
      {
        key: "sources",
        label: "订阅源",
        badge: sources.some((s) => s.lastError) ? (
          <span className="text-danger-700">异常</span>
        ) : (
          sources.length || undefined
        ),
      },
    ];

  return (
    <AnimatedPage className="px-3 lg:px-6 py-6">
      <div className="glass-surface mb-4 grid grid-cols-3 gap-1 rounded-xl p-1 sm:max-w-md">
        {tabs.map((t) => (
          <button
            key={t.key}
            className={`rounded-lg px-3 py-1.5 text-sm transition-colors ${
              tab === t.key
                ? "bg-tray font-semibold shadow-sm"
                : "text-foreground"
            }`}
            type="button"
            onClick={() => setTab(t.key)}
          >
            {t.label}
            {t.badge !== undefined && (
              <span className="ml-1 text-xs font-semibold text-foreground">
                {t.badge}
              </span>
            )}
          </button>
        ))}
      </div>

      {loadFailed && (
        <div className="mb-4 flex flex-wrap items-center gap-2 rounded-xl bg-danger-50 px-3 py-2">
          <p className="text-xs font-semibold text-danger-700">
            {decryptFailures && decryptFailures.length > 0
              ? "入站列表因服务端密钥无法解密而加载失败，下方列出了坏行：逐行删除或重录密钥后，列表恢复。"
              : "部分数据加载失败（入站/节点/内核/能力/订阅源其一未取到），页面显示的可能是空或不完整数据，不是真实状态。"}
          </p>
          <Button
            color="danger"
            size="sm"
            variant="flat"
            onPress={() => loadData(true)}
          >
            重新加载
          </Button>
        </div>
      )}

      {/* R3-P1-1：密钥解不开的坏行表——列表 fail-closed 时的面板逃
          生口。每行可删除（走已有单删口，删完列表恢复）或重录密钥
          （快照完整时打开已有编辑框，走已有重录口）。 */}
      {(decryptFailures !== null || decryptFailuresFailed) && (
        <Card className="mb-4 shadow-sm" id="decrypt-failures">
          <CardBody className="py-3">
            <h3 className="text-sm font-bold text-danger-700">
              密钥无法解密的入站
              {decryptFailures ? `（${decryptFailures.length} 行）` : ""}
            </h3>
            <p className="mt-1 text-xs font-semibold text-foreground">
              服务端密钥已更换或丢失，这些行导致入站列表打不开；逐行删除或重录密钥后，列表恢复。
            </p>
            {decryptFailuresFailed && (
              <p className="mt-2 text-xs font-semibold text-danger-700">
                坏行列表拉取失败，请点上方「重新加载」重试。
              </p>
            )}
            {decryptFailures !== null && decryptFailures.length === 0 && (
              <p className="mt-2 text-xs font-semibold text-foreground">
                报错指向密钥问题，但坏行列表为空（坏行可能已被删除），请点上方「重新加载」重试。
              </p>
            )}
            {decryptFailures !== null &&
              decryptFailures.map((bad) => {
                const labels = rerecordLabels(bad);
                const canRerecord = bad.snapshotOk && !bad.external;

                return (
                  <div
                    key={bad.id}
                    className="mt-2 flex flex-wrap items-center gap-2 border-t border-divider pt-2"
                  >
                    <span className="text-sm font-semibold">
                      #{bad.id} {bad.name}
                    </span>
                    <span className="text-xs font-semibold text-foreground">
                      {bad.nodeName || "未知节点"} · {bad.protocol} ·{" "}
                      {bad.port} 端口
                    </span>
                    <span className="text-xs font-semibold text-danger-700">
                      {bad.snapshotOk
                        ? labels.length > 0
                          ? `需重录：${labels.join("、")}`
                          : "需重录：服务端密钥"
                        : "行数据损坏，只能删除后重建"}
                    </span>
                    <span className="ml-auto flex gap-2">
                      {canRerecord && (
                        <Button
                          color="primary"
                          size="sm"
                          variant="flat"
                          onPress={() => openRerecord(bad)}
                        >
                          重录密钥
                        </Button>
                      )}
                      <Button
                        color="danger"
                        size="sm"
                        variant="flat"
                        onPress={() =>
                          setConfirm({ action: "delete", item: bad })
                        }
                      >
                        删除
                      </Button>
                    </span>
                  </div>
                );
              })}
          </CardBody>
        </Card>
      )}

      {tab === "sources" && (
        <RemoteSourcesSection
          sources={sources}
          onChanged={() => loadData(false)}
        />
      )}

      {tab === "sub" && <SubscriptionCard inbounds={inbounds} />}

      {tab === "inbounds" && (
        <>
          <div className="mb-3 flex flex-wrap items-center gap-2">
            <SearchBar
              isVisible={isSearchVisible}
              placeholder="搜索名称、节点、协议、端口"
              value={searchKeyword}
              onChange={setSearchKeyword}
              onClose={() => setIsSearchVisible(false)}
              onOpen={() => setIsSearchVisible(true)}
            />
            {nodeOptions.length > 1 && (
              <select
                aria-label="按节点筛选"
                className="h-8 max-w-[10rem] rounded-lg border border-divider bg-content1 px-2 text-sm"
                value={nodeFilter}
                onChange={(e) => setNodeFilter(e.target.value)}
              >
                <option value="">全部节点</option>
                {nodeOptions.map(([id, name]) => (
                  <option key={id} value={id}>
                    {name}
                  </option>
                ))}
              </select>
            )}
            <div className="ml-auto flex gap-2">
              {hasExternal && (
                <Button
                  isLoading={probing}
                  size="sm"
                  variant="flat"
                  onPress={runProbe}
                >
                  检测
                </Button>
              )}
              {inbounds.length > 0 && (
                <Button
                  className="bg-sky-500/10 font-semibold text-sky-700 hover:bg-sky-500/20"
                  size="sm"
                  variant="flat"
                  onPress={() => setSelectMode(true)}
                >
                  多选
                </Button>
              )}
              <Button
                isIconOnly
                aria-label={viewMode === "list" ? "卡片视图" : "列表视图"}
                size="sm"
                variant="flat"
                onPress={() =>
                  setViewMode(viewMode === "list" ? "grid" : "list")
                }
              >
                {viewMode === "list" ? (
                  <LayoutGrid className="h-4 w-4" />
                ) : (
                  <List className="h-4 w-4" />
                )}
              </Button>
              <Button
                size="sm"
                variant="flat"
                onPress={() => setImportOpen(true)}
              >
                导入
              </Button>
              <Button
                className="font-semibold"
                color="primary"
                isDisabled={kernels.length === 0}
                size="sm"
                variant="solid"
                onPress={openCreate}
              >
                新建入站
              </Button>
            </div>
          </div>

          {selectMode && (
            <div className="glass-surface sticky top-0 z-10 mb-3 flex flex-wrap items-center gap-2 rounded-xl px-3 py-2">
              <span className="text-sm text-foreground">
                已选 {selectedIds.size} 个
              </span>
              <div className="ml-auto flex flex-wrap justify-end gap-2">
                <Button
                  color="primary"
                  isDisabled={filtered.length === 0}
                  size="sm"
                  variant="flat"
                  onPress={toggleSelectAll}
                >
                  {allFilteredSelected ? "取消全选" : "全选"}
                </Button>
                <Button
                  color="success"
                  isDisabled={selectedIds.size === 0 || batchToggling}
                  size="sm"
                  variant="flat"
                  onPress={() => runBatchToggle(true)}
                >
                  启用
                </Button>
                <Button
                  color="warning"
                  isDisabled={selectedIds.size === 0 || batchToggling}
                  size="sm"
                  variant="flat"
                  onPress={() => runBatchToggle(false)}
                >
                  停用
                </Button>
                <Button
                  color="danger"
                  isDisabled={selectedIds.size === 0}
                  size="sm"
                  variant="flat"
                  onPress={() => setBatchDeleteOpen(true)}
                >
                  删除
                </Button>
                <Button size="sm" variant="light" onPress={exitSelectMode}>
                  完成
                </Button>
              </div>
            </div>
          )}

          {filtered.length === 0 ? (
            <Card className="shadow-sm">
              <CardBody className="text-center py-16 flex flex-col items-center justify-center gap-3">
                <h3 className="text-lg font-medium">
                  {loadFailed && inbounds.length === 0
                    ? "入站列表加载失败"
                    : inbounds.length === 0
                      ? "暂无入站"
                      : "没有匹配的入站"}
                </h3>
                <p className="text-foreground text-sm max-w-sm">
                  {loadFailed && inbounds.length === 0
                    ? "没能从面板取到入站列表，不能据此判断是否已有入站；请点上方「重新加载」重试。"
                    : kernels.length === 0 && inbounds.length === 0
                      ? "先为落地节点安装内核，然后在这里创建 VLESS-Reality、SS2022 等入站；也可以点“导入”，导入别处搭好的 ss 节点用来对接中转。"
                      : inbounds.length === 0
                        ? "点击“新建入站”，选择一个模板即可快速创建。"
                        : "换个关键词或节点试试。"}
                </p>
                {kernels.length === 0 && inbounds.length === 0 && (
                  <Button
                    color="primary"
                    size="sm"
                    variant="flat"
                    onPress={() =>
                      navigate("/node", {
                        state: { tab: "kernels" } satisfies NodeHubState,
                      })
                    }
                  >
                    去安装内核
                  </Button>
                )}
              </CardBody>
            </Card>
          ) : !grouped ? (
            <StaggerList className={listGridClass}>
              {filtered.map((i) => (
                <StaggerItem key={i.id}>{renderInbound(i)}</StaggerItem>
              ))}
            </StaggerList>
          ) : (
            <div className="space-y-1">
              {inboundGroups.map((g) => {
                const id = `inbound:node:${g.key}`;
                const folded = isCollapsed(id);
                const off = g.items.filter((i) => !i.enabled).length;

                return (
                  <div key={g.key}>
                    <GroupHeader
                      collapsed={folded}
                      count={g.items.length}
                      extra={
                        off > 0 ? (
                          <Chip size="sm" variant="flat">
                            {off} 个已停用
                          </Chip>
                        ) : undefined
                      }
                      title={g.title}
                      unit="个入站"
                      onToggle={() => toggleCollapsed(id)}
                    />
                    {!folded && (
                      <div className={`${listGridClass} pb-3`}>
                        {g.items.map(renderInbound)}
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </>
      )}

      <ActionSheet
        actions={
          sheetItem?.external
            ? [
                {
                  key: "share",
                  label: "分享",
                  color: "primary" as const,
                  onPress: () => setSharing(sheetItem),
                },
                {
                  key: "relay",
                  label: "中转",
                  color: "secondary" as const,
                  onPress: () => setRelaying(sheetItem),
                },
                {
                  key: "details",
                  label: "参数",
                  onPress: () => setDetails(sheetItem),
                },
                {
                  key: "edit",
                  label: "编辑",
                  onPress: () => setExternalEdit(sheetItem),
                },
                {
                  key: "delete",
                  label: "删除",
                  color: "danger" as const,
                  onPress: () =>
                    setConfirm({ action: "delete", item: sheetItem }),
                },
              ]
            : sheetItem
              ? [
                  {
                    key: "share",
                    label: "分享",
                    color: "primary" as const,
                    onPress: () => setSharing(sheetItem),
                  },
                  {
                    key: "relay",
                    label: "中转",
                    color: "secondary" as const,
                    onPress: () => setRelaying(sheetItem),
                  },
                  {
                    key: "split",
                    label: "出站",
                    color: "success" as const,
                    onPress: () => setSplitting(sheetItem),
                  },
                  {
                    key: "details",
                    label: "参数",
                    onPress: () => setDetails(sheetItem),
                  },
                  {
                    key: "edit",
                    label: "编辑",
                    onPress: () => openEdit(sheetItem),
                  },
                  {
                    key: "reset",
                    label: "重置流量",
                    onPress: () =>
                      setConfirm({ action: "reset", item: sheetItem }),
                  },
                  {
                    key: "regenerate",
                    label: "换密钥",
                    onPress: () =>
                      setConfirm({ action: "regenerate", item: sheetItem }),
                  },
                  {
                    key: "delete",
                    label: "删除",
                    color: "danger" as const,
                    onPress: () =>
                      setConfirm({ action: "delete", item: sheetItem }),
                  },
                ]
              : []
        }
        isOpen={Boolean(sheetItem)}
        subtitle={
          sheetItem &&
          `${sheetItem.external ? EXTERNAL_LABEL : sheetItem.nodeName} · ${
            sheetItem.listen === "::" || sheetItem.listen === "0.0.0.0"
              ? ""
              : `${sheetItem.listen}:`
          }${sheetItem.port}`
        }
        title={sheetItem?.name ?? ""}
        onClose={() => setSheetFor(null)}
      >
        {sheetItem && (
          <div className="space-y-2">
            <div className="flex flex-wrap gap-1.5">
              <Chip color="primary" size="sm" variant="flat">
                {describeInbound(sheetItem)}
              </Chip>
              <Chip size="sm" variant="flat">
                {sheetItem.external
                  ? "导入"
                  : (KERNEL_LABELS[sheetItem.kernelType] ??
                    sheetItem.kernelType)}
              </Chip>
              {isIeplForm(sheetItem) && (
                <Chip color="danger" size="sm" variant="flat">
                  IEPL专用
                </Chip>
              )}
              {sheetItem.relayOnly && (
                <Chip size="sm" variant="flat">
                  仅中转
                </Chip>
              )}
              {sheetItem.acceptProxyProtocol && (
                <Chip size="sm" variant="flat">
                  真实 IP
                </Chip>
              )}
              {sheetItem.relayWhitelist && (
                <Chip color="warning" size="sm" variant="flat">
                  白名单
                </Chip>
              )}
              {sheetItem.meteringActive && (
                <Chip color="success" size="sm" variant="flat">
                  计量中
                </Chip>
              )}
              {sheetItem.outboundIpStrategy &&
                sheetItem.outboundIpStrategy !== "auto" && (
                  <Chip color="primary" size="sm" variant="flat">
                    {
                      {
                        ipv4_only: "IPv4 出站",
                        ipv6_only: "IPv6 出站",
                        prefer_ipv4: "优先 IPv4",
                        prefer_ipv6: "优先 IPv6",
                      }[sheetItem.outboundIpStrategy]
                    }
                  </Chip>
                )}
              {sheetItem.relayCount > 0 && (
                <Chip color="secondary" size="sm" variant="flat">
                  {sheetItem.relayCount} 条中转
                </Chip>
              )}
              {(sheetItem.relayInvalidCount ?? 0) > 0 && (
                <Chip
                  color="warning"
                  size="sm"
                  title="底层转发已删除或已停用，这些中转不会产生流量"
                  variant="flat"
                >
                  {sheetItem.relayInvalidCount} 条中转已失效
                </Chip>
              )}
              {sheetItem.outboundId > 0 &&
                (sheetItem.outboundMissing ? (
                  <Chip
                    className="max-w-full"
                    color="danger"
                    size="sm"
                    variant="flat"
                  >
                    出站节点已删除
                  </Chip>
                ) : (
                  <>
                    <Chip color="success" size="sm" variant="flat">
                      链式
                    </Chip>
                    {sheetItem.outboundName && (
                      <Chip
                        className="max-w-full"
                        color="success"
                        size="sm"
                        title={sheetItem.outboundName}
                        variant="light"
                      >
                        <span className="truncate">
                          {sheetItem.outboundName}
                        </span>
                      </Chip>
                    )}
                  </>
                ))}
              {sheetItem.splitRules?.length > 0 && (
                <Chip color="primary" size="sm" variant="flat">
                  分流 {sheetItem.splitRules.length} 条
                </Chip>
              )}
              <Chip
                color={
                  sheetUnreachable
                    ? "danger"
                    : sheetKernelBad
                      ? "warning"
                      : sheetRunning
                        ? "success"
                        : "default"
                }
                size="sm"
                variant="flat"
              >
                {sheetStateText}
              </Chip>
            </div>
            <div className="flex justify-between text-sm">
              <span className="text-foreground">流量</span>
              <span className="font-mono text-xs font-semibold">
                ↑ {formatTraffic(sheetItem.uploadBytes)} · ↓{" "}
                {formatTraffic(sheetItem.downloadBytes)}
              </span>
            </div>
            {sheetItem.external && (
              <p className="text-xs font-semibold text-foreground">
                没有流量统计；原服务器上的配置变了，请在“编辑”里同步
              </p>
            )}
            {sheetItem.remark && (
              <p className="text-xs font-semibold text-foreground">
                {sheetItem.remark}
              </p>
            )}
          </div>
        )}
      </ActionSheet>

      <ShareModal item={sharing} onClose={() => setSharing(null)} />
      <SplitModal
        categories={caps?.splitCategories ?? []}
        inbounds={inbounds}
        item={splitting}
        onClose={() => setSplitting(null)}
        onSaved={() => loadData(false)}
      />
      <ImportModal
        isOpen={importOpen}
        ssMethods={caps?.ssMethods ?? []}
        onClose={() => setImportOpen(false)}
        onImported={() => loadData(false)}
        onSourceAdded={() => {
          setTab("sources");
          loadData(false);
        }}
      />
      <ExternalEditModal
        item={externalEdit}
        ssMethods={caps?.ssMethods ?? []}
        onClose={() => setExternalEdit(null)}
        onSaved={() => loadData(false)}
      />
      <RelayModal
        item={relaying}
        onChanged={() => loadData(false)}
        onClose={() => setRelaying(null)}
      />

      <InboundFormModal
        caps={caps}
        capsFailed={capsFailed}
        decryptNotice={decryptNotice}
        inbounds={inbounds}
        initial={formInitial}
        isOpen={formOpen}
        kernels={kernels}
        nodes={nodes}
        onInstallKernel={handleInstallFromForm}
        onOpenChange={(open) => {
          setFormOpen(open);
          if (!open) setDecryptNotice(null);
        }}
        onSaved={() => loadData(false)}
      />

      <Modal
        backdrop="blur"
        classNames={{ base: modalBase }}
        isOpen={Boolean(details)}
        placement="center"
        scrollBehavior="inside"
        size="2xl"
        onOpenChange={(open) => !open && setDetails(null)}
      >
        <ModalContent>
          {(onClose) => (
            <>
              <ModalHeader className="flex flex-col gap-1">
                <h2 className="text-lg font-bold">{details?.name}</h2>
                <p className="text-small text-foreground">
                  手动配置客户端时使用；一般直接用“分享”或订阅导入即可
                </p>
              </ModalHeader>
              <ModalBody>
                <div className="divide-y divide-divider">
                  {details &&
                    detailRows(details).map(([k, v]) => (
                      <div
                        key={k}
                        className="flex items-center justify-between gap-3 py-2"
                      >
                        <span className="text-sm text-foreground shrink-0">
                          {k}
                        </span>
                        <div className="flex items-center gap-1 min-w-0">
                          <span className="text-sm font-mono break-all text-right">
                            {v}
                          </span>
                          <Button
                            isIconOnly
                            aria-label={`复制${k}`}
                            size="sm"
                            variant="light"
                            onPress={() => copyText(v)}
                          >
                            <Copy className="w-3.5 h-3.5" />
                          </Button>
                        </div>
                      </div>
                    ))}
                </div>
              </ModalBody>
              <ModalFooter>
                <Button variant="light" onPress={onClose}>
                  关闭
                </Button>
              </ModalFooter>
            </>
          )}
        </ModalContent>
      </Modal>

      <Modal
        backdrop="blur"
        classNames={{ base: modalBase }}
        isOpen={Boolean(confirm)}
        placement="center"
        onOpenChange={(open) => !open && setConfirm(null)}
      >
        <ModalContent>
          {(onClose) =>
            confirm && (
              <>
                <ModalHeader>
                  <h2
                    className={`text-lg font-bold ${
                      confirm.action === "delete" ? "text-danger-700" : ""
                    }`}
                  >
                    {CONFIRM_TEXT[confirm.action].title}
                  </h2>
                </ModalHeader>
                <ModalBody>
                  <p className="text-foreground">
                    入站{" "}
                    <span className="font-semibold text-foreground">
                      {confirm.item.name}
                    </span>
                  </p>
                  <p className="text-small text-foreground">
                    {confirm.item.external && confirm.action === "delete"
                      ? "只删除面板里的记录和相关中转，原服务器上的节点不受影响。"
                      : CONFIRM_TEXT[confirm.action].body}
                  </p>
                </ModalBody>
                <ModalFooter>
                  <Button variant="light" onPress={onClose}>
                    取消
                  </Button>
                  <Button
                    color={CONFIRM_TEXT[confirm.action].color}
                    isLoading={confirmLoading}
                    onPress={runConfirm}
                  >
                    {CONFIRM_TEXT[confirm.action].button}
                  </Button>
                </ModalFooter>
              </>
            )
          }
        </ModalContent>
      </Modal>

      <Modal
        backdrop="blur"
        classNames={{ base: modalBase }}
        isOpen={batchDeleteOpen}
        placement="center"
        onOpenChange={(open) => !open && setBatchDeleteOpen(false)}
      >
        <ModalContent>
          {(onClose) => {
            const chosen = inbounds.filter((i) => selectedIds.has(i.id));
            const panelOnly = chosen.every((i) => i.external);

            return (
              <>
                <ModalHeader>
                  <h2 className="text-lg font-bold text-danger-700">
                    删除 {chosen.length} 个入站
                  </h2>
                </ModalHeader>
                <ModalBody>
                  <p className="max-h-40 overflow-y-auto text-small text-foreground break-all">
                    {chosen.map((i) => i.name).join("、")}
                  </p>
                  <p className="text-small text-foreground">
                    {panelOnly
                      ? "只删除面板里的记录和相关中转，原服务器上的节点不受影响。"
                      : "相关中转会一并删除；面板创建的入站会在节点上立即停止，且无法恢复。"}
                  </p>
                </ModalBody>
                <ModalFooter>
                  <Button variant="light" onPress={onClose}>
                    取消
                  </Button>
                  <Button
                    color="danger"
                    isLoading={batchDeleting}
                    onPress={runBatchDelete}
                  >
                    确认删除
                  </Button>
                </ModalFooter>
              </>
            );
          }}
        </ModalContent>
      </Modal>

      <BatchActionResultModal
        failures={batchResultModal.failures}
        isOpen={batchResultModal.open}
        summary={batchResultModal.summary}
        title={batchResultModal.title}
        onOpenChange={(open) => {
          if (open) {
            setBatchResultModal((prev) => ({ ...prev, open: true }));

            return;
          }
          setBatchResultModal(EMPTY_BATCH_RESULT_MODAL_STATE);
        }}
      />
    </AnimatedPage>
  );
}
