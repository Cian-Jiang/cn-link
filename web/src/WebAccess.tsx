import { useEffect, useRef, useState } from "react";
import { Globe, ArrowUpRight, RefreshCw, Settings2 } from "lucide-react";
import { request, type WebSettings } from "./api";

function address(ip: string, port: number) {
  return ip ? `https://${ip}:${port}` : `http://127.0.0.1:${port}`;
}

function certDate(ts: number) {
  return new Date(ts * 1000).toLocaleDateString("zh-CN", {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
  });
}

export function WebAccess({
  access: a,
  host,
  reload,
}: {
  access: WebSettings;
  host: string;
  reload: () => Promise<void>;
}) {
  const [publicMode, setPublicMode] = useState(!!a.IP);
  const [ip, setIP] = useState(a.IP || (/^[\d.]+$/.test(host) ? host : ""));
  const [port, setPort] = useState(String(a.Port));
  const [phase, setPhase] = useState<"edit" | "preview" | "apply">("edit");
  const [renewMode, setRenewMode] = useState(false);
  const [error, setError] = useState("");
  const [sending, setSending] = useState(false);
  const reloadRef = useRef(reload);
  useEffect(() => {
    reloadRef.current = reload;
  }, [reload]);
  useEffect(() => {
    setPublicMode(!!a.IP);
    setIP(a.IP || (/^[\d.]+$/.test(host) ? host : ""));
    setPort(String(a.Port));
    setPhase("edit");
    setRenewMode(false);
  }, [a.IP, a.Port, a.CertFingerprint]);
  useEffect(() => {
    if (phase === "apply" && !a.Busy && !a.Changing && !a.Plan) {
      setPhase("edit");
      setRenewMode(false);
    }
  }, [phase, a.Busy, a.Changing, a.Plan]);
  const target = publicMode ? ip.trim() : "";
  const changed = target !== a.IP || Number(port) !== a.Port;
  const plan = renewMode
    ? a.Plan?.Renew && a.Plan.IP === a.IP && a.Plan.Port === a.Port
      ? a.Plan
      : null
    : a.Plan && !a.Plan.Renew && a.Plan.IP === target && a.Plan.Port === Number(port)
      ? a.Plan
      : null;
  const preparing = phase === "preview" && !plan && (!a.Failed || a.Busy || sending);
  const needPoll =
    a.Busy || a.Changing || phase === "apply" || (phase === "preview" && !plan && !a.Failed);
  useEffect(() => {
    if (!needPoll) return;
    const timer = setInterval(() => {
      if (document.visibilityState === "visible") void reloadRef.current();
    }, 1500);
    return () => clearInterval(timer);
  }, [needPoll]);
  const waiting = phase === "apply" && (!a.Failed || a.Busy);
  const locked = !a.Available || a.Busy || sending;
  const daysLeft = a.CertExpires
    ? Math.ceil((a.CertExpires - Date.now() / 1000) / 86400)
    : 0;
  async function submit(apply: boolean, renew = false) {
    setError("");
    setSending(true);
    try {
      await request(apply ? "web-apply" : "web-prepare", {
        ID: renew ? "renew" : "",
        Settings: {
          Host: renew ? a.IP : target,
          Port: renew ? a.Port : Number(port),
        },
      });
      setRenewMode(renew);
      setPhase(apply ? "apply" : "preview");
      await reload();
    } catch (e) {
      if (!apply) setRenewMode(false);
      setError(e instanceof Error ? e.message : "无法保存设置");
    } finally {
      setSending(false);
    }
  }
  async function toggleAutoRenew(enabled: boolean) {
    setError("");
    setSending(true);
    try {
      await request("web-autorenew", { ID: enabled ? "on" : "off" });
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : "无法更改自动续签设置");
    } finally {
      setSending(false);
    }
  }
  return (
    <section className="web-access">
      <header>
        <h2>后台访问</h2>
        <Globe />
      </header>
      <p>当前入口 · {address(a.IP, a.Port)}</p>
      {a.IP && a.CertExpires > 0 && (
        <>
          <p className={daysLeft <= 30 ? "bad" : ""}>
            当前证书有效期至 {certDate(a.CertExpires)}（
            {daysLeft > 0 ? `剩余约 ${daysLeft} 天` : "已过期"}）
          </p>
          <div className="tools">
            <button
              type="button"
              disabled={locked || waiting}
              onClick={() => void submit(false, true)}
            >
              <RefreshCw />
              续签证书
            </button>
          </div>
          <label className="choice">
            <input
              type="checkbox"
              checked={a.AutoRenew}
              disabled={locked}
              onChange={(e) => void toggleAutoRenew(e.target.checked)}
            />
            <span>
              到期前 30 天自动续签证书
              <p>
                开启后助手将在证书剩余不足 30
                天时自动换新证书并重启后台。换证后 SHA-256
                指纹会变化，下次访问需重新核对信任。
              </p>
            </span>
          </label>
        </>
      )}
      {!a.Available && <p>请先启用新版宿主机助手，才能修改访问方式、端口和续签证书。</p>}
      {a.Message && (
        <p role="status" className={a.Failed ? "bad" : ""}>
          {a.Message}
        </p>
      )}
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void submit(false, false);
        }}
        onChange={() => {
          setPhase("edit");
          setRenewMode(false);
          setError("");
        }}
      >
        <label className="choice">
          <input
            type="checkbox"
            checked={publicMode}
            disabled={locked}
            onChange={(e) => setPublicMode(e.target.checked)}
          />
          <span>
            允许公网访问
            <p>
              开启后仅接受公网 IPv4 自签名 HTTPS。关闭后仅监听本机（适用于 SSH
              转发或 1Panel / OpenResty / Nginx / Caddy 等反向代理）。
            </p>
          </span>
        </label>
        {publicMode && (
          <label className="field">
            后台公网 IPv4
            <input
              required
              pattern="[0-9.]*[0-9]"
              disabled={locked}
              value={ip}
              placeholder="例如 203.0.113.10"
              onChange={(e) => setIP(e.target.value)}
            />
          </label>
        )}
        <label className="field">
          管理端口（TCP）
          <input
            required
            disabled={locked}
            type="number"
            step={1}
            min={1}
            max={65535}
            value={port}
            onChange={(e) => setPort(e.target.value)}
          />
        </label>
        {error && (
          <p className="bad" role="alert">
            {error}
          </p>
        )}
        {preparing && <p role="status">正在向宿主机助手请求预览…</p>}
        {phase !== "edit" && plan && (
          <div className="web-plan">
            <b>
              {waiting
                ? "请在新入口重新登录"
                : plan.Renew
                  ? "即将更换为新证书"
                  : "即将切换到"}
            </b>
            {plan.IP ? (
              <>
                <p>
                  {waiting ? (
                    <a
                      href={address(plan.IP, plan.Port)}
                      target="_blank"
                      rel="noreferrer"
                    >
                      {address(plan.IP, plan.Port)} <ArrowUpRight />
                    </a>
                  ) : (
                    address(plan.IP, plan.Port)
                  )}
                </p>
                <p>{plan.Renew ? "新证书 SHA-256 指纹" : "证书 SHA-256 指纹"}</p>
                <code>{plan.Fingerprint}</code>
                <p>
                  {plan.Renew
                    ? "新证书启用后，请核对上方新指纹并在 3 分钟内重新登录，否则自动恢复旧证书。"
                    : `请先在云安全组放行 ${plan.Port}/TCP。新入口就绪后，请核对指纹并在 3 分钟内用原密码登录，否则自动恢复原入口。`}
                </p>
              </>
            ) : (
              <>
                <p>{address("", plan.Port)}</p>
                <p>
                  在自己的电脑执行以下命令，替换用户名和 VPS 地址，再打开
                  http://127.0.0.1:18080。
                </p>
                <code>
                  ssh -N -L 18080:127.0.0.1:{plan.Port} user@
                  {a.IP || host || "你的VPS地址"}
                </code>
                {a.IP && (
                  <p>
                    公网入口将关闭。请检查旧端口的云安全组和主机防火墙规则。
                  </p>
                )}
              </>
            )}
            <p>重建容器会短暂中断 VPN 和后台连接。WireGuard 端口保持不变。</p>
          </div>
        )}
        {phase === "preview" && plan ? (
          <div className="tools">
            <button
              className="primary"
              disabled={locked}
              type="button"
              onClick={() => void submit(true, !!plan.Renew)}
            >
              {plan.Renew ? "确认续签" : "确认切换"}
            </button>
            <button
              type="button"
              disabled={locked}
              onClick={() => {
                setPhase("edit");
                setRenewMode(false);
              }}
            >
              取消
            </button>
          </div>
        ) : (
          !waiting && (
            <button
              className="primary"
              disabled={locked || !changed}
              type="submit"
            >
              <Settings2 />
              {preparing && !renewMode ? "正在准备…" : "预览新入口"}
            </button>
          )
        )}
      </form>
    </section>
  );
}
