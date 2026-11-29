# 快速上手

用一台落地机搭一个 VLESS 加密（ENC）节点，再经中转机对接，最后用订阅导入客户端。走 IX 中转时，落地只能用 VLESS 加密（ENC）或 SS2022，不能用任何 TLS 协议（Reality、TLS 都不行）。

## 1. 安装面板

```bash
curl -fsSL https://github.com/yhfc1775-maker/ovo/releases/download/2.1.35/panel_install.sh -o panel_install.sh && curl -fsSL https://github.com/yhfc1775-maker/ovo/releases/download/2.1.35/panel_install.sh.sha256 -o panel_install.sh.sha256 && sha256sum -c panel_install.sh.sha256 && bash panel_install.sh
```

选 `1. 安装面板`，完成后访问 `http://服务器IP:6366`，默认账号 `admin@user`，密码没有固定默认值：新装播种时由后端生成随机初始密码（或采用部署时指定的环境变量 `OVO_ADMIN_PASSWORD` 的值），从安装完成输出或一次性文件 `initial-admin-password.txt` 查看（见 [安装部署](./install.md#访问面板)），只用于首次登录，登录后会被强制修改密码。

详见 [安装部署](./install.md)。

## 2. 添加节点

1. **网站配置** 里填好“面板后端地址”（节点用它连接面板）
2. **服务器** 页新建落地机和中转机，复制生成的安装命令，到对应服务器上执行
3. 等节点状态变为 **在线**

## 3. 搭建节点

1. **服务器** 页 → **内核** 标签 → **安装内核**，在落地机上安装 Xray
2. **入站** 标签 → **新建入站** → 选落地机和 Xray → 点红色「**IEPL专用**」标签套用纯 ENC 预设（VLESS / TCP / 安全无、ENC 开、ML-KEM-768 认证、xorpub 外观、无 SNI）→ 保存；备选是 Shadowsocks 2022。不要选 VLESS + Reality + Vision——Reality 是 TLS，走 IX 中转会断

详见 [搭建节点](./nodes.md)。

## 4. 对接中转（可选）

1. **中转** 页 → **隧道** 标签新建隧道，入口选中转机
2. **中转** 页 → **线路** 标签，点落地 → 选这条隧道（也可以在节点页点入站 → **中转**）

注意：对接 IX 中转前，落地入站必须是 VLESS 加密（ENC）或 SS2022；Reality、TLS 类入站不能走 IX，见[对接中转](./relay.md)。

详见 [对接中转](./relay.md)。已有别处搭好的节点，可以用 [导入节点](./import.md)。

## 5. 订阅

**订阅** 页里默认有一个“我的订阅”，点开它选客户端一键导入（Clash、sing-box、Shadowrocket、Loon、Quantumult X、Surge、Stash），或点复制按钮复制链接，直连和中转线路都在里面。想按中转 / 直连拆分端点、套订阅模板或分享给朋友，见 [订阅](./subscription.md)。

::: tip 复制失败？
浏览器只在 HTTPS 页面里完全开放复制功能。建议给面板配置域名和 HTTPS，见 [安装部署 - 反向代理](./install.md#反向代理-可选)。
:::
