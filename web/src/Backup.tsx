import { useState } from "react";
import { Archive, Download, Upload } from "lucide-react";
import { request } from "./api";

type Preview = {
  ID: string;
  Created: number;
  Feeds: number;
  Nodes: number;
  Peers: number;
  Candidates: number;
  Subnet: string;
  Host: string;
  Port: number;
  AllowDirect: boolean;
  Mainland: boolean;
};

async function download(op: string, password?: string) {
  const res = await fetch("/api/" + op, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-CN-Link": "1" },
    body: JSON.stringify({ Password: password }),
  });
  if (res.status === 401) {
    window.dispatchEvent(new Event("expired"));
    throw Error("请重新登录");
  }
  if (!res.ok) throw Error((await res.json()).Error || "下载失败");
  const url = URL.createObjectURL(await res.blob());
  const link = document.createElement("a");
  link.href = url;
  link.download =
    "cn-link-" + op + "-" + new Date().toISOString().slice(0, 10) + ".age";
  link.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function Backup() {
  const [password, setPassword] = useState("");
  const [file, setFile] = useState<File>();
  const [preview, setPreview] = useState<Preview>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function run(action: () => Promise<void>) {
    setBusy(true);
    setError("");
    try {
      await action();
    } catch (e) {
      setError(e instanceof Error ? e.message : "备份操作失败");
    } finally {
      setBusy(false);
    }
  }
  async function inspect() {
    if (!file) return;
    const data = new FormData();
    data.append("File", file);
    data.append("Password", password);
    setPreview(await request("restore-preview", data));
  }
  async function restore() {
    if (!preview) return;
    await request("restore", { ID: preview.ID });
    window.dispatchEvent(
      new CustomEvent("expired", {
        detail: "数据已恢复，请用备份里的管理员密码登录。",
      }),
    );
  }
  return (
    <section className="web-access">
      <header>
        <h2>备份与恢复</h2>
        <Archive />
      </header>
      <p>
        包含管理员登录凭据、WireGuard
        密钥、订阅、策略和检测历史。请另设备份密码并妥善保存，遗失后无法解密。
      </p>
      <label className="field">
        备份密码
        <input
          type="password"
          autoComplete="new-password"
          disabled={busy}
          value={password}
          onChange={(e) => {
            setPassword(e.target.value);
            setPreview(undefined);
            setError("");
          }}
        />
      </label>
      <div className="tools">
        <button
          type="button"
          disabled={busy || !password}
          onClick={() => void run(() => download("backup", password))}
        >
          <Download />
          下载加密备份
        </button>
        <button
          type="button"
          disabled={busy}
          onClick={() => void run(() => download("rollback"))}
        >
          下载上次恢复前的副本
        </button>
      </div>
      <label className="field">
        选择要恢复的备份或副本
        <input
          type="file"
          disabled={busy}
          accept=".age"
          onChange={(e) => {
            setFile(e.target.files?.[0]);
            setPreview(undefined);
            setError("");
          }}
        />
      </label>
      {!preview && (
        <button
          type="button"
          disabled={busy || !password || !file}
          onClick={() => void run(inspect)}
        >
          <Upload />
          解密并预览
        </button>
      )}
      {preview && (
        <>
          <p>
            备份时间 ·{" "}
            {new Date(preview.Created * 1000).toLocaleString("zh-CN")}
          </p>
          <p>
            {preview.Feeds} 个订阅 · {preview.Nodes} 个节点 ·{" "}
            {preview.Candidates} 个候选 · {preview.Peers} 个客户端
          </p>
          <p>
            WireGuard · {preview.Host || "未设置地址"}:{preview.Port} ·{" "}
            {preview.Subnet}
          </p>
          <p>
            {preview.Mainland
              ? "仅限中国大陆出口"
              : preview.AllowDirect
                ? "允许紧急 VPS 直连"
                : "禁止 VPS 直连"}
          </p>
          <p>
            确认后会覆盖当前数据，短暂停止转发并退出所有登录。请用备份里的管理员密码重新登录。宿主机端口映射和证书不会改变。
          </p>
          <p>
            系统会用此次备份密码保存恢复前的副本，替换上一次的副本。需要回退时，下载副本后在这里恢复。
          </p>
          <div className="tools">
            <button
              type="button"
              className="primary"
              disabled={busy}
              onClick={() => void run(restore)}
            >
              确认覆盖并恢复
            </button>
            <button
              type="button"
              disabled={busy}
              onClick={() => setPreview(undefined)}
            >
              取消
            </button>
          </div>
        </>
      )}
      {busy && <p role="status">正在处理，请稍候…</p>}
      {error && (
        <p className="bad" role="alert">
          {error}
        </p>
      )}
    </section>
  );
}
