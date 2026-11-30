import { useEffect, useState } from "react";
import toast from "react-hot-toast";

import { Card, CardBody } from "@/shadcn-bridge/heroui/card";
import { Button } from "@/shadcn-bridge/heroui/button";
import { Input } from "@/shadcn-bridge/heroui/input";
import {
  beginPasskeyRegistration,
  deletePasskey,
  finishPasskeyRegistration,
  getPasskeyStatus,
  listPasskeys,
  type PasskeyItem,
} from "@/api";
import { createPasskey, PasskeyDataError } from "@/utils/passkey";

export function PasskeyManager() {
  const [enabled, setEnabled] = useState(false);
  const [items, setItems] = useState<PasskeyItem[]>([]);
  const [password, setPassword] = useState("");
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  // 加载失败必须与「未启用/未绑定」区分呈现，不能装成空集或整卡消失（D5-08）
  const [statusFailed, setStatusFailed] = useState(false);
  const [listFailed, setListFailed] = useState(false);

  const refresh = () =>
    listPasskeys()
      .then((res) => {
        if (res.code === 0) {
          setItems(res.data || []);
          setListFailed(false);
        } else {
          setListFailed(true);
        }
      })
      .catch(() => setListFailed(true));

  const loadStatus = () => {
    setStatusFailed(false);
    getPasskeyStatus()
      .then((res) => {
        if (res.code === 0 && res.data.enabled) {
          setEnabled(true);
          void refresh();
        } else if (res.code !== 0) {
          setStatusFailed(true);
        }
      })
      .catch(() => setStatusFailed(true));
  };

  useEffect(() => {
    if (
      !window.isSecureContext ||
      typeof window.PublicKeyCredential === "undefined"
    )
      return;
    loadStatus();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  if (statusFailed) {
    return (
      <Card>
        <CardBody className="p-4 space-y-3">
          <h3 className="text-base font-medium">通行证密钥</h3>
          <p className="text-sm text-danger-700">
            通行证密钥状态加载失败，暂时无法确认是否可用。
          </p>
          <Button size="sm" variant="flat" onPress={loadStatus}>
            重新加载
          </Button>
        </CardBody>
      </Card>
    );
  }

  if (!enabled) return null;

  const register = async () => {
    if (busy) return;
    if (!password) {
      toast.error("请输入当前密码");

      return;
    }
    setBusy(true);
    try {
      const begin = await beginPasskeyRegistration(password);

      if (begin.code !== 0) {
        toast.error(begin.msg || "无法绑定通行证密钥");

        return;
      }
      const credential = await createPasskey(begin.data.options);
      const finish = await finishPasskeyRegistration(
        begin.data.sessionId,
        credential,
        name.trim(),
      );

      if (finish.code !== 0) {
        toast.error(finish.msg || "绑定失败");

        return;
      }
      toast.success("通行证密钥已绑定");
      setPassword("");
      setName("");
      await refresh();
    } catch (error) {
      // E1-06：解码失败与用户取消分开呈现（同登录侧口径）。
      if (error instanceof PasskeyDataError) {
        // 与登录侧同口径：原始异常文本只记日志，不向用户展示。
        console.error("通行证绑定失败：密钥数据无效", error);
        toast.error("通行证密钥数据无效，请重试");
      } else {
        toast.error("绑定已取消或失败");
      }
    } finally {
      setBusy(false);
    }
  };

  const remove = async (id: string) => {
    if (busy) return;
    if (!password) {
      toast.error("请输入当前密码以删除密钥");

      return;
    }
    setBusy(true);
    try {
      const result = await deletePasskey(id, password);

      if (result.code !== 0) {
        toast.error(result.msg || "删除失败");

        return;
      }
      toast.success("通行证密钥已删除");
      setPassword("");
      await refresh();
    } catch {
      toast.error("删除失败");
    } finally {
      setBusy(false);
    }
  };

  return (
    <Card>
      <CardBody className="p-4 space-y-4">
        <div>
          <h3 className="text-base font-medium">通行证密钥</h3>
          <p className="text-sm text-foreground">
            绑定后可使用设备解锁登录，无需 Cloudflare
            验证。绑定和删除均需输入当前密码。
          </p>
        </div>
        <Input
          label="当前密码"
          type="password"
          value={password}
          variant="bordered"
          onChange={(e) => setPassword(e.target.value)}
        />
        <Input
          label="密钥名称（可选）"
          value={name}
          variant="bordered"
          onChange={(e) => setName(e.target.value)}
        />
        <Button disabled={busy} onPress={register}>
          绑定通行证密钥
        </Button>
        <div className="space-y-2">
          {listFailed ? (
            <div className="flex items-center gap-3">
              <p className="text-sm text-danger-700">
                已绑定密钥列表加载失败，当前显示不可信，请先重试确认，不要重复绑定。
              </p>
              <Button size="sm" variant="flat" onPress={() => void refresh()}>
                重试
              </Button>
            </div>
          ) : items.length === 0 ? (
            <p className="text-sm text-foreground">尚未绑定通行证密钥</p>
          ) : null}
          {items.map((item) => (
            <div
              key={item.id}
              className="flex items-center justify-between gap-3 rounded-lg border border-default-200 p-3"
            >
              <div>
                <div className="text-sm font-medium">{item.name}</div>
                <div className="text-xs font-semibold text-foreground">
                  创建于 {new Date(item.createdAt).toLocaleDateString()}{" "}
                  {item.lastUsedAt
                    ? ` · 最近使用 ${new Date(item.lastUsedAt).toLocaleDateString()}`
                    : ""}
                </div>
              </div>
              <Button
                color="danger"
                disabled={busy}
                size="sm"
                variant="light"
                onPress={() => void remove(item.id)}
              >
                删除
              </Button>
            </div>
          ))}
        </div>
      </CardBody>
    </Card>
  );
}
