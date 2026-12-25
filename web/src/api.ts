export type Settings = {
  Host: string;
  Subnet: string;
  Probes: string[];
  Port: number;
  Interval: number;
  AllowDirect: boolean;
  AllowICMP: boolean;
};
export type Peer = {
  Name: string;
  ID: string;
  Enabled: boolean;
  IP: string;
  RX: number;
  TX: number;
  Handshake: number;
};
export type NodeInfo = {
  Name: string;
  ID: string;
  Type: string;
  UDP?: boolean;
  Health: { State: string; Delay: number; Checked: number };
};
export type NodeFilter = {
  ID: string;
  Name: string;
  Query: string;
  Exclude: string;
  Feed: string;
  Membership: string;
  Result: string;
  Max: number;
  Paused: boolean;
};
export type Feed = {
  Pending: number;
  ID: string;
  Name: string;
  Local: boolean;
  Updated: number;
  Next: number;
  Hours: number;
  Expires: number;
  Remaining: number;
  Error: string;
  Fetching: boolean;
  Nodes: NodeInfo[];
};
export type WebSettings = {
  IP: string;
  Port: number;
  Available: boolean;
  Busy: boolean;
  Changing: boolean;
  Plan: { IP: string; Port: number; Fingerprint: string; Renew?: boolean } | null;
  Message: string;
  Failed: boolean;
  CertExpires: number;
  CertFingerprint: string;
  AutoRenew: boolean;
};
export type State = {
  WebAccess: WebSettings;
  DefaultProbes: string[];
  Peers: Peer[];
  Feeds: Feed[];
  Filters: NodeFilter[];
  Settings: Settings;
  Events: { At: number; Message: string }[];
  WireGuard: boolean;
  Running: boolean;
  Active: string;
  Order: string[];
  Probing: boolean;
  Fault: string;
};
export async function request(op: string, data?: unknown) {
  const res = await fetch(
    "/api/" + op,
    data === undefined
      ? {}
      : {
          method: "POST",
          headers:
            data instanceof FormData
              ? { "X-CN-Link": "1" }
              : { "Content-Type": "application/json", "X-CN-Link": "1" },
          body: data instanceof FormData ? data : JSON.stringify(data),
        },
  );
  if (res.status === 401) {
    window.dispatchEvent(new Event("expired"));
    throw Error("请重新登录");
  }
  if (res.status === 413) throw Error("上传内容超过服务器允许的大小");
  const text = await res.text();
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  let result: any = {};
  if (text) {
    try {
      result = JSON.parse(text);
    } catch {
      if (!res.ok) throw Error("请求失败（HTTP " + res.status + "）");
      throw Error("服务器返回了无效响应");
    }
  }
  if (!res.ok) throw Error(result.Error || "请求失败（HTTP " + res.status + "）");
  return result;
}
export function bytes(v: number) {
  if (v < 0) return "未提供";
  const i = Math.min(4, Math.floor(Math.log(Math.max(v, 1)) / Math.log(1024)));
  return (
    (v / 1024 ** i).toFixed(i ? 1 : 0) + " " + ["B", "KB", "MB", "GB", "TB"][i]
  );
}
export const stamp = (n: number) =>
  n
    ? new Date(n * 1000).toLocaleString("zh-CN", {
        month: "2-digit",
        day: "2-digit",
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
      })
    : "暂无";
export const age = (n: number) => {
  const s = Math.max(0, Math.round(Date.now() / 1000 - n));
  return !n
    ? "未握手"
    : s < 60
      ? s + " 秒前"
      : s < 3600
        ? Math.floor(s / 60) + " 分钟前"
        : stamp(n);
};
export const recent = (p: Peer) =>
  p.Enabled && Date.now() / 1000 - p.Handshake < 180;
