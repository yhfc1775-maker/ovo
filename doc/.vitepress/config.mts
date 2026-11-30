import { defineConfig } from "vitepress";

export default defineConfig({
  lang: "zh-CN",
  title: "OVO",
  description: "转发 + 节点搭建面板",
  base: "/ovo/",
  cleanUrls: true,
  lastUpdated: true,
  head: [["link", { rel: "icon", type: "image/jpeg", href: "/ovo/logo.jpg" }]],
  themeConfig: {
    logo: "/logo.jpg",
    nav: [
      { text: "图文手册", link: "https://yhfc1775-maker.github.io/ovo/manual/index.html" },
      { text: "在线演示", link: "https://yhfc1775-maker.github.io/ovo/demo/" },
      { text: "下载", link: "https://github.com/yhfc1775-maker/ovo/releases" },
    ],
    sidebar: [
      { text: "帮助", items: [
        {text:"图文手册",link:"https://yhfc1775-maker.github.io/ovo/manual/index.html"},
        {text:"在线演示",link:"https://yhfc1775-maker.github.io/ovo/demo/"},
      ]},
    ],
    socialLinks: [{ icon: "github", link: "https://github.com/yhfc1775-maker/ovo" }],
    search: { provider: "local" },
    outline: { level: [2, 3], label: "本页目录" },
    docFooter: { prev: "上一页", next: "下一页" },
    lastUpdated: { text: "最后更新" },
    returnToTopLabel: "回到顶部",
    sidebarMenuLabel: "菜单",
    darkModeSwitchLabel: "外观",
    footer: {
      message: "基于 GPLv3 发布 · 仅供学习研究使用",
    },
  },
});
