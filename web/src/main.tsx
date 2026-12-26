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
  ShieldAlert,
  Trash2,
  X,
} from "lucide-react";
import {
  request,
  pageKeys,
  bytes,
  age,
  recent,
  stamp,
  healthLabel,
  type State,
  type Peer,
  type Feed,
} from "./api";
import { Policy, Details, udpSummary } from "./Policy";
import { WebAccess } from "./WebAccess";
import { Components } from "./Components";
import { Backup } from "./Backup";
import { DiagnosisPanel } from "./DiagnosisPanel";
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
              同名节点保留原有优先级，缺少的节点移出候选。符合已启用筛选的新节点会加入对应组末尾。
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
            label="更新周期（小时，0 表示仅手动）"
            name="Hours"
            type="number"
            value={f?.Hours ?? 6}
          />
          {f && (
            <p>
              更换地址会立即拉取节点。地址不变时只保存设置，需刷新节点请在订阅列表点击“更新”。
            </p>
          )}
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
    [offline, setOffline] = useState(false),
    [restored, setRestored] = useState("");
  const lock = useRef(false),
    seq = useRef(0),
    selectSeq = useRef(0);
  const [choosing, setChoosing] = useState("");
  function dialog(m?: Modal) {
    setError("");
    setModal(m);
  }
  const requestedPage = useRef(page);
  const inFlight = useRef<Promise<void> | null>(null);
  const refreshAgain = useRef(false);
  const stateRequest = useRef<AbortController | null>(null);
  const nodesPage = useRef<State | null>(null);
  const fastPoll = useRef(false);
  function reload(): Promise<void> {
    // Drop the old read. Everyone waiting gets the fresh one that follows.
    if (inFlight.current) {
      refreshAgain.current = true;
      stateRequest.current?.abort();
      return inFlight.current;
    }
    async function load() {
      do {
        refreshAgain.current = false;
        const key = pageKeys[requestedPage.current];
        const i = seq.current;
        const abort = new AbortController();
        stateRequest.current = abort;
        const timeout = window.setTimeout(() => abort.abort(), 30000);
        try {
          const next: State = await request(
            "state?page=" + key,
            undefined,
            abort.signal,
          );
          if (
            i !== seq.current ||
            next.Page !== pageKeys[requestedPage.current]
          )
            continue;
          if (next.Page === "nodes") nodesPage.current = next;
          fastPoll.current =
            next.Page === "settings" &&
            (next.WebAccess.Busy || next.WebAccess.Changing);
          setState(next);
          setOffline(false);
          setRestored("");
        } catch {
          if (i === seq.current && !refreshAgain.current) setOffline(true);
        } finally {
          clearTimeout(timeout);
        }
      } while (refreshAgain.current);
      inFlight.current = null;
    }
    inFlight.current = load();
    return inFlight.current;
  }
  useEffect(() => {
    const expire = (e: Event) => {
      const message = (e as CustomEvent<string>).detail;
      if (message) setRestored(message);
      seq.current++;
      refreshAgain.current = false;
      stateRequest.current?.abort();
      nodesPage.current = null;
      selectSeq.current++;
      setChoosing("");
      setNotice("");
      setState(null);
      requestedPage.current = sessionStorage.getItem("appUpgrade") ? 3 : 0;
      setPage(requestedPage.current);
      dialog();
      setOffline(false);
    };
    window.addEventListener("expired", expire);
    return () => window.removeEventListener("expired", expire);
  }, []);
  useEffect(() => {
    if (state === null) return;
    let live = true;
    let timer: number;
    async function poll(first = false) {
      if (
        first ||
        (!lock.current &&
          !inFlight.current &&
          document.visibilityState === "visible")
      )
        await reload();
      if (live) timer = window.setTimeout(poll, fastPoll.current ? 1500 : 5000);
    }
    void poll(true);
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [page, state === null]);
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
  async function selectExit(id: string) {
    const i = ++selectSeq.current;
    setChoosing(id);
    setError("");
    setNotice("正在确认所选出口，可继续改选其他节点");
    try {
      await request("select", { ID: id });
      if (i !== selectSeq.current) return;
      await reload();
      if (i === selectSeq.current) setNotice("请查看实际使用的出口和限制原因");
    } catch (e) {
      if (i !== selectSeq.current) return;
      setNotice("");
      setError(e instanceof Error ? e.message : "切换失败");
      await reload();
    } finally {
      if (i === selectSeq.current) setChoosing("");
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
                {restored ||
                  (sessionStorage.getItem("appUpgrade")
                    ? "网关已重启，请用原密码登录查看升级结果。"
                    : "使用 CN-Link 管理员密码")}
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
  const nodes =
    s.Page === "overview"
      ? s.Feeds.flatMap((f) => f.Nodes.map((n) => ({ ...n, source: f.Name })))
      : [];
  const nodesByID = new Map(nodes.map((n) => [n.ID, n]));
  const active = nodesByID.get(s.Active);
  const candidateIds = new Set(s.Order);
  const noMainland =
    c.Mainland &&
    !nodes.some(
      (n) =>
        candidateIds.has(n.ID) &&
        n.Checks[0].Valid &&
        n.Checks[0].Code === "CN",
    );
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
    requestedPage.current = i;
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
      label: f?.Local ? "替换文件" : f ? "保存" : "导入节点",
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
            EditSchedule: true,
          },
          f ? "订阅设置已保存" : "订阅已导入",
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
          {s.Page !== pageKeys[page] && (
            <p role="status">
              {offline ? "此页暂时无法加载，请重试" : "加载中…"}
            </p>
          )}
          {page === 0 && s.Page === "overview" && (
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
                                healthLabel(active.Health)
                              : direct
                                ? "所有候选节点均不可用"
                                : "等待可用节点，未放行互联网流量。"}
                  </p>
                  <div className="tools">
                    {!!s.Order.length && (
                      <select
                        aria-label="快速切换候选"
                        className="quick-exit"
                        value=""
                        onChange={(e) => {
                          if (e.target.value) void selectExit(e.target.value);
                        }}
                      >
                        <option value="">
                          {choosing ? "正在确认，可改选" : "快速切换候选"}
                        </option>
                        {s.Order.map((id, index) => {
                          const n = nodesByID.get(id);
                          return (
                            n && (
                              <option key={id} value={id}>
                                {index + 1}. {n.Name} · {n.source}
                                {n.Provider ? " · " + n.Provider : ""}
                                {id === s.Active ? " · 当前" : ""}
                              </option>
                            )
                          );
                        })}
                      </select>
                    )}
                    <button onClick={() => go(2)}>
                      {s.Order.length ? "管理候选" : "配置节点"}
                      <ChevronRight />
                    </button>
                    <button
                      disabled={blocked || (!active && !direct)}
                      className="glass"
                      onClick={() =>
                        active
                          ? run(
                              "test",
                              { Order: [active.ID], Items: ["tcp"] },
                              "",
                              (msg) => setNotice(msg || "已更新出口信息"),
                            )
                          : run("exit", {}, "", (ip) =>
                              dialog({
                                title: "VPS 出口 IP",
                                content: <h2>{ip}</h2>,
                              }),
                            )
                      }
                    >
                      {direct ? "检测 VPS 出口" : "检测 TCP 出口"}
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
              <section>
                <header>
                  <h2>出口信息</h2>
                  <span className="badge">
                    {c.Mainland ? "仅限中国大陆" : "不限地区"}
                  </span>
                </header>
                {s.LastSwitch?.At > 0 && (
                  <p className="last-switch">
                    上次切换 · {stamp(s.LastSwitch.At)} · {s.LastSwitch.Message}
                  </p>
                )}
                {active && !blocked ? (
                  <>
                    <p>
                      当前实际出口 {active.Name}
                      {active.Provider && " · " + active.Provider}
                      {" · "}
                      {udpSummary(active, s)}
                      {active.Name !== active.Original &&
                        " · 原名 " + active.Original}
                    </p>
                    {choosing && choosing !== active.ID && (
                      <p>正在确认其他节点，当前仍使用上述出口，可继续改选。</p>
                    )}
                    <Details n={active} s={s} />
                  </>
                ) : (
                  <p>
                    {!s.Running
                      ? "代理内核尚未就绪，暂不转发业务流量。"
                      : direct
                        ? "正在临时使用 VPS 直连，目标会看到 VPS IP。"
                        : !s.Order.length
                          ? "请在订阅与节点中加入候选。"
                          : noMainland
                            ? "候选中没有有效的中国大陆 TCP 出口，已阻断互联网流量。可在节点列表检测 TCP 出口。"
                            : s.Probing
                              ? "正在检查候选，等待可用出口。"
                              : "暂无可用出口，业务 TCP 和 UDP 均未放行。请查看下方运行记录。"}
                  </p>
                )}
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
              <DiagnosisPanel go={go} reload={reload} />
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
          {page === 1 && s.Page === "vpn" && (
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
          {nodesPage.current && (
            <Nodes
              active={page === 2 && s.Page === "nodes"}
              s={nodesPage.current}
              run={run}
              reload={reload}
              select={selectExit}
              choosing={choosing}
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
          {page === 3 && s.Page === "settings" && (
            <>
              <div className="section-links" role="group" aria-label="设置导航">
                {Object.entries({
                  monitor: "连通性",
                  targets: "检测网址",
                  restrictions: "出口限制",
                  plans: "定时检测",
                  dns: "业务 DNS",
                  geo: "地址库",
                  access: "后台访问",
                  updates: "组件更新",
                  backup: "备份与恢复",
                  admin: "管理员",
                }).map(([id, title]) => (
                  <button
                    key={id}
                    onClick={() => {
                      const target = document.getElementById(id);
                      if (target instanceof HTMLDetailsElement)
                        target.open = true;
                      target?.scrollIntoView({ block: "start" });
                    }}
                  >
                    {title}
                  </button>
                ))}
              </div>
              <Policy key={JSON.stringify(c)} s={s} run={run} reload={reload} />
              <WebAccess access={s.WebAccess} host={c.Host} reload={reload} />
              <Components />
              <div id="backup">
                <Backup />
              </div>
              <section id="admin">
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
