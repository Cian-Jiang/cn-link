import { useEffect, useRef, useState } from "react";
import {
  Activity,
  BookmarkPlus,
  PenLine,
  Check,
  Pause,
  Play,
  Trash2,
  ArrowDownUp,
  Minus,
  Plus,
  Search,
  CircleMinus,
  Square,
  X,
} from "lucide-react";
import {
  request,
  stamp,
  type NodeInfo,
  type NodeFilter,
  type State,
} from "./api";

export type ListedNode = NodeInfo & { source: string; feed: string };
export type Run = (
  op: string,
  data: object,
  msg?: string,
  done?: () => void,
) => Promise<void>;

// A missing measurement is never a zero-millisecond result. Stable sorting
// preserves the input order for ties and for nodes without a useful delay.
export function byDelay(a: NodeInfo, b: NodeInfo, descending = false) {
  const x = a.Health.Delay,
    y = b.Health.Delay;
  if (!x || !y) return Number(!x) - Number(!y);
  return descending ? y - x : x - y;
}

export function Delay({ node: n }: { node: NodeInfo }) {
  const h = n.Health;
  return (
    <span
      className={"badge " + (h.Delay ? "good" : h.Checked ? "warn" : "")}
      title={"检测时间 " + stamp(h.Checked)}
    >
      {h.Delay ? h.Delay + " ms" : h.Checked ? "未通过" : "未检测"}
      {h.State === "recovering" ? " · 恢复中" : ""}
    </span>
  );
}

// Keep these separators in sync with the saved filter matcher in filters.go.
function keywordGroups(raw: string) {
  return raw
    .toLowerCase()
    .split(/[、,，;；]+/)
    .map((group) => group.trim().split(/\s+/).filter(Boolean))
    .filter((group) => group.length > 0);
}

const defaults = {
  query: "",
  exclude: "",
  feed: "",
  membership: "",
  result: "",
  max: "",
};
function describeRule(rule: NodeFilter, s: State) {
  const result: Record<string, string> = {
    ok: "检测通过",
    failed: "未通过",
    untested: "未检测",
  };
  return [
    rule.Query ? "包含 “" + rule.Query + "”" : "",
    rule.Exclude ? "排除 “" + rule.Exclude + "”" : "",
    rule.Feed ? s.Feeds.find((f) => f.ID === rule.Feed)?.Name : "所有订阅",
    rule.Membership === "in"
      ? "已加入候选"
      : rule.Membership === "out"
        ? "未加入候选"
        : "",
    result[rule.Result],
    rule.Max ? "≤ " + rule.Max + " ms" : "",
  ]
    .filter(Boolean)
    .join(" · ");
}

type Props = {
  s: State;
  nodes: ListedNode[];
  run: Run;
  reload: () => Promise<void>;
};

export function NodeList({ s, nodes, run, reload }: Props) {
  const [filters, setFilters] = useState(defaults);
  const [name, setName] = useState("");
  const [editing, setEditing] = useState<{
    id: string;
    previous: typeof defaults;
    name: string;
  }>();
  const nameInput = useRef<HTMLInputElement>(null);
  const [sort, setSort] = useState("");
  const [selected, setSelected] = useState(new Set<string>());
  const [progress, setProgress] = useState<{
    total: number;
    done: number;
  } | null>(null);
  const [message, setMessage] = useState("");
  const stop = useRef(false);
  useEffect(
    () => () => {
      stop.current = true;
    },
    [],
  );
  const candidates = new Map(s.Order.map((id, i) => [id, i + 1]));
  const include = keywordGroups(filters.query);
  const exclude = keywordGroups(filters.exclude).flat();
  const list = nodes.filter((n) => {
    if (filters.feed && filters.feed !== n.feed) return false;
    if (
      filters.membership &&
      candidates.has(n.ID) !== (filters.membership === "in")
    )
      return false;
    const h = n.Health;
    const result = h.Delay ? "ok" : h.Checked ? "failed" : "untested";
    if (filters.result && filters.result !== result) return false;
    if (filters.max && (!h.Delay || h.Delay > Number(filters.max)))
      return false;
    const text = [n.Name, n.source, n.Type].join(" ").toLowerCase();
    if (exclude.some((term) => text.includes(term))) return false;
    return (
      !include.length ||
      include.some((group) => group.every((term) => text.includes(term)))
    );
  });
  if (sort) list.sort((a, b) => byDelay(a, b, sort === "desc"));
  const picked = list.filter((n) => selected.has(n.ID));
  const add = picked.filter((n) => !candidates.has(n.ID)).map((n) => n.ID);
  const remove = picked.filter((n) => candidates.has(n.ID)).map((n) => n.ID);
  const allChecked = list.length > 0 && picked.length === list.length;
  const clear = () => setSelected(new Set());
  function filter(key: keyof typeof defaults, value: string) {
    setFilters({ ...filters, [key]: value });
    clear();
  }
  function toggle(id: string) {
    const next = new Set(selected);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    setSelected(next);
  }
  function change(ids: string[], adding: boolean, bulk = false) {
    if (!ids.length) return;
    return run(
      adding ? "add-candidates" : "remove-candidates",
      { Order: ids },
      (adding ? "已加入 " : "已移除 ") + ids.length + " 个候选",
      bulk ? clear : undefined,
    );
  }
  async function measure(ids: string[]) {
    if (!ids.length || progress) return;
    stop.current = false;
    setMessage("");
    let done = 0;
    setProgress({ done, total: ids.length });
    try {
      // Snapshot the scope once. Live results may move or hide rows as we work.
      while (done < ids.length && !stop.current) {
        const batch = ids.slice(done, done + 8);
        await request("test", { Order: batch });
        done += batch.length;
        setProgress({ done, total: ids.length });
      }
      setMessage(
        done === ids.length
          ? "已检测 " + done + " 个节点"
          : "已停止，完成 " + done + " / " + ids.length,
      );
    } catch (e) {
      setMessage(
        "已完成 " +
          done +
          " / " +
          ids.length +
          "，" +
          (e instanceof Error ? e.message : "检测中断"),
      );
    } finally {
      setProgress(null);
      await reload();
    }
  }
  const filtered = Boolean(
    include.length ||
    exclude.length ||
    filters.feed ||
    filters.membership ||
    filters.result ||
    filters.max,
  );
  const viewOnly = filters.membership === "in";
  const editedRule = s.Filters.find((rule) => rule.ID === editing?.id);
  const saveFilter = () =>
    run(
      "save-filter",
      {
        Filter: {
          ID: editing?.id,
          Name: name,
          Query: filters.query,
          Exclude: filters.exclude,
          Feed: filters.feed,
          Membership: filters.membership,
          Result: filters.result,
          Max: Number(filters.max),
        },
      },
      editing
        ? "筛选已更新，已有候选不变"
        : viewOnly
          ? "已保存筛选条件"
          : "已保存，后续匹配的新节点将自动追加",
      () => {
        setEditing(undefined);
        setName("");
      },
    );
  function applyFilter(r: NodeFilter) {
    setFilters({
      query: r.Query,
      exclude: r.Exclude,
      feed: r.Feed,
      membership: r.Membership,
      result: r.Result,
      max: r.Max ? String(r.Max) : "",
    });
    clear();
  }
  function startEdit(r: NodeFilter) {
    setEditing({ id: r.ID, previous: filters, name });
    applyFilter(r);
    setName(r.Name);
    nameInput.current?.focus();
    nameInput.current?.scrollIntoView({ block: "center" });
  }
  function cancelEdit() {
    if (!editing) return;
    setFilters(editing.previous);
    setName(editing.name);
    setEditing(undefined);
    clear();
  }
  const pending = s.Feeds.reduce((count, f) => count + f.Pending, 0);
  const targets = picked.length ? picked : list;
  return (
    <section className="node-panel">
      <header>
        <h2>
          全部节点{" "}
          <small>
            {list.length} / {nodes.length}
          </small>
        </h2>
        {progress ? (
          <button
            type="button"
            onClick={() => {
              stop.current = true;
            }}
            title="当前一批完成后停止"
          >
            <Square />
            停止检测 {progress.done}/{progress.total}
          </button>
        ) : (
          <button
            disabled={!targets.length}
            onClick={() => measure(targets.map((n) => n.ID))}
          >
            <Activity />
            {picked.length ? "检测已选" : "检测当前列表"} ({targets.length})
          </button>
        )}
      </header>
      <div className="rule-name">
        <label className="keyword-field">
          {editing ? "编辑筛选 · 名称（选填）" : "筛选名称（选填）"}
          <input
            ref={nameInput}
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="例如 华东低延迟、家庭影音"
          />
        </label>
        {editing && <button onClick={cancelEdit}>取消编辑</button>}
      </div>
      <div className="keyword-fields">
        <label className="keyword-field">
          包含任一组
          <span className="search">
            <Search />
            <input
              aria-label="搜索节点"
              type="search"
              placeholder="例如 上海、广州、深圳"
              value={filters.query}
              onChange={(e) => filter("query", e.target.value)}
            />
          </span>
        </label>
        <label className="keyword-field">
          排除任一词
          <span className="search">
            <CircleMinus />
            <input
              aria-label="排除关键词"
              type="search"
              placeholder="例如 测试、维护、过期"
              value={filters.exclude}
              onChange={(e) => filter("exclude", e.target.value)}
            />
          </span>
        </label>
      </div>
      <p className="keyword-help">
        用顿号或逗号分组，命中任一组即可。包含组内用空格表示同时满足。排除词优先。
      </p>
      <div className="node-filter">
        <select
          aria-label="订阅来源"
          value={filters.feed}
          onChange={(e) => filter("feed", e.target.value)}
        >
          <option value="">所有订阅</option>
          {s.Feeds.map((f) => (
            <option key={f.ID} value={f.ID}>
              {f.Name}
            </option>
          ))}
        </select>
        <select
          aria-label="候选状态"
          value={filters.membership}
          onChange={(e) => filter("membership", e.target.value)}
        >
          <option value="">全部状态</option>
          <option value="in">已加入候选</option>
          <option value="out">未加入候选</option>
        </select>
        <select
          aria-label="检测结果"
          value={filters.result}
          onChange={(e) => filter("result", e.target.value)}
        >
          <option value="">全部检测结果</option>
          <option value="ok">检测通过</option>
          <option value="failed">未通过</option>
          <option value="untested">未检测</option>
        </select>
        <label className="delay-limit">
          <input
            type="number"
            inputMode="numeric"
            step={1}
            min="1"
            placeholder="延迟上限"
            aria-label="延迟上限"
            value={filters.max}
            onChange={(e) => filter("max", e.target.value)}
          />
          ms
        </label>
        <label className="delay-sort">
          <ArrowDownUp />
          <select
            aria-label="列表排序"
            value={sort}
            onChange={(e) => setSort(e.target.value)}
          >
            <option value="">订阅原序</option>
            <option value="asc">延迟从低到高</option>
            <option value="desc">延迟从高到低</option>
          </select>
        </label>
        <button
          type="button"
          className="plain reset-node-filter"
          disabled={!Object.values(filters).some(Boolean) && !sort}
          onClick={() => {
            setFilters(defaults);
            setSort("");
            clear();
          }}
        >
          重置筛选
        </button>
      </div>
      <div className="save-filter">
        <button onClick={saveFilter}>
          {editing ? <Check /> : <BookmarkPlus />}
          {editing ? "保存修改" : viewOnly ? "保存筛选" : "保存筛选并自动加入"}
        </button>
        <p>
          {viewOnly
            ? "新节点尚未加入候选，此条件仅供查看。"
            : editedRule?.Paused
              ? "保存后仍为暂停状态，启用后才会自动加入新节点。"
              : filtered
                ? "更新时只将匹配的新节点追加到队尾，现有优先级不变。"
                : "当前没有筛选限制，保存后将自动追加所有订阅的新增节点。"}
        </p>
      </div>
      {s.Filters.length > 0 && (
        <div className="filter-rules">
          <h3>
            已保存的筛选 <small>{s.Filters.length}</small>
          </h3>
          {s.Filters.map((r) => (
            <div key={r.ID} className="saved-rule">
              <div className="grow">
                <b>{r.Name || describeRule(r, s)}</b>
                {r.Name && <p>{describeRule(r, s)}</p>}
                <p>
                  {r.Membership === "in"
                    ? "仅供查看"
                    : r.Paused
                      ? "已暂停"
                      : "自动加入新节点"}
                </p>
              </div>
              <div className="tools">
                <button disabled={!!editing} onClick={() => applyFilter(r)}>
                  应用筛选
                </button>
                <button disabled={!!editing} onClick={() => startEdit(r)}>
                  <PenLine />
                  编辑
                </button>
                {r.Membership !== "in" && (
                  <button
                    onClick={() =>
                      run(
                        r.Paused ? "resume-filter" : "pause-filter",
                        { ID: r.ID },
                        r.Paused ? "已启用自动加入" : "已暂停，已有候选不变",
                      )
                    }
                  >
                    {r.Paused ? <Play /> : <Pause />}
                    {r.Paused ? "启用" : "暂停"}
                  </button>
                )}
                <button
                  title="删除筛选，不移除已有候选"
                  aria-label="删除筛选"
                  disabled={editing?.id === r.ID}
                  onClick={() =>
                    run(
                      "delete-filter",
                      { ID: r.ID },
                      "已删除筛选，已有候选不变",
                    )
                  }
                >
                  <Trash2 />
                </button>
              </div>
            </div>
          ))}
        </div>
      )}
      {pending > 0 && (
        <p role="status">
          有 {pending} 个新增节点正在等待测速结果，符合条件后将追加到候选。
        </p>
      )}
      <p className="node-note">延迟由网关测得，列表排序不改变出口优先级。</p>
      {progress && (
        <progress
          aria-label="检测进度"
          max={progress.total}
          value={progress.done}
        />
      )}
      {message && (
        <p role="status" className="measure-message">
          {message}
        </p>
      )}
      <div className="bulk-bar">
        <label className="pick-all">
          <input
            type="checkbox"
            checked={allChecked}
            disabled={!list.length}
            ref={(el) => {
              if (el) el.indeterminate = !!picked.length && !allChecked;
            }}
            onChange={() =>
              allChecked ? clear() : setSelected(new Set(list.map((n) => n.ID)))
            }
          />
          全选当前 {list.length} 项
        </label>
        <span aria-live="polite" className="selection-count">
          已选 {picked.length}
        </span>
        {picked.length > 0 && (
          <button className="plain" onClick={clear} title="清空勾选">
            <X />
            取消选择
          </button>
        )}
        <div className="tools">
          <button
            className="primary"
            disabled={!add.length}
            onClick={() => change(add, true, true)}
          >
            <Plus />
            批量加入 ({add.length})
          </button>
          <button
            disabled={!remove.length}
            onClick={() => change(remove, false, true)}
          >
            <Minus />
            批量移除 ({remove.length})
          </button>
        </div>
      </div>
      {remove.length > 0 && remove.length === s.Order.length && (
        <p className="bad">
          移除这些节点后将没有候选，VPN 互联网流量会被阻断。
        </p>
      )}
      {!list.length && (
        <div className="empty">
          <b>{nodes.length ? "没有匹配的节点" : "暂无节点"}</b>
          <p>
            {nodes.length
              ? "请调整筛选条件，或重置筛选。"
              : "请先添加订阅或上传文件。"}
          </p>
        </div>
      )}
      {list.map((n) => {
        const rank = candidates.get(n.ID);
        return (
          <div
            className={"row node-item" + (selected.has(n.ID) ? " marked" : "")}
            key={n.ID}
          >
            <label className="node-detail">
              <input
                type="checkbox"
                aria-label={"选择 " + n.Name}
                checked={selected.has(n.ID)}
                onChange={() => toggle(n.ID)}
              />
              <span className="grow">
                <b>{n.Name}</b>
                {rank && (
                  <span className="badge rank">
                    {s.Active === n.ID ? "使用中 · " : ""}候选 #{rank}
                  </span>
                )}
                <span className="node-meta">
                  {n.source} · {n.Type.toUpperCase()} · UDP{" "}
                  {n.UDP === true
                    ? "已声明支持"
                    : n.UDP === false
                      ? "关闭"
                      : "未声明"}{" "}
                  · {stamp(n.Health.Checked)}
                </span>
              </span>
            </label>
            <Delay node={n} />
            <div className="tools">
              <button disabled={!!progress} onClick={() => measure([n.ID])}>
                检测
              </button>
              <button onClick={() => change([n.ID], !rank)}>
                {rank ? "移出候选" : "加入候选"}
              </button>
            </div>
          </div>
        );
      })}
    </section>
  );
}
