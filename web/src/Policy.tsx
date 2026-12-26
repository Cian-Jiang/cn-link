import { useState } from "react";
import { Check, Plus, RotateCcw, ShieldCheck, Trash2 } from "lucide-react";
import {
  request,
  stamp,
  type Settings,
  type State,
  type NodeInfo,
} from "./api";
import type { Run } from "./NodeList";
import { ProbeTargets } from "./ProbeTargets";

export const checks = [
  "连通性和延迟",
  "TCP 出口",
  "UDP / STUN",
  "QUIC / HTTP/3",
];
export const items = ["delay", "tcp", "udp", "quic"];
export const attribution = (
  <a
    className="source-link"
    href="https://db-ip.com/"
    target="_blank"
    rel="noreferrer"
  >
    IP Geolocation by DB-IP
  </a>
);

export function udpSummary(n: NodeInfo, s: State) {
  const [, udp, quic] = n.Checks;
  if (n.Type === "http" || n.UDP === false)
    return "节点不支持业务 UDP，不会改用直连";
  if (s.UDPBlocked) {
    const outside = [udp, quic].find((d) => d.Code && d.Code !== "CN");
    const reason = outside
      ? (outside === udp ? "UDP" : "QUIC") +
        " 出口位于 " +
        (outside.Region || outside.Code)
      : udp.Success && !udp.Valid
        ? "UDP 地区结果已过期"
        : "尚未确认 UDP 出口在中国大陆";
    return reason + "，已阻断业务 UDP，保留 TCP 和普通 DNS";
  }
  if (!s.Settings.Mainland) return "业务 UDP 按节点能力转发";
  return udp.Valid && udp.Code === "CN"
    ? "已确认 UDP 出口在中国大陆，允许业务 UDP"
    : "UDP 地区未确认，当前策略允许业务 UDP";
}

export function Details({ n, s }: { n: NodeInfo; s: State }) {
  return (
    <div className="evidence">
      {n.Checks.map((d, i) => (
        <div key={i}>
          <b>{checks[i + 1]}</b>
          <span>
            {d.IP || (d.Attempt ? "未确认" : "未检测")}
            {d.IP && " · " + (d.Region || d.Code || "地区未知")} {d.Network}{" "}
            {d.ASN > 0 && "AS" + d.ASN}
          </span>
          {d.Success > 0 && (
            <small>
              获取 IP 于 {stamp(d.Success)} ·{" "}
              {!d.Valid
                ? "已过期"
                : s.Settings.Plans[i].Lifetime
                  ? "有效至 " + stamp(d.Success + s.Settings.Plans[i].Lifetime)
                  : "永久有效，连接参数变化时清除"}
            </small>
          )}
          {d.Error && (
            <small className="bad">
              {stamp(d.Attempt)} {d.Error}
              {d.Status === "valid" ? "，沿用有效结果" : ""}
            </small>
          )}
        </div>
      ))}
      {attribution}
    </div>
  );
}

const units = [
  ["秒", 1],
  ["分钟", 60],
  ["小时", 3600],
  ["天", 86400],
] as const;
function Period({
  seconds,
  change,
  label,
  maxSeconds = 9_223_372_036, // Go time.Duration in whole seconds
}: {
  maxSeconds?: number;
  seconds: number;
  change: (v: number) => void;
  label: string;
}) {
  const [unit, setUnit] = useState<number>(
    () => [86400, 3600, 60, 1].find((x) => seconds % x === 0) || 1,
  );
  // An incomplete edit must not invalidate a disabled schedule.
  const [amount, setAmount] = useState(String(seconds / unit));
  function update(value: string, scale: number) {
    setAmount(value);
    setUnit(scale);
    const n = Number(value);
    if (Number.isInteger(n) && n > 0 && n * scale <= maxSeconds)
      change(n * scale);
  }
  return (
    <span className="period">
      <input
        aria-label={label + "数值"}
        type="number"
        step="1"
        min="1"
        required
        max={Math.floor(maxSeconds / unit)}
        value={amount}
        onChange={(e) => update(e.target.value, unit)}
      />
      <select
        aria-label={label + "单位"}
        value={unit}
        onChange={(e) => update(amount, Number(e.target.value))}
      >
        {units.map(([name, v]) => (
          <option key={v} value={v}>
            {name}
          </option>
        ))}
      </select>
    </span>
  );
}
function Toggle({
  label,
  value,
  set,
}: {
  label: string;
  value: boolean;
  set: (v: boolean) => void;
}) {
  return (
    <label className="opt">
      <input
        type="checkbox"
        checked={value}
        onChange={(e) => set(e.target.checked)}
      />
      {label}
    </label>
  );
}
function formatSeconds(seconds: number) {
  if (seconds % 86400 === 0) return seconds / 86400 + " 天";
  if (seconds % 3600 === 0) return seconds / 3600 + " 小时";
  if (seconds % 60 === 0) return seconds / 60 + " 分钟";
  return seconds + " 秒";
}
function suggestedEvery(lifetime: number) {
  return Math.max(1, Math.floor(lifetime / 4));
}
function Lifetime({
  label,
  seconds,
  change,
}: {
  label: string;
  seconds: number;
  change: (v: number) => void;
}) {
  const times = [0, 3600, 86400, 604800, 2592000];
  const [custom, setCustom] = useState(!times.includes(seconds));
  return (
    <div className="setting-line">
      <label>
        沿用结果{" "}
        <select
          aria-label={label + "结果有效期"}
          value={custom ? -1 : seconds}
          onChange={(e) => {
            const next = Number(e.target.value);
            setCustom(next < 0);
            change(next < 0 ? 7200 : next);
          }}
        >
          {["永久，直到节点参数变化", "1 小时", "24 小时", "7 天", "30 天"].map(
            (v, i) => (
              <option value={times[i]} key={v}>
                {v}
              </option>
            ),
          )}
          <option value={-1}>自定义</option>
        </select>
      </label>
      {custom && (
        <Period
          maxSeconds={Number.MAX_SAFE_INTEGER}
          seconds={seconds}
          change={change}
          label={label + "有效期"}
        />
      )}
    </div>
  );
}

export function Policy({
  s,
  run,
  reload,
}: {
  s: State;
  run: Run;
  reload: () => Promise<void>;
}) {
  const [c, set] = useState(s.Settings);
  const edit = (patch: Partial<Settings>) =>
    set((old) => ({ ...old, ...patch }));
  const [message, say] = useState(""),
    [pending, wait] = useState(false);
  async function action(op: string, url = "", ok = "已完成") {
    wait(true);
    say("");
    try {
      const r = await request(op, { URL: url });
      say(r.Value || ok);
      await reload();
    } catch (e) {
      say(e instanceof Error ? e.message : "操作失败");
    } finally {
      wait(false);
    }
  }
  const plan = (i: number, p: Partial<Settings["Plans"][number]>) =>
    edit({ Plans: c.Plans.map((x, j) => (i === j ? { ...x, ...p } : x)) });
  return (
    <section className="policy">
      <header>
        <h2>检测与出口策略</h2>
        <ShieldCheck />
      </header>
      <form
        onInvalidCapture={(e) => {
          const details = (e.target as HTMLElement).closest("details");
          if (details) details.open = true;
        }}
        onSubmit={(e) => {
          e.preventDefault();
          const d = new FormData(e.currentTarget);
          void run(
            "policy",
            {
              Settings: {
                ...c,
                Probes: d.getAll("Probes"),
                DNS: c.DNS.map((x) => x.trim()).filter(Boolean),
              },
            },
            "策略已保存",
          );
        }}
      >
        <h3 id="monitor">连通性和故障切换</h3>
        <div className="setting-line">
          <Toggle
            label="自动检测当前节点"
            value={c.Monitor}
            set={(Monitor) => edit({ Monitor })}
          />
          {c.Monitor && (
            <Period
              label="当前节点周期"
              seconds={c.Interval}
              change={(Interval) => edit({ Interval })}
            />
          )}
        </div>
        <Toggle
          label="当前节点连续两轮失败后，按顺序寻找备用节点"
          value={c.Failover}
          set={(Failover) => edit({ Failover })}
        />
        <div className="setting-line">
          <Toggle
            label="优先节点连续两轮恢复后自动切回"
            value={c.Restore}
            set={(Restore) => edit({ Restore })}
          />
          {c.Restore && (
            <Period
              label="回切检查周期"
              seconds={c.RestoreEvery}
              change={(RestoreEvery) => edit({ RestoreEvery })}
            />
          )}
        </div>
        <div className="setting-line">
          <Toggle
            label="批量检查全部候选的连通性"
            value={c.Bulk}
            set={(Bulk) => edit({ Bulk })}
          />
          {c.Bulk && (
            <Period
              label="批量检查周期"
              seconds={c.BulkEvery}
              change={(BulkEvery) => edit({ BulkEvery })}
            />
          )}
        </div>
        <p>
          关闭当前和批量检测后，不会按连通性自动切换。优先节点恢复检查单独执行。
        </p>
        <details id="targets">
          <summary>HTTPS 检测目标</summary>
          <ProbeTargets s={s} />
        </details>
        <h3 id="restrictions">出口限制</h3>
        <Toggle
          label="仅允许中国大陆出口"
          value={c.Mainland}
          set={(Mainland) =>
            edit({ Mainland, AllowDirect: Mainland ? false : c.AllowDirect })
          }
        />
        {c.Mainland ? (
          <div className="inset">
            <p>
              境外和无法确认的 TCP 出口不参与选择。没有合格候选时断网，不使用
              VPS 直连。
            </p>
            <Toggle
              label="使用节点前或结果过期时补测 TCP 地区"
              value={c.OnUse}
              set={(OnUse) => edit({ OnUse })}
            />
            <Toggle
              label="使用节点前或结果过期时补测 UDP 地区"
              value={c.OnUseUDP}
              set={(OnUseUDP) => edit({ OnUseUDP })}
            />
            <Toggle
              label="使用节点前或结果过期时补测 QUIC 地区"
              value={c.OnUseQUIC}
              set={(OnUseQUIC) => edit({ OnUseQUIC })}
            />
            {(!c.OnUse || !c.OnUseUDP || !c.OnUseQUIC) && (
              <p>
                关闭补测不影响已设置的定时检测、新增或变更检测，也可随时手动检测。
              </p>
            )}
            <label className="field">
              UDP 出口无法确认时
              <select
                value={c.UDPMode}
                onChange={(e) => edit({ UDPMode: e.target.value })}
              >
                <option value="block">只阻断业务 UDP，保留 TCP</option>
                <option value="prefer">优先换用已确认 UDP 的节点</option>
                <option value="allow">不阻断，继续使用当前节点</option>
              </select>
            </label>
            {c.UDPMode === "prefer" && c.OnUseUDP && (
              <div className="retry-settings">
                <label className="field">
                  UDP 补测总次数（含首次）
                  <input
                    aria-label="UDP 补测总次数"
                    type="number"
                    inputMode="numeric"
                    min="0"
                    step="1"
                    required
                    defaultValue={c.UDPRetry}
                    onChange={(e) => {
                      const input = e.currentTarget;
                      if (input.validity.valid)
                        edit({ UDPRetry: input.valueAsNumber });
                    }}
                  />
                </label>
                <p>
                  0 或 1 都只补测一次。是否发起首次请求由 UDP 补测开关决定。
                </p>
                {c.UDPRetry >= 2 && (
                  <div className="setting-line">
                    <span>追加重试间隔</span>
                    <Period
                      label="UDP 重试间隔"
                      seconds={c.UDPRetryEvery}
                      change={(UDPRetryEvery) => edit({ UDPRetryEvery })}
                    />
                  </div>
                )}
              </div>
            )}
            <p>
              {c.UDPMode === "prefer"
                ? "都不符合时保留当前 TCP，阻断业务 UDP。"
                : ""}
              UDP 或 QUIC 明确在境外时，始终阻断业务 UDP。普通 DNS
              仍由网关接管。
            </p>
          </div>
        ) : (
          <label className="field">
            全部候选确认失效时
            <select
              value={c.AllowDirect ? "direct" : "block"}
              onChange={(e) =>
                edit({ AllowDirect: e.target.value === "direct" })
              }
            >
              <option value="block">停止互联网访问（默认）</option>
              <option value="direct">
                临时使用 VPS 直连，目标会看到 VPS IP
              </option>
            </select>
          </label>
        )}
        <Toggle
          label="切换节点时断开旧连接并清理 DNS 缓存"
          value={c.CloseOld}
          set={(CloseOld) => edit({ CloseOld })}
        />
        <p>
          开启后视频或通话可能短暂中断。撤销授权时始终清理。仅允许 ping
          隧道网关。
        </p>
        <details id="plans">
          <summary>
            出口检测周期与有效期 · {c.Plans.filter((p) => p.Enabled).length}{" "}
            项定时检测
          </summary>
          <p>
            关闭定时检测后仍可手动检测。有效期从上次成功起算，失败不会续期。永久沿用可能错过服务商更换出口。
          </p>
          {c.Plans.map((p, i) => (
            <div key={i} className="inset">
              <div className="setting-line">
                <Toggle
                  label={"定时检测 " + checks[i + 1]}
                  value={p.Enabled}
                  set={(Enabled) => plan(i, { Enabled })}
                />
                {p.Enabled && (
                  <Period
                    label={checks[i + 1]}
                    seconds={p.Every}
                    change={(Every) => plan(i, { Every })}
                  />
                )}
              </div>
              {p.Enabled && (
                <select
                  aria-label={checks[i + 1] + "范围"}
                  value={p.Scope}
                  onChange={(e) => plan(i, { Scope: e.target.value })}
                >
                  <option value="active">仅当前节点</option>
                  <option value="all">全部候选</option>
                  <option value="missing">仅缺少有效结果的候选</option>
                </select>
              )}
              {p.Enabled && p.Scope === "missing" && (
                <p>只检测缺少或已过期的结果，不会在到期前重新检测。</p>
              )}
              <Lifetime
                label={checks[i + 1]}
                seconds={p.Lifetime}
                change={(Lifetime) => plan(i, { Lifetime })}
              />
              {p.Lifetime > 0 && !p.Enabled && (
                <div className="plan-hint">
                  {suggestedEvery(p.Lifetime) < p.Lifetime ? (
                    <>
                      <p>
                        结果将在 {formatSeconds(p.Lifetime)}
                        后过期。定时检测仍关闭，按需补测由出口限制中的开关控制。
                      </p>
                      <button
                        type="button"
                        onClick={() =>
                          plan(i, {
                            Enabled: true,
                            Every: suggestedEvery(p.Lifetime),
                            Scope: "active",
                          })
                        }
                      >
                        采用建议：每 {formatSeconds(suggestedEvery(p.Lifetime))}
                        仅当前节点
                      </button>
                    </>
                  ) : (
                    <p>当前时间精度无法提供早于到期的检测周期。仍可保存。</p>
                  )}
                </div>
              )}
              {p.Enabled && p.Lifetime > 0 && p.Every >= p.Lifetime && (
                <p className="plan-hint">
                  检测周期不早于结果有效期，到期前可能来不及更新。仍可保存。
                </p>
              )}
            </div>
          ))}
          {(["OnAdd", "OnChange"] as const).map((key, i) => (
            <div key={key}>
              <h3>{i ? "连接参数变化时检测" : "新增节点时检测"}</h3>
              <div className="setting-line">
                {checks.map((name, j) => (
                  <Toggle
                    label={name}
                    key={name}
                    value={c[key][j]}
                    set={(v) =>
                      edit({ [key]: c[key].map((x, k) => (k === j ? v : x)) })
                    }
                  />
                ))}
              </div>
            </div>
          ))}
        </details>
        <details id="dns">
          <summary>业务 DNS · {c.DNS.length} 个</summary>
          <p>
            通过所选节点解析。填写公网 IP、udp://、tls:// 或 https://
            地址。列表中的解析服务可以并发使用。
          </p>
          {c.DNS.map((v, i) => (
            <div className="setting-line" key={i}>
              <input
                aria-label={"DNS " + (i + 1)}
                placeholder="https://doh.pub/dns-query"
                value={v}
                onChange={(e) =>
                  edit({
                    DNS: c.DNS.map((x, j) => (j === i ? e.target.value : x)),
                  })
                }
              />
              <button
                type="button"
                disabled={pending || !v.trim()}
                onClick={() =>
                  action("dns-test", v.trim(), "解析正常 · " + v.trim())
                }
              >
                检测
              </button>
              <button
                type="button"
                title="删除 DNS"
                onClick={() => edit({ DNS: c.DNS.filter((_, j) => j !== i) })}
              >
                <Trash2 />
              </button>
            </div>
          ))}
          <div className="setting-line">
            <button type="button" onClick={() => edit({ DNS: [...c.DNS, ""] })}>
              <Plus />
              添加 DNS
            </button>
            <button type="button" onClick={() => edit({ DNS: s.DefaultDNS })}>
              <RotateCcw />
              恢复默认
            </button>
            <button
              type="button"
              disabled={pending}
              onClick={() => action("dns-flush", "", "DNS 缓存已清理")}
            >
              清理缓存
            </button>
          </div>
        </details>
        <details id="geo">
          <summary>IP 归属地数据库 · {s.Geo.Version || "暂无数据"}</summary>
          <p>
            {attribution} · 更新于 {stamp(s.Geo.Updated)} ·
            免费库的地区和网络信息可能有误。
          </p>
          <div className="setting-line">
            <Toggle
              label="自动更新数据库"
              value={c.GeoAuto}
              set={(GeoAuto) => edit({ GeoAuto })}
            />
            {c.GeoAuto && (
              <Period
                label="数据库更新周期"
                seconds={c.GeoEvery}
                change={(GeoEvery) => edit({ GeoEvery })}
              />
            )}
          </div>
          <div className="setting-line">
            <button
              type="button"
              disabled={pending || s.Geo.Busy}
              onClick={() => action("geo-check")}
            >
              检查更新
            </button>
            <button
              type="button"
              disabled={pending || s.Geo.Busy}
              onClick={() => action("geo-update")}
            >
              立即更新
            </button>
          </div>
        </details>
        {(pending || message) && (
          <p role="status">{pending ? "正在处理…" : message}</p>
        )}
        <button className="primary">
          <Check />
          保存策略
        </button>
      </form>
    </section>
  );
}
