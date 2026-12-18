// Console internationalisation.
//
// Keys are the English source strings. That keeps the code readable and makes a
// missing translation obvious in the UI rather than in a build log: an
// untranslated string falls back to English, never to a raw key like
// "peers.empty".
import { createContext, useCallback, useContext } from "react";

export type Lang = "zh" | "en";

export const LANGUAGES: { id: Lang; label: string }[] = [
  { id: "en", label: "English" },
  { id: "zh", label: "中文" },
];

const zh: Record<string, string> = {
  // shell
  "connecting…": "连接中…",
  "unnamed node": "未命名节点",
  "unnamed cluster": "未命名集群",
  "Loading…": "加载中…",
  Overview: "概览",
  Peers: "对端",
  Resources: "资源",
  Grants: "授权",
  Audit: "审计",
  Jobs: "任务",
  "Cluster upgrade": "集群升级",
  "Uses the artifacts already placed in the data directory. The job survives a restart, including this node's own.":
    "使用已放在数据目录里的制品。任务在重启后仍可继续，包括本节点自己的升级。",
  "target version": "目标版本",
  "upgrade cluster": "升级集群",
  "No jobs yet.": "还没有任务。",
  cancel: "取消",
  State: "状态",
  Detail: "详情",
  Topology: "拓扑",
  Nodes: "节点",
  Version: "版本",
  Address: "地址",
  Net: "网络",
  "Network test": "网络测试",
  "Sends probes over the real path to the target and separates loss from blackout windows.":
    "沿真实路径向目标发探测，区分丢包和整段不通的时间窗。",
  target: "目标",
  via: "中继",
  "executed by": "执行节点",
  seconds: "秒数",
  "interval ms": "间隔(ms)",
  start: "开始",
  "running…": "运行中…",
  sent: "发送",
  received: "收到",
  lost: "丢失",
  reconnects: "重连",
  outages: "整段不通",
  open: "打开",
  "No cluster view yet.": "还没有集群视图。",

  // overview
  Node: "节点",
  Cluster: "集群",
  "Public key": "公钥",
  "Peers count": "对端数量",
  "{total} total · {cluster} in this cluster · {friends} friends":
    "共 {total} 个 · 本集群 {cluster} 个 · 好友 {friends} 个",
  "Resources count": "资源数量",
  "{n} shared": "共享 {n} 个",
  "Grants count": "授权数量",
  "{n} issued": "已发放 {n} 个",

  // peers
  "No peers yet. Run": "还没有对端。在本节点运行",
  "on this node and": "，在另一台运行",
  "on the other.": "。",
  Relation: "关系",
  Alias: "别名",
  "Last address": "最后地址",
  Added: "加入时间",

  // names form
  Names: "名称",
  "Display names only. The node id and cluster id stay the real identity.":
    "只是显示名称。节点 id 和集群 id 才是真实身份。",
  "node name": "节点名称",
  "cluster name": "集群名称",
  save: "保存",
  saved: "已保存",
  deleted: "已删除",
  "living room pi": "客厅的树莓派",
  "my home": "我的家",

  // public entry form
  "Public entry": "公网入口",
  "Where other nodes reach this one from the internet. Nothing can discover this for you, so declare it here.":
    "其他节点从这个地址访问本节点。程序无法自行发现公网地址，所以需要在这里声明。",
  addresses: "地址",
  roles: "角色",
  delete: "删除",

  // resources
  "this node": "本节点",
  current: "当前",
  unreachable: "不可达",
  "no route to this node": "无法连接到该节点",
  "shares nothing": "没有共享任何资源",
  ID: "ID",
  Kind: "类型",
  Title: "标题",
  Visibility: "可见性",
  Operations: "操作",

  // grants
  Friend: "好友",
  Resource: "资源",
  TTL: "有效期",
  "select…": "请选择…",
  "1 hour": "1 小时",
  "1 day": "1 天",
  "no expiry": "永不过期",
  Grant: "授权",
  "No grants issued.": "尚未发放授权。",
  "never expires": "永不过期",
  "expired {time}": "已于 {time} 过期",
  "until {time}": "有效至 {time}",
  Peer: "对端",
  Validity: "有效期",
  Revoke: "撤销",

  // audit
  "No audit entries.": "暂无审计记录。",
  When: "时间",
  Action: "动作",
  Actor: "操作者",
  Target: "目标",
  Result: "结果",
};

export function translate(lang: Lang, key: string, vars?: Record<string, string | number>): string {
  const text = lang === "zh" ? (zh[key] ?? key) : key;
  if (!vars) return text;
  return text.replace(/\{(\w+)\}/g, (_, name: string) => String(vars[name] ?? `{${name}}`));
}

type LangState = { lang: Lang; setLang: (lang: Lang) => void };

// The default keeps components usable in tests and storybook-style rendering
// where no provider is mounted.
export const LangContext = createContext<LangState>({ lang: "en", setLang: () => {} });

export function useLang(): LangState {
  return useContext(LangContext);
}

export function useT() {
  const { lang } = useContext(LangContext);
  return useCallback(
    (key: string, vars?: Record<string, string | number>) => translate(lang, key, vars),
    [lang],
  );
}

// initialLang picks the stored choice, then the browser's preference.
export function initialLang(): Lang {
  const stored = localStorage.getItem("raa.lang");
  if (stored === "zh" || stored === "en") return stored;
  return navigator.language.toLowerCase().startsWith("zh") ? "zh" : "en";
}
