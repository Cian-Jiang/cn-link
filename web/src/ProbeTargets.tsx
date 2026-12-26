import { useRef, useState } from "react";
import { Activity, ArrowUp, Plus, RotateCcw, Trash2 } from "lucide-react";
import { request, type State } from "./api";

type Row = {
  id: number;
  url: string;
  pending?: boolean;
  message?: string;
  failed?: boolean;
};

export function ProbeTargets({ s }: { s: State }) {
  const serial = useRef(0);
  const row = (url: string): Row => ({ id: serial.current++, url });
  const [rows, setRows] = useState(() => s.Settings.Probes.map(row));
  const [node, setNode] = useState(() =>
    s.Order.includes(s.Active) ? s.Active : s.Order[0] || "",
  );
  const available = s.Feeds.some((f) => f.Nodes.some((n) => n.ID === node));
  const busy = rows.some((r) => r.pending);
  const reset = (urls: string[]) => setRows(urls.map(row));
  function update(id: number, patch: Partial<Row>) {
    setRows((previous) =>
      previous.map((r) => (r.id === id ? { ...r, ...patch } : r)),
    );
  }
  async function test(r: Row) {
    update(r.id, { pending: true, message: "", failed: false });
    try {
      const data = await request("test-target", { ID: node, URL: r.url });
      update(r.id, { pending: false, message: "连通 · " + data.Value });
    } catch (e) {
      update(r.id, {
        pending: false,
        failed: true,
        message: e instanceof Error ? e.message : "检测失败",
      });
    }
  }
  return (
    <div className="probe-targets">
      <header>
        <h3>HTTPS 检测目标</h3>
        <button
          type="button"
          className="plain"
          disabled={busy}
          onClick={() => reset(s.DefaultProbes)}
        >
          <RotateCcw />
          恢复默认
        </button>
      </header>
      <p>
        按顺序经节点访问，任一网址连通即通过。延迟取第一个成功的网址。检测不代表视频能播放。
      </p>
      <label className="field">
        单独测试使用的节点
        <select
          aria-label="测试节点"
          disabled={busy}
          value={available ? node : ""}
          onChange={(e) => {
            setNode(e.target.value);
            reset(rows.map((r) => r.url));
          }}
        >
          <option value="">
            {s.Feeds.length ? "请选择测试节点" : "请先导入节点"}
          </option>
          {s.Feeds.map((f) => (
            <optgroup key={f.ID} label={f.Name}>
              {f.Nodes.map((n) => (
                <option key={n.ID} value={n.ID}>
                  {n.Name}
                  {n.Provider && " · " + n.Provider}
                  {s.Active === n.ID ? " · 当前出口" : ""}
                </option>
              ))}
            </optgroup>
          ))}
        </select>
      </label>
      {rows.map((r, i) => (
        <div className="probe-item" key={r.id}>
          <div className="probe-row">
            <span className="num">{i + 1}</span>
            <input
              name="Probes"
              aria-label={"检测网址 " + (i + 1)}
              type="url"
              required
              value={r.url}
              placeholder="https://…"
              readOnly={r.pending}
              onChange={(e) =>
                update(r.id, { url: e.target.value, message: "" })
              }
            />
            <div className="tools">
              <button
                type="button"
                disabled={!available || !r.url.trim() || r.pending}
                onClick={() => test(r)}
                aria-label={"测试网址 " + (i + 1)}
              >
                <Activity />
                {r.pending ? "检测中…" : "测试"}
              </button>
              <button
                type="button"
                title="上移"
                aria-label={"上移网址 " + (i + 1)}
                disabled={i === 0}
                onClick={() => {
                  const copy = rows.slice();
                  copy.splice(i, 1);
                  copy.splice(i - 1, 0, r);
                  setRows(copy);
                }}
              >
                <ArrowUp />
              </button>
              <button
                type="button"
                title="删除网址"
                aria-label={"删除网址 " + (i + 1)}
                disabled={rows.length === 1 || r.pending}
                onClick={() => setRows(rows.filter((x) => x.id !== r.id))}
              >
                <Trash2 />
              </button>
            </div>
          </div>
          {r.message && (
            <p role="status" className={r.failed ? "bad" : "measure-message"}>
              {r.message}
            </p>
          )}
        </div>
      ))}
      <button type="button" onClick={() => setRows([...rows, row("")])}>
        <Plus />
        添加网址
      </button>
      <p>
        单独测试只访问这一行，不改变出口。网址和顺序在点击“保存策略”后生效。
      </p>
    </div>
  );
}
