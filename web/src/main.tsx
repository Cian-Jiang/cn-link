import {
  useEffect,
  useRef,
  useState,
  type ReactNode,
  type FormEvent,
} from "react";
import { createRoot } from "react-dom/client";
import { QRCodeSVG } from "qrcode.react";
import {
  ArrowDownLeft,
  ArrowUpRight,
  Check,
  ChevronRight,
  Clock3,
  Cloud,
  Download,
  Earth,
  KeyRound,
  LayoutDashboard,
  Link2,
  Upload,
  LogOut,
  Network,
  Waypoints,
  PenLine,
  Plus,
  Power,
  QrCode,
  RefreshCw,
  Router,
  Server,
  Settings2,
  ShieldCheck,
  ShieldAlert,
  Trash2,
  X,
} from "lucide-react";
import {
  request,
  bytes,
  age,
  recent,
  stamp,
  type State,
  type Peer,
  type Feed,
} from "./api";
import { ProbeTargets } from "./ProbeTargets";
import { WebAccess } from "./WebAccess";
import { Components } from "./Components";
import { Nodes } from "./Nodes";
import "./style.css";

const pages = ["概览", "VPN 客户端", "订阅与节点", "设置"];
const icons = [LayoutDashboard, Router, Waypoints, Settings2];
const logo = (
  <div className="brand">
    <span className="mark">
      <Network />
    </span>
    CN-Link
  </div>
);
type Modal = {
  title: string;
  content: ReactNode;
  action?: (form: FormData) => Promise<void>;
  label?: string;
  danger?: boolean;
};
function Dialog({
  modal: m,
  close,
  busy,
  error,
}: {
  modal: Modal;
  close: () => void;
  busy: boolean;
  error: string;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    ref.current?.showModal();
  }, []);
  return (
    <dialog
      ref={ref}
      onCancel={(e) => {
        e.preventDefault();
        if (!busy) close();
      }}
    >
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void m.action?.(new FormData(e.currentTarget));
        }}
      >
        <header>
          <h2>{m.title}</h2>
          <button
            type="button"
            className="plain"
            disabled={busy}
            title="关闭"
            onClick={close}
          >
            <X />
          </button>
        </header>
        {m.content}
        {error && (
          <p className="bad" role="alert">
            {error}
          </p>
        )}
        {m.action && (
          <footer>
            <button type="button" disabled={busy} onClick={close}>
              取消
            </button>
            <button className={m.danger ? "danger" : "primary"} disabled={busy}>
              {busy ? "处理中…" : m.label || "保存"}
            </button>
          </footer>
        )}
      </form>
    </dialog>
  );
}
function Field({
  label,
  name,
  value,
  type = "text",
  hint,
  required = true,
}: {
  label: string;
  name: string;
  value?: string | number;
  type?: string;
  hint?: string;
  required?: boolean;
}) {
  return (
    <label className="field">
      {label}
      <input
        required={required}
        type={type}
        step={type === "number" ? 1 : undefined}
        name={name}
        defaultValue={value}
        autoComplete={
          type === "password"
            ? name === "Old"
              ? "current-password"
              : "new-password"
            : "off"
        }
        placeholder={hint}
      />
    </label>
  );
}
function FeedFields({ feed: f }: { feed?: Feed }) {
  const [local, setLocal] = useState(f?.Local ?? false);
  return (
    <>
      {!f && (
        <div className="source-tabs" role="group" aria-label="导入方式">
          <button
            type="button"
            aria-pressed={!local}
            onClick={() => setLocal(false)}
          >
            <Link2 />
            订阅链接
          </button>
          <button
            type="button"
            aria-pressed={local}
            onClick={() => setLocal(true)}
          >
            <Upload />
            上传文件
          </button>
        </div>
      )}
      <Field
        label="订阅名称（选填）"
        name="Name"
        value={f?.Name}
        required={false}
        hint={local ? "默认使用文件名" : "默认使用订阅域名"}
      />
      {local ? (
        <>
          <label className="field">
            订阅文件
            <input
              type="file"
              name="File"
              required
              accept=".yaml,.yml,.txt,.conf,.json,application/yaml,text/yaml,text/plain"
              onChange={(e) => {
                const input = e.currentTarget;
                input.setCustomValidity(
                  (input.files?.[0]?.size ?? 0) > 8 * 1024 * 1024
                    ? "文件不能超过 8 MiB"
                    : "",
                );
                if (!input.validity.valid && input.files?.length)
                  input.reportValidity();
              }}
            />
          </label>
          <p>
            支持 .yaml、.yml 和包含 URI 或 Base64 节点的文本文件，最大 8
            MiB。只在导入时读取节点和引用的远程集合，不会定时更新。
          </p>
          {f && (
            <p>
              同名节点保留原有优先级，缺少的节点移出候选。符合已启用筛选的新节点会追加到队尾。
            </p>
          )}
        </>
      ) : (
        <>
          <Field
            label="HTTPS 订阅地址"
            name="URL"
            type="url"
            required={!f}
            hint={f ? "留空保留原地址" : "https://…"}
          />
          <Field
            label="每隔多少小时自动更新"
            name="Hours"
            type="number"
            value={f?.Hours || 6}
          />
          <p>
            支持 Clash YAML、节点 URI 列表和 Base64
            订阅。只导入节点，不采用服务商的分流规则。
          </p>
        </>
      )}
    </>
  );
}
function App() {
  const [state, setState] = useState<State | null>(),
    [page, setPage] = useState(sessionStorage.getItem("appUpgrade") ? 3 : 0),
    [busy, setBusy] = useState(false),
    [error, setError] = useState(""),
    [notice, setNotice] = useState(""),
    [modal, setModal] = useState<Modal>(),
    [offline, setOffline] = useState(false);
  const lock = useRef(false),
    seq = useRef(0);
  function dialog(m?: Modal) {
    setError("");
    setModal(m);
  }
  async function reload() {
    const i = ++seq.current;
    try {
      const next = await request("state");
      if (i === seq.current) {
        setState(next);
        setOffline(false);
      }
    } catch {
      if (i === seq.current) setOffline(true);
    }
  }
  useEffect(() => {
    const expire = () => {
      seq.current++;
      setState(null);
      setPage(sessionStorage.getItem("appUpgrade") ? 3 : 0);
      dialog();
      setOffline(false);
    };
    window.addEventListener("expired", expire);
    void reload();
    const timer = setInterval(() => {
      if (
        !lock.current &&
        document.visibilityState === "visible" &&
        state !== null
      )
        void reload();
    }, 5000);
    return () => {
      clearInterval(timer);
      window.removeEventListener("expired", expire);
    };
  }, [state === null]);
  useEffect(() => {
    if (!notice) return;
    const id = setTimeout(() => setNotice(""), 3400);
    return () => clearTimeout(id);
  }, [notice]);
  async function run(
    op: string,
    body: object,
    msg?: string,
    done?: (value: string) => void,
  ) {
    if (lock.current) return;
    lock.current = true;
    setBusy(true);
    setError("");
    setNotice("");
    try {
      const result = await request(op, body);
      dialog();
      if (op === "logout") {
        window.dispatchEvent(new Event("expired"));
        return;
      }
      if (op === "login" && sessionStorage.getItem("appUpgrade")) {
        window.location.reload();
        return;
      }
      await reload();
      done?.(result.Value);
      if (msg) setNotice(msg);
    } catch (e) {
      setError(e instanceof Error ? e.message : "请求失败");
      if (op !== "login") void reload();
    } finally {
      setBusy(false);
      lock.current = false;
    }
  }
  function login(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    void run("login", { Password: new FormData(e.currentTarget).get("pwd") });
  }
  if (!state)
    return (
      <div className="login">
        <div className="loginbox">
          {logo}
          {state === null ? (
            <form onSubmit={login}>
              <h1>登录家庭网关</h1>
              <p>
                {sessionStorage.getItem("appUpgrade")
                  ? "网关已重启，请用原密码登录查看升级结果。"
                  : "使用 CN-Link 管理员密码"}
              </p>
              <label className="field">
                管理员密码
                <input
                  type="password"
                  name="pwd"
                  autoComplete="current-password"
                  required
                  autoFocus
                />
              </label>
              {error && (
                <p className="bad" role="alert">
                  {error}
                </p>
              )}
              <button className="primary" disabled={busy}>
                {busy ? "正在登录…" : "登录"} <ChevronRight />
              </button>
            </form>
          ) : (
            <p>{offline ? "无法连接管理服务，正在重试…" : "连接中…"}</p>
          )}
        </div>
      </div>
    );
  const s = state,
    c = s.Settings;
  const active = s.Feeds.flatMap((f) => f.Nodes).find((n) => n.ID === s.Active);
  const blocked = s.Active === "REJECT" || !s.Running;
  const direct = s.Active === "VPS-EMERGENCY";
  const status = offline
    ? "状态未知"
    : direct
      ? "VPS 直连"
      : blocked
        ? "已阻断"
        : active?.Name || "正在核对";
  const go = (i: number) => {
    setPage(i);
    setError("");
    window.scrollTo(0, 0);
  };
  function confirm(
    title: string,
    content: string,
    op: string,
    data: object,
    label: string,
  ) {
    dialog({
      title,
      content: <p>{content}</p>,
      action: () => run(op, data, "已生效"),
      label,
      danger: true,
    });
  }
  function editFeed(f?: Feed) {
    dialog({
      title: f?.Local ? "重新上传文件" : f ? "编辑订阅" : "添加订阅",
      content: <FeedFields feed={f} />,
      label: f?.Local ? "替换文件" : f ? "保存并更新" : "导入节点",
      action: (d) => {
        if (d.has("File")) {
          if (f) d.set("ID", f.ID);
          return run("upload", d, f ? "文件已替换" : "文件已导入");
        }
        return run(
          "feed",
          {
            ID: f?.ID,
            Name: d.get("Name"),
            URL: d.get("URL"),
            Hours: Number(d.get("Hours")),
          },
          "订阅已更新",
        );
      },
    });
  }
  function editPeer(p?: Peer) {
    dialog({
      title: p ? "修改名称" : "添加 VPN 客户端",
      content: (
        <Field
          label="设备名称"
          name="Name"
          value={p?.Name}
          hint="例如 澳洲家里"
        />
      ),
      action: (d) =>
        run(
          p ? "rename" : "new-peer",
          { ID: p?.ID, Name: d.get("Name") },
          p ? "已改名" : "已创建，可下载配置",
        ),
    });
  }
  function config(p: Peer, qr: boolean) {
    void run("config", { ID: p.ID }, "", (value) => {
      if (qr) {
        dialog({
          title: p.Name,
          content: (
            <div className="qr">
              <QRCodeSVG value={value} size={240} />
              <p>包含客户端私钥，请仅用自己的设备扫描。</p>
            </div>
          ),
        });
        return;
      }
      const url = URL.createObjectURL(
        new Blob([value], { type: "text/plain" }),
      );
      const a = document.createElement("a");
      a.href = url;
      a.download = "cnlink-" + p.ID + ".conf";
      a.click();
      setTimeout(() => URL.revokeObjectURL(url), 2000);
    });
  }
  function changeVPN() {
    dialog({
      title: "VPN 服务端",
      content: (
        <>
          <Field
            label="VPS 公网 IPv4 或域名"
            name="Host"
            value={c.Host}
            hint="vpn.example.com"
          />
          <Field
            label="对外 UDP 端口"
            name="Port"
            type="number"
            value={c.Port}
          />
          <Field label="隧道网段" name="Subnet" value={c.Subnet} />
          <p>
            用于给 VPN
            服务端和客户端分配内部地址。通常保留默认值，避免与家庭局域网、VPS 或
            Docker 网段重叠。
          </p>
          <p>
            容器固定监听 51820/UDP。更改公网端口还需修改 Docker
            映射与防火墙。地址、端口或网段变更后，所有客户端都要重新导入配置。
          </p>
        </>
      ),
      action: (d) =>
        run(
          "vpn-settings",
          {
            Settings: {
              ...c,
              Host: d.get("Host"),
              Port: Number(d.get("Port")),
              Subnet: d.get("Subnet"),
            },
          },
          "VPN 设置已保存",
        ),
    });
  }
  const group = (title: string, desc: string, ok: boolean) => (
    <div className="metric">
      <span>
        <i className={ok && !offline ? "on" : ""} />
        {title}
      </span>
      <strong>{offline ? "未知" : desc}</strong>
    </div>
  );
  return (
    <div className="layout">
      <aside>
        {logo}
        <nav>
          {pages.map((name, i) => {
            const Icon = icons[i];
            return (
              <button
                key={name}
                className={page === i ? "selected" : ""}
                onClick={() => go(i)}
              >
                <Icon />
                {name}
              </button>
            );
          })}
        </nav>
        <div className="account">
          <div>
            <i className={!offline ? "on" : ""} />
            管理服务{offline ? "离线" : "已连接"}
          </div>
          <button
            className="plain"
            title="退出登录"
            onClick={() => run("logout", {})}
          >
            <LogOut />
          </button>
        </div>
      </aside>
      <main>
        <div className="top">
          <div>
            <span className="eyebrow">家庭网关</span>
            <h1>{pages[page]}</h1>
          </div>
          <div className="tools">
            {busy && <span>处理中…</span>}
            <button
              className="plain"
              title="刷新"
              onClick={() => void reload()}
            >
              <RefreshCw />
            </button>
            <button
              className="plain mobile"
              title="退出登录"
              onClick={() => run("logout", {})}
            >
              <LogOut />
            </button>
          </div>
        </div>
        {offline && (
          <div className="alert">管理服务连接中断，以下是上次读取的数据。</div>
        )}
        {!offline && s.Fault && (
          <div className="alert">
            {s.Fault} <button onClick={() => run("retry", {})}>立即重试</button>
          </div>
        )}
        {direct && (
          <div className="alert">
            正在使用 VPS 直连。选定节点恢复后自动结束直连。
          </div>
        )}
        {error && !modal && (
          <div className="alert" role="alert">
            {error}
            <button
              title="关闭提示"
              className="plain"
              onClick={() => setError("")}
            >
              <X />
            </button>
          </div>
        )}
        <fieldset disabled={busy || offline}>
          {page === 0 && (
            <>
              <section className="hero">
                <div>
                  <span className="hero-label">
                    <Earth />
                    当前出口
                  </span>
                  <h2>{status}</h2>
                  <p>
                    {offline
                      ? "等待重新连接"
                      : !s.Running
                        ? "正在连接代理内核"
                        : !s.Order.length
                          ? "还没有候选节点，VPN 互联网流量已阻断。"
                          : s.Probing
                            ? "正在检测候选节点…"
                            : active
                              ? "全部客户端共用此出口 · " +
                                (active.Health.Delay || "—") +
                                " ms"
                              : direct
                                ? "所有候选节点均不可用"
                                : "等待可用节点，未放行互联网流量。"}
                  </p>
                  <div className="tools">
                    <button onClick={() => go(2)}>
                      {s.Order.length ? "切换节点" : "配置节点"}
                      <ChevronRight />
                    </button>
                    <button
                      disabled={blocked}
                      className="glass"
                      onClick={() =>
                        run("exit", {}, "", (ip) =>
                          dialog({
                            title: "出口 IP",
                            content: (
                              <>
                                <h2>{ip}</h2>
                                <p>
                                  经当前代理出口查询到的公网 IP。请从家中设备另行核对实际路径。
                                </p>
                              </>
                            ),
                          }),
                        )
                      }
                    >
                      检测出口
                    </button>
                  </div>
                </div>
                <div className="routeart" aria-hidden="true">
                  <div className="orbit"></div>
                  <Router />
                  <div className="dashes" />
                  <Server />
                  <div className="dashes" />
                  {blocked ? <ShieldAlert /> : <Cloud />}
                </div>
              </section>
              <section className="metrics">
                {group(
                  "WireGuard",
                  s.WireGuard ? "运行中" : "未就绪",
                  s.WireGuard,
                )}
                {group("Mihomo", s.Running ? "运行中" : "未就绪", s.Running)}
                {group(
                  "近期握手",
                  s.Peers.filter(recent).length + " / " + s.Peers.length,
                  s.Peers.some(recent),
                )}
                {group(
                  "订阅来源",
                  s.Feeds.length + " 个",
                  !!s.Feeds.length && !s.Feeds.some((f) => f.Error),
                )}
              </section>
              <div className="split">
                <section>
                  <header>
                    <h2>客户端</h2>
                    <button className="plain" onClick={() => go(1)}>
                      管理
                      <ChevronRight />
                    </button>
                  </header>
                  {!s.Peers.length && (
                    <div className="empty">
                      <Router />
                      <b>连接家里的路由器</b>
                      <p>创建客户端，将配置导入 ASUS VPN Fusion。</p>
                      <button onClick={() => go(1)}>前往 VPN 设置</button>
                    </div>
                  )}
                  {s.Peers.map((p) => (
                    <div key={p.ID} className="row">
                      <div className="grow">
                        <b>{p.Name}</b>
                        <p>{p.Enabled ? age(p.Handshake) : "已停用"}</p>
                      </div>
                      <div className="traffic">
                        <span>
                          <ArrowDownLeft />
                          {bytes(p.RX)}
                        </span>
                        <span>
                          <ArrowUpRight />
                          {bytes(p.TX)}
                        </span>
                      </div>
                    </div>
                  ))}
                  <p>流量以服务器收发为准，隧道重建后重新计数。</p>
                </section>
                <section>
                  <header>
                    <h2>运行记录</h2>
                    <Clock3 />
                  </header>
                  <div className="events">
                    {s.Events.map((e, i) => (
                      <div key={i}>
                        <time>{stamp(e.At)}</time>
                        <span>{e.Message}</span>
                      </div>
                    ))}
                  </div>
                </section>
              </div>
              {s.Feeds.map((f) => (
                <section key={f.ID} className="row">
                  <div className="grow">
                    <b>{f.Name}</b>
                    <p>
                      {f.Local ? "文件导入" : "上次更新"} {stamp(f.Updated)}　
                      {f.Error}
                    </p>
                  </div>
                  {f.Local ? (
                    <button onClick={() => editFeed(f)}>
                      <Upload />
                      重新上传
                    </button>
                  ) : (
                    <button onClick={() => run("feed", { ID: f.ID }, "已更新")}>
                      <RefreshCw />
                      更新
                    </button>
                  )}
                </section>
              ))}
            </>
          )}
          {page === 1 && (
            <>
              <section>
                <header>
                  <h2>WireGuard 服务端</h2>
                  <button onClick={changeVPN}>
                    <PenLine />
                    编辑
                  </button>
                </header>
                <div className="facts">
                  <div>
                    公网端点<b>{c.Host ? c.Host + ":" + c.Port : "尚未设置"}</b>
                  </div>
                  <div>
                    容器监听<b>51820 / UDP</b>
                  </div>
                  <div>
                    隧道网段<b>{c.Subnet}</b>
                  </div>
                </div>
                <p>
                  客户端导入后，在华硕 VPN Fusion 指定受管设备。务必核对路由器
                  DNS、IPv6 和隧道断线后的行为。
                </p>
              </section>
              <section>
                <header>
                  <h2>
                    客户端 <small>{s.Peers.length}</small>
                  </h2>
                  <button className="primary" onClick={() => editPeer()}>
                    <Plus />
                    添加客户端
                  </button>
                </header>
                {!s.Peers.length && (
                  <p>
                    每个接入设备使用一份独立配置。路由器后的设备共用路由器的配置。
                  </p>
                )}
                {s.Peers.map((p) => (
                  <div className="peer" key={p.ID}>
                    <div className="row">
                      <div className="grow">
                        <b>{p.Name}</b>{" "}
                        <span className={"badge " + (recent(p) ? "good" : "")}>
                          {!p.Enabled
                            ? "停用"
                            : recent(p)
                              ? "近期活跃"
                              : p.Handshake
                                ? "长时间无握手"
                                : "等待握手"}
                        </span>
                        <p>
                          {p.IP} · 最近握手 {age(p.Handshake)}
                        </p>
                        <p>
                          接收 {bytes(p.RX)}　发送 {bytes(p.TX)}
                        </p>
                      </div>
                      <div className="tools">
                        <button onClick={() => config(p, false)}>
                          <Download />
                          配置
                        </button>
                        <button
                          title="显示二维码"
                          onClick={() => config(p, true)}
                        >
                          <QrCode />
                        </button>
                      </div>
                    </div>
                    <div className="tools">
                      <button onClick={() => editPeer(p)}>
                        <PenLine />
                        改名
                      </button>
                      <button
                        onClick={() =>
                          run(
                            p.Enabled ? "disable" : "enable",
                            { ID: p.ID },
                            "已生效",
                          )
                        }
                      >
                        <Power />
                        {p.Enabled ? "停用" : "恢复"}
                      </button>
                      <button
                        onClick={() =>
                          confirm(
                            "重置密钥",
                            "旧配置将失效，需要在 " +
                              p.Name +
                              " 重新导入配置。",
                            "rotate",
                            { ID: p.ID },
                            "重置",
                          )
                        }
                      >
                        <KeyRound />
                        重置密钥
                      </button>
                      <button
                        onClick={() =>
                          confirm(
                            "删除客户端",
                            "删除后 " +
                              p.Name +
                              " 的配置将失效。如需暂时断开，可选择停用。",
                            "remove-peer",
                            { ID: p.ID },
                            "删除",
                          )
                        }
                      >
                        <Trash2 />
                        删除
                      </button>
                    </div>
                  </div>
                ))}
              </section>
            </>
          )}
          {page === 2 && (
            <Nodes
              s={s}
              run={run}
              reload={reload}
              edit={editFeed}
              remove={(f) =>
                confirm(
                  "删除订阅",
                  "将同时移除 " +
                    f.Name +
                    " 的节点和候选。没有候选时会停止转发。",
                  "remove-feed",
                  { ID: f.ID },
                  "删除",
                )
              }
            />
          )}
          {page === 3 && (
            <>
              <section>
                <header>
                  <h2>故障转移</h2>
                  <ShieldCheck />
                </header>
                <form
                  key={JSON.stringify(c)}
                  onSubmit={(e) => {
                    e.preventDefault();
                    const d = new FormData(e.currentTarget);
                    void run(
                      "policy",
                      {
                        Settings: {
                          ...c,
                          Interval: Number(d.get("Interval")),
                          Probes: d.getAll("Probes"),
                          AllowDirect: d.get("policy") === "direct",
                          AllowICMP: d.get("icmp") === "tunnel",
                        },
                      },
                      "故障策略已生效",
                    );
                  }}
                >
                  <Field
                    name="Interval"
                    label="检测间隔（秒）"
                    type="number"
                    value={c.Interval}
                  />
                  <ProbeTargets s={s} />
                  <p>
                    每个网址最多等待 5
                    秒。连续两轮全部失败才切换，已失效节点连续两轮成功后按优先级切回。
                  </p>
                  <h3>所有候选节点均失效时</h3>
                  <label className="choice">
                    <input
                      name="policy"
                      value="block"
                      type="radio"
                      defaultChecked={!c.AllowDirect}
                    />
                    <span>
                      停止互联网访问（默认）
                      <p>继续检测候选，不使用 VPS 直连。</p>
                    </span>
                  </label>
                  <label className="choice">
                    <input
                      name="policy"
                      value="direct"
                      type="radio"
                      defaultChecked={c.AllowDirect}
                    />
                    <span>
                      临时使用 VPS 直连
                      <p>
                        目标网站将看到 VPS 的公网 IP。节点恢复后自动切回代理。
                      </p>
                    </span>
                  </label>
                  <h3>隧道 ICMP（ping）</h3>
                  <label className="choice">
                    <input
                      name="icmp"
                      value="gateway"
                      type="radio"
                      defaultChecked={!c.AllowICMP}
                    />
                    <span>
                      仅允许 ping 隧道网关（默认）
                      <p>
                        允许客户端 ping 隧道网关测试 WireGuard
                        连通性，不向代理隧道转发公网 ICMP。
                      </p>
                    </span>
                  </label>
                  <label className="choice">
                    <input
                      name="icmp"
                      value="tunnel"
                      type="radio"
                      defaultChecked={c.AllowICMP}
                    />
                    <span>
                      允许客户端经隧道发送 IPv4 ICMP
                      <p>
                        放行 ping 和路径 MTU 分片协商。多数代理协议不转发
                        ICMP，ping 公网可能由本地内核回应，不代表回国节点可用。
                      </p>
                    </span>
                  </label>
                  <button className="primary">
                    <Check />
                    保存策略
                  </button>
                </form>
              </section>
              <WebAccess access={s.WebAccess} host={c.Host} reload={reload} />
              <Components />
              <section>
                <header>
                  <h2>管理员</h2>
                  <button
                    onClick={() =>
                      dialog({
                        title: "修改管理员密码",
                        content: (
                          <>
                            <Field
                              name="Old"
                              label="当前密码"
                              type="password"
                            />
                            <Field
                              name="Password"
                              label="新密码（10–72 字节）"
                              type="password"
                            />
                          </>
                        ),
                        action: (d) =>
                          run(
                            "password",
                            Object.fromEntries(d),
                            "密码已修改，其他会话已退出",
                          ),
                      })
                    }
                  >
                    修改密码
                  </button>
                </header>
                <p>
                  使用 HTTPS 域名或 SSH
                  隧道管理网关。后台不会公开订阅令牌或客户端私钥。
                </p>
              </section>
            </>
          )}
        </fieldset>
      </main>
      {modal && (
        <Dialog
          modal={modal}
          close={() => dialog()}
          error={error}
          busy={busy}
        />
      )}
      {notice && (
        <div className="toast" role="status">
          <Check />
          {notice}
        </div>
      )}
    </div>
  );
}
createRoot(document.getElementById("root")!).render(<App />);
