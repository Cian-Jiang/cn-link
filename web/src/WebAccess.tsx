import { useState } from "react";
import { Globe, ArrowUpRight, Settings2 } from "lucide-react";
import { request, type WebSettings } from "./api";

function address(ip: string, port: number) {
  return ip ? `https://${ip}:${port}` : `http://127.0.0.1:${port}`;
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
  const [error, setError] = useState("");
  const [sending, setSending] = useState(false);
  const target = publicMode ? ip.trim() : "";
  const changed = target !== a.IP || Number(port) !== a.Port;
  const plan =
    a.Plan?.IP === target && a.Plan.Port === Number(port) ? a.Plan : null;
  const waiting = phase === "apply" && (!a.Failed || a.Busy);
  const locked = !a.Available || a.Busy || sending;
  async function submit(apply: boolean) {
    setError("");
    setSending(true);
    try {
      await request(apply ? "web-apply" : "web-prepare", {
        Settings: { Host: target, Port: Number(port) },
      });
      setPhase(apply ? "apply" : "preview");
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : "无法保存设置");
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
      {!a.Available && <p>请先启用新版宿主机助手，才能修改访问方式和端口。</p>}
      {a.Message && (
        <p role="status" className={a.Failed ? "bad" : ""}>
          {a.Message}
        </p>
      )}
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void submit(false);
        }}
        onChange={() => {
          setPhase("edit");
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
              开启后仅接受 HTTPS。关闭后只能从 VPS 本机或通过 SSH 转发访问。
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
        {phase !== "edit" && plan && (
          <div className="web-plan">
            <b>{waiting ? "请在新入口重新登录" : "即将切换到"}</b>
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
                <p>证书 SHA-256 指纹</p>
                <code>{plan.Fingerprint}</code>
                <p>
                  请先在云安全组放行 {plan.Port}
                  /TCP。新入口就绪后，请核对指纹并在 3
                  分钟内用原密码登录，否则自动恢复原入口。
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
              onClick={() => void submit(true)}
            >
              确认切换
            </button>
            <button
              type="button"
              disabled={locked}
              onClick={() => setPhase("edit")}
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
              {phase === "preview" && a.Busy ? "正在准备…" : "预览新入口"}
            </button>
          )
        )}
      </form>
    </section>
  );
}
