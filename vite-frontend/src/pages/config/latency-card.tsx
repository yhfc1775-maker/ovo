import { ArrowDown, ArrowUp, Plus, Trash2 } from "lucide-react";
import { useEffect, useState } from "react";

import { Button } from "@/shadcn-bridge/heroui/button";
import { Checkbox } from "@/shadcn-bridge/heroui/checkbox";
import {
  Dropdown,
  DropdownItem,
  DropdownMenu,
  DropdownTrigger,
} from "@/shadcn-bridge/heroui/dropdown";
import { Input } from "@/shadcn-bridge/heroui/input";
import { Switch } from "@/shadcn-bridge/heroui/switch";
import {
  LATENCY_TARGETS_KEY,
  type LatencyTarget,
  parseLatencyTargets,
} from "@/utils/latency-targets";

export { LATENCY_TARGETS_KEY };

const MAX_TARGETS = 30;
const MAX_PINNED = 3;
const MAX_TARGET_NAME = 20;

// Province × carrier TCP-ping addresses on carrier CDN nodes, port 80.
const CITIES = [
  ["北京", "bj"],
  ["上海", "sh"],
  ["广东", "gd"],
] as const;
const CARRIERS = [
  ["电信", "ct"],
  ["联通", "cu"],
  ["移动", "cm"],
] as const;
const PRESETS: LatencyTarget[] = CITIES.flatMap(([city, c]) =>
  CARRIERS.map(([carrier, k]) => ({
    name: `${city}${carrier}`,
    host: `${c}-${k}-v4.ip.zstaticcdn.com`,
    port: 80,
    enabled: true,
  })),
);
// One point per carrier, spread over regions.
const RECOMMENDED = ["广东电信", "上海联通", "北京移动"];

// Strict IP-literal parsing (E-5(c)): the old charset regex accepted
// malformed IPv6 such as `1:2:3`, which the backend (netip.ParseAddr)
// rejects. Parse structurally instead: IPv4 is four decimal octets
// without leading zeros; IPv6 expands to exactly eight 16-bit groups,
// with at most one `::`, an optional zone id, and an optional embedded
// IPv4 tail (which counts as two groups).
const isStrictIPv4 = (value: string): boolean => {
  const parts = value.split(".");
  if (parts.length !== 4) return false;
  return parts.every(
    (part) => /^(0|[1-9][0-9]*)$/.test(part) && Number(part) <= 255,
  );
};

const expandIPv6Groups = (value: string): number[] | null => {
  let addr = value;
  const zoneIndex = addr.indexOf("%");
  if (zoneIndex >= 0) {
    if (zoneIndex === addr.length - 1) return null;
    addr = addr.slice(0, zoneIndex);
  }
  if (addr.startsWith("[") || addr.endsWith("]")) {
    if (!addr.startsWith("[") || !addr.endsWith("]")) return null;
    addr = addr.slice(1, -1);
  }
  if (!addr) return null;
  const parts = addr.split("::");
  if (parts.length > 2) return null;
  const parseSide = (
    side: string,
    allowEmbeddedIPv4: boolean,
  ): number[] | null => {
    if (side === "") return [];
    const raw = side.split(":");
    const out: number[] = [];
    for (let i = 0; i < raw.length; i++) {
      const group = raw[i];
      if (group.includes(".")) {
        // Embedded IPv4: only as the last group of the whole address.
        if (!allowEmbeddedIPv4 || i !== raw.length - 1) return null;
        if (!isStrictIPv4(group)) return null;
        const octets = group.split(".").map(Number);
        out.push((octets[0] << 8) | octets[1], (octets[2] << 8) | octets[3]);
      } else {
        if (!/^[0-9A-Fa-f]{1,4}$/.test(group)) return null;
        out.push(Number.parseInt(group, 16));
      }
    }
    return out;
  };
  if (parts.length === 1) {
    const groups = parseSide(parts[0], true);
    if (groups === null || groups.length !== 8) return null;
    return groups;
  }
  const head = parseSide(parts[0], false);
  const tail = parseSide(parts[1], true);
  if (head === null || tail === null) return null;
  if (head.length + tail.length >= 8) return null;
  return [
    ...head,
    ...Array<number>(8 - head.length - tail.length).fill(0),
    ...tail,
  ];
};

type IPLiteral = { kind: "ipv4" | "ipv6"; v6Groups?: number[] };

const parseIPLiteral = (host: string): IPLiteral | null => {
  if (isStrictIPv4(host)) return { kind: "ipv4" };
  const groups = expandIPv6Groups(host);
  if (groups !== null) return { kind: "ipv6", v6Groups: groups };
  return null;
};

// Host-policy mirror of the backend validateTunnelProbeTargetHostPolicy
// (E-5(b), literal-only: the browser cannot resolve hostnames, so the
// DNS-resolution half stays backend-only): localhost aliases and
// loopback literals are rejected — the backend refuses the whole value
// on save, so the frontend must not let one through.
const isLoopbackHost = (host: string): boolean => {
  const lower = host.toLowerCase();
  const bare = lower.endsWith(".") ? lower.slice(0, -1) : lower;
  if (
    bare === "localhost" ||
    bare.endsWith(".localhost") ||
    bare === "ip6-localhost" ||
    bare === "ip6-loopback" ||
    bare === "localhost.localdomain"
  ) {
    return true;
  }
  if (isStrictIPv4(host)) {
    return host.split(".")[0] === "127";
  }
  const groups = expandIPv6Groups(host);
  if (groups === null) return false;
  const isV6Loopback =
    groups.slice(0, 7).every((g) => g === 0) && groups[7] === 1;
  const isMappedV4Loopback =
    groups.slice(0, 5).every((g) => g === 0) &&
    groups[5] === 0xffff &&
    (groups[6] >> 8) === 127;
  return isV6Loopback || isMappedV4Loopback;
};

/** Reference points nodes measure latency to, saved with the page. */
export function LatencySettings({
  configs,
  onChange,
}: {
  configs: Record<string, string>;
  onChange: (key: string, value: string) => void;
}) {
  const rawTargets = configs[LATENCY_TARGETS_KEY] || "";
  const [draftTargets, setDraftTargets] = useState<LatencyTarget[]>(() =>
    parseLatencyTargets(rawTargets),
  );

  useEffect(() => {
    setDraftTargets(parseLatencyTargets(rawTargets));
  }, [rawTargets]);

  const targets = draftTargets;
  const pinnedCount = targets.filter((t) => t.pinned).length;
  const names = new Set(targets.map((t) => t.name));

  const rowErrorsFor = (
    list: LatencyTarget[],
    target: LatencyTarget,
    index: number,
  ) => {
    const errors: string[] = [];
    const name = target.name.trim();
    const host = target.host.trim();
    const ipLiteral = parseIPLiteral(host);
    const hostname =
      host.length <= 253 &&
      host.split(".").every((label) =>
        /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$/.test(label),
      );
    const duplicate = list.some(
      (other, otherIndex) =>
        otherIndex !== index && other.name.trim().toLowerCase() === name.toLowerCase(),
    );

    if (!name) errors.push("名称不能为空");
    else if ([...name].length > MAX_TARGET_NAME)
      errors.push(`名称最多 ${MAX_TARGET_NAME} 个字符`);
    else if (duplicate) errors.push("名称不能重复");
    if (
      !host ||
      host.length > 253 ||
      /[\s/\\?#@]/.test(host) ||
      host.includes("://") ||
      !(hostname || ipLiteral)
    ) {
      errors.push("地址须为有效域名或 IP");
    }
    if (host && isLoopbackHost(host)) {
      errors.push("地址不能为 localhost 或回环地址");
    }
    if (!Number.isInteger(target.port) || target.port < 1 || target.port > 65535) {
      errors.push("端口须为 1–65535 的整数");
    }

    return errors;
  };

  const rowErrors = (target: LatencyTarget, index: number) =>
    rowErrorsFor(targets, target, index);

  const save = (next: LatencyTarget[]) => {
    setDraftTargets(next);
    const invalid = next.some(
      (target, index) => rowErrorsFor(next, target, index).length > 0,
    );
    if (
      !invalid &&
      next.length <= MAX_TARGETS &&
      next.filter((target) => target.pinned).length <= MAX_PINNED
    ) {
      onChange(LATENCY_TARGETS_KEY, next.length ? JSON.stringify(next) : "");
    }
  };
  const update = (i: number, patch: Partial<LatencyTarget>) =>
    save(targets.map((t, j) => (j === i ? { ...t, ...patch } : t)));
  const move = (i: number, by: number) => {
    const next = [...targets];

    [next[i], next[i + by]] = [next[i + by], next[i]];
    save(next);
  };
  const add = (list: LatencyTarget[]) =>
    save(
      [...targets, ...list.filter((t) => !names.has(t.name))].slice(
        0,
        MAX_TARGETS,
      ),
    );

  const full = targets.length >= MAX_TARGETS;

  return (
    <div className="space-y-3">
      <p className="text-xs font-semibold text-foreground">
        节点定时用 TCP
        连接测到这些地址的延迟和丢包，代表该地区运营商用户到节点的延迟。
        打开“默认”的测试点所有节点都测；某台节点要测别的，到服务器页的“测试点”单独选或批量设置。
        卡片显示勾选“卡片显示”的测试点（最多 {MAX_PINNED}{" "}
        个，没选够时补最差和最好的）。不设置时节点不测延迟（服务器页延迟区为空）；入站连通性仍由面板服务器探测。
      </p>

      {targets.length === 0 && (
        <div className="rounded-lg border border-dashed border-divider px-3 py-4 text-center text-sm text-foreground">
          还没有测试点
          <div className="mt-2">
            <Button
              color="primary"
              size="sm"
              variant="flat"
              onPress={() =>
                add(
                  PRESETS.filter((p) => RECOMMENDED.includes(p.name)).map(
                    (p) => ({ ...p, pinned: true }),
                  ),
                )
              }
            >
              添加三网推荐（{RECOMMENDED.join(" / ")}）
            </Button>
          </div>
        </div>
      )}

      <div className="space-y-2">
      {targets.map((t, i) => {
        const errors = rowErrors(t, i);

        return (
          <div
            key={i}
            className="space-y-2 rounded-lg border border-divider p-2.5"
          >
            <div className="grid grid-cols-[1fr_5rem] gap-2 sm:grid-cols-[8rem_1fr_5rem]">
              <Input
                aria-label="名称"
                classNames={{ base: "order-1" }}
                errorMessage={errors.find((error) => error.includes("名称"))}
                isInvalid={errors.some((error) => error.includes("名称"))}
                placeholder="名称"
                size="sm"
                value={t.name}
                variant="bordered"
                onChange={(e) => update(i, { name: e.target.value })}
              />
              <Input
                aria-label="地址"
                classNames={{
                  base: "order-3 col-span-2 min-w-0 sm:order-2 sm:col-span-1",
                }}
                errorMessage={errors.find((error) => error.includes("地址"))}
                isInvalid={errors.some((error) => error.includes("地址"))}
                placeholder="域名或 IP"
                size="sm"
                value={t.host}
                variant="bordered"
                onChange={(e) => update(i, { host: e.target.value.trim() })}
              />
              <Input
                aria-label="端口"
                classNames={{ base: "order-2 sm:order-3" }}
                errorMessage={errors.find((error) => error.includes("端口"))}
                isInvalid={errors.some((error) => error.includes("端口"))}
                inputMode="numeric"
                placeholder="端口"
                size="sm"
                value={t.port ? String(t.port) : ""}
                variant="bordered"
                onChange={(e) =>
                  update(i, {
                    port: Number(e.target.value.replace(/\D/g, "")) || 0,
                  })
                }
              />
            </div>
            <div className="flex items-center gap-3 text-xs font-semibold">
              <span className="flex items-center gap-1.5">
                <Switch
                  aria-label="默认"
                  isSelected={t.enabled}
                  size="sm"
                  onValueChange={(v) => update(i, { enabled: v })}
                />
                默认
              </span>
              <Checkbox
                isDisabled={!t.pinned && pinnedCount >= MAX_PINNED}
                isSelected={Boolean(t.pinned)}
                size="sm"
                onValueChange={(v) => update(i, { pinned: v })}
              >
                <span className="text-xs font-semibold">卡片显示</span>
              </Checkbox>
              <span className="ml-auto flex items-center gap-0.5">
                <Button
                  isIconOnly
                  aria-label="上移"
                  isDisabled={i === 0}
                  size="sm"
                  variant="light"
                  onPress={() => move(i, -1)}
                >
                  <ArrowUp className="h-3.5 w-3.5" />
                </Button>
                <Button
                  isIconOnly
                  aria-label="下移"
                  isDisabled={i === targets.length - 1}
                  size="sm"
                  variant="light"
                  onPress={() => move(i, 1)}
                >
                  <ArrowDown className="h-3.5 w-3.5" />
                </Button>
                <Button
                  isIconOnly
                  aria-label="删除"
                  color="danger"
                  size="sm"
                  variant="light"
                  onPress={() => save(targets.filter((_, j) => j !== i))}
                >
                  <Trash2 className="h-3.5 w-3.5" />
                </Button>
              </span>
            </div>
            {errors.length > 0 && (
              <p className="text-xs font-semibold text-danger-600" role="alert">
                {errors.join("；")}。修正后才会保存。
              </p>
            )}
          </div>
        );
      })}
      </div>

      <div className="flex flex-wrap gap-2">
        <Dropdown>
          <DropdownTrigger>
            <Button isDisabled={full} size="sm" variant="flat">
              添加预设
            </Button>
          </DropdownTrigger>
          <DropdownMenu aria-label="预设测试点" className="max-h-72 w-44">
            {PRESETS.map((p) => (
              <DropdownItem
                key={p.name}
                className={names.has(p.name) ? "font-semibold" : ""}
                onPress={() => add([p])}
              >
                {p.name}
                {names.has(p.name) ? "（已添加）" : ""}
              </DropdownItem>
            ))}
          </DropdownMenu>
        </Dropdown>
        <Button
          isDisabled={full}
          size="sm"
          startContent={<Plus className="h-3.5 w-3.5" />}
          variant="flat"
          onPress={() =>
            save([...targets, { name: "", host: "", port: 80, enabled: true }])
          }
        >
          自定义
        </Button>
        <span className="self-center text-xs font-semibold text-foreground">
          {targets.length} / {MAX_TARGETS}
        </span>
      </div>
    </div>
  );
}
