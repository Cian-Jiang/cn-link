import { Details, attribution, checks, items } from "./Policy";
import { useRef, useState } from "react";
import { arrayMove } from "@dnd-kit/sortable";
import {
  Activity,
  BookmarkPlus,
  ChevronDown,
  ChevronUp,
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
  stamp,
  healthKind,
  currentDelay,
  healthLabel,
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
  const x = currentDelay(a.Health),
    y = currentDelay(b.Health);
  if (!x || !y) return Number(!x) - Number(!y);
  return descending ? y - x : x - y;
}

export function Delay({ node: n }: { node: NodeInfo }) {
  const h = n.Health;
  const kind = healthKind(h);
  if (kind === "unknown") {
    return (
      <span className="delay-unknown" title={healthLabel(h)}>
        <span className="badge warn">未知</span>
        <small>
          {h.Error || "无法确认连通性"} · {stamp(h.Checked)}
        </small>
        {!!h.LastChecked && (
          <small>
            上次 {h.LastDelay > 0 ? h.LastDelay + " ms" : "未通过"} ·{" "}
            {stamp(h.LastChecked)}
          </small>
        )}
      </span>
    );
  }
  return (
    <span
      className={
        "badge " + (kind === "ok" ? "good" : kind === "failed" ? "warn" : "")
      }
      title={"检测时间 " + stamp(h.Checked)}
    >
      {kind === "ok"
        ? h.Delay + " ms"
        : kind === "failed"
          ? "未通过"
          : "未检测"}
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
  provider: "",
  protocol: "",
  region: "",
  udp: "",
  status: "",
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
    rule.Provider ? "提供方 " + rule.Provider : "",
    rule.Membership === "in"
      ? "已加入候选"
      : rule.Membership === "out"
        ? "未加入候选"
        : "",
    rule.Protocol,
    rule.Region,
    rule.UDP &&
      "UDP " + { yes: "已确认", no: "不支持", unknown: "未知" }[rule.UDP],
    rule.Status &&
      "TCP " +
        { valid: "有效", expired: "过期", failed: "未确认", untested: "未测" }[
          rule.Status
        ],
    result[rule.Result],
    rule.Max ? "≤ " + rule.Max + " ms" : "",
  ]
    .filter(Boolean)
    .join(" · ");
}

export type FilterGroup = {
  id: string;
  rank: number;
  label: string;
  rule: NodeFilter;
};

export function activeFilterGroups(s: State): FilterGroup[] {
  let rank = 0;
  return s.Filters.filter((r) => !r.Paused && r.Membership !== "in").map(
    (rule) => {
      const raw = rule.Name || describeRule(rule, s) || "全部节点";
      const label = raw.length > 20 ? raw.slice(0, 20) + "…" : raw;
      return { id: rule.ID, rank: ++rank, label, rule };
    },
  );
}

function ruleMatchesSource(r: NodeFilter, n: ListedNode): boolean {
  if (r.Paused || r.Membership === "in") return false;
  if (r.Feed && r.Feed !== n.feed) return false;
  if (r.Protocol && r.Protocol !== n.Type) return false;
  if (r.Provider && r.Provider !== n.Provider) return false;
  const text = [n.Name, n.Original].join(" ").toLowerCase();
  const exclude = keywordGroups(r.Exclude).flat();
  if (exclude.some((term) => text.includes(term))) return false;
  const include = keywordGroups(r.Query);
  return (
    !include.length ||
    include.some((group) => group.every((term) => text.includes(term)))
  );
}

function evaluateRule(
  r: NodeFilter,
  n: ListedNode,
): { match: boolean; wait: boolean } {
  let wait = false;
  const h = n.Health;
  const needsDelay = r.Max > 0 || r.Result === "ok" || r.Result === "failed";
  if (r.Result === "untested" && h.Checked !== 0)
    return { match: false, wait: false };
  if (needsDelay) {
    if (h.Checked === 0 || !h.Known) {
      wait = true;
    } else if (
      r.Result === "failed"
        ? h.Delay !== 0
        : !(h.Delay > 0 && (r.Max === 0 || h.Delay <= r.Max))
    ) {
      return { match: false, wait: false };
    }
  }
  const tcp = n.Checks[0],
    udp = n.Checks[1];
  if (r.Status && r.Status !== tcp.Status) {
    if (tcp.Attempt === 0 || (!tcp.IP && r.Status === "valid")) {
      wait = true;
    } else {
      return { match: false, wait: false };
    }
  }
  if (r.Region) {
    if (!tcp.Valid || !tcp.Code) {
      wait = true;
    } else if (
      !(tcp.Code + " " + tcp.Region)
        .toLowerCase()
        .includes(r.Region.trim().toLowerCase())
    ) {
      return { match: false, wait: false };
    }
  }
  const udpStat =
    n.Type === "http" || n.UDP === false ? "no" : udp.Valid ? "yes" : "unknown";
  if (r.UDP && r.UDP !== udpStat) {
    if (r.UDP === "yes" && udpStat === "unknown") {
      wait = true;
    } else {
      return { match: false, wait: false };
    }
  }
  return { match: !wait, wait };
}

export function nodeFilterGroup(
  n: ListedNode,
  groups: FilterGroup[],
): FilterGroup | null {
  let waiting: FilterGroup | null = null;
  for (const g of groups) {
    if (!ruleMatchesSource(g.rule, n)) continue;
    const { match, wait } = evaluateRule(g.rule, n);
    if (match) return g;
    if (wait && !waiting) waiting = g;
  }
  return waiting;
}

type Props = {
  s: State;
  nodes: ListedNode[];
  run: Run;
  chosen: string[];
  setChosen: (next: string[]) => void;
  progress: { total: number; done: number } | null;
  stopping: boolean;
  stopMeasure: () => void;
  message: string;
  setMessage: (msg: string) => void;
  measure: (
    ids: string[],
    plannedFor?: (id: string) => string[],
  ) => Promise<void>;
};

export function NodeList({
  s,
  nodes,
  run,
  chosen,
  setChosen,
  progress,
  stopping,
  stopMeasure,
  message,
  setMessage,
  measure,
}: Props) {
  const [scope, setScope] = useState("all");
  const [renaming, setRenaming] = useState("");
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
  const candidates = new Map(s.Order.map((id, i) => [id, i + 1]));
  const include = keywordGroups(filters.query);
  const exclude = keywordGroups(filters.exclude).flat();
  const region = filters.region.trim().toLowerCase();
  const list = nodes.filter((n) => {
    if (filters.feed && filters.feed !== n.feed) return false;
    if (filters.provider && filters.provider !== n.Provider) return false;
    if (
      filters.membership &&
      candidates.has(n.ID) !== (filters.membership === "in")
    )
      return false;
    const h = n.Health;
    const result = healthKind(h);
    if (filters.result && filters.result !== result) return false;
    if (filters.max && (result !== "ok" || h.Delay > Number(filters.max)))
      return false;
    if (filters.protocol && filters.protocol !== n.Type) return false;
    const tcp = n.Checks[0],
      udp = n.Checks[1];
    if (
      region &&
      (!tcp.Valid ||
        !tcp.Code ||
        !(tcp.Code + " " + tcp.Region).toLowerCase().includes(region))
    )
      return false;
    if (filters.status && tcp.Status !== filters.status) return false;
    if (
      filters.udp &&
      filters.udp !==
        (n.Type === "http" || n.UDP === false
          ? "no"
          : udp.Valid
            ? "yes"
            : "unknown")
    )
      return false;
    // Name search matches original name and alias only, not feed or provider.
    const text = [n.Name, n.Original].join(" ").toLowerCase();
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
  function scopedItems(n: NodeInfo) {
    return chosen.filter((item) => {
      if (scope === "all") return true;
      if (item === "delay") return scope === "untested" && !n.Health.Checked;
      const d = n.Checks[items.indexOf(item) - 1];
      return scope === "untested" ? !d.Attempt : !!d.Success && !d.Valid;
    });
  }
  const jobs = new Map(nodes.map((n) => [n.ID, scopedItems(n)]));
  const eligible = (id: string) => !!jobs.get(id)?.length;
  const targets = (selected.size ? picked : list)
    .map((n) => n.ID)
    .filter(eligible);
  const candidateTargets = s.Order.filter(eligible);
  const runScopedMeasure = (ids: string[]) =>
    void measure(ids, (id) => jobs.get(id) ?? []);
  const filtered = Boolean(
    include.length ||
    exclude.length ||
    filters.feed ||
    filters.provider ||
    filters.protocol ||
    filters.region ||
    filters.udp ||
    filters.status ||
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
          Provider: filters.provider,
          Protocol: filters.protocol,
          Region: filters.region,
          UDP: filters.udp,
          Status: filters.status,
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
      provider: r.Provider,
      protocol: r.Protocol,
      region: r.Region,
      udp: r.UDP,
      status: r.Status,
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
            onClick={stopMeasure}
            disabled={stopping}
            title="当前一批完成后停止"
          >
            <Square />
            {stopping ? "当前批次结束后停止" : "停止检测"} {progress.done}/
            {progress.total} 项
          </button>
        ) : (
          <button
            disabled={!targets.length || !chosen.length}
            onClick={() => runScopedMeasure(targets)}
          >
            <Activity />
            {selected.size ? "检测已选" : "检测当前列表"} ({targets.length})
          </button>
        )}
      </header>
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
      <div className="check-options">
        <div className="setting-line">
          {checks.map((title, i) => (
            <label key={title} className="opt">
              <input
                type="checkbox"
                disabled={!!progress}
                checked={chosen.includes(items[i])}
                onChange={(e) =>
                  setChosen(
                    e.target.checked
                      ? [...chosen, items[i]]
                      : chosen.filter((x) => x !== items[i]),
                  )
                }
              />
              {title}
            </label>
          ))}
        </div>
        <div className="setting-line">
          <select
            aria-label="检测范围"
            value={scope}
            disabled={!!progress}
            onChange={(e) => setScope(e.target.value)}
          >
            <option value="all">全部所选项目</option>
            <option value="untested">仅未检测</option>
            <option value="expired">仅已过期</option>
          </select>
          <button
            disabled={!!progress || !candidateTargets.length}
            onClick={() => runScopedMeasure(candidateTargets)}
          >
            检测全部候选 ({candidateTargets.length})
          </button>
          <button
            disabled={!!progress || !picked.length || !chosen.length}
            onClick={() =>
              run(
                "clear-results",
                { Order: picked.map((n) => n.ID), Items: chosen },
                "已清除已选节点的指定结果",
                () => setMessage(""),
              )
            }
          >
            清除已选结果
          </button>
        </div>
        <p>
          检测范围按每个节点的各项结果分别判断。出口查询会访问外部服务。
          {scope === "expired" && "连通性和延迟没有有效期。"}
          {attribution}
        </p>
        {picked.length > 0 && chosen.length > 0 && (
          <p>
            清除操作不受检测范围限制，将清除勾选的 {picked.length} 个节点的
            {chosen.map((x) => checks[items.indexOf(x)]).join("、")}结果。
            {s.Settings.Mainland &&
              picked.some((n) => n.ID === s.Active) &&
              chosen.includes("tcp") &&
              "清除当前 TCP 结果可能导致出口切换或中断。"}
          </p>
        )}
      </div>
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
        只查原名和自定义名。用顿号或逗号分组，命中任一组即可。包含组内用空格表示同时满足。排除词优先。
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
          aria-label="提供方"
          value={filters.provider}
          onChange={(e) => filter("provider", e.target.value)}
        >
          <option value="">全部提供方</option>
          {[
            ...new Set(
              [
                ...nodes.map((n) => n.Provider),
                filters.provider,
                ...s.Filters.map((r) => r.Provider),
              ].filter(Boolean),
            ),
          ]
            .sort()
            .map((name) => (
              <option key={name} value={name}>
                {name}
              </option>
            ))}
        </select>
        <input
          aria-label="出口地区"
          placeholder="地区或国家码"
          value={filters.region}
          onChange={(e) => filter("region", e.target.value)}
        />
        <select
          aria-label="UDP 状态"
          value={filters.udp}
          onChange={(e) => filter("udp", e.target.value)}
        >
          <option value="">全部 UDP 状态</option>
          <option value="yes">已取得 UDP 出口 IP</option>
          <option value="no">不支持</option>
          <option value="unknown">未知</option>
        </select>
        <select
          aria-label="TCP 检测状态"
          value={filters.status}
          onChange={(e) => filter("status", e.target.value)}
        >
          <option value="">全部 TCP 出口结果</option>
          <option value="valid">有效</option>
          <option value="expired">已过期</option>
          <option value="untested">未检测</option>
          <option value="failed">未确认（查询失败或地区未知）</option>
        </select>
        <select
          aria-label="协议类型"
          value={filters.protocol}
          onChange={(e) => filter("protocol", e.target.value)}
        >
          <option value="">全部协议</option>
          {[...new Set(nodes.map((n) => n.Type))].sort().map((t) => (
            <option key={t} value={t}>
              {t.toUpperCase()}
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
          <option value="">全部连通性结果</option>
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
          <p>
            启用的筛选按从上到下的顺序作为“出口优先级”的分组梯队；新增与手动加入的候选都会插入对应分组末尾，未命中任何分组的放在最后。
          </p>
          {(() => {
            const rankById = new Map(
              activeFilterGroups(s).map((g) => [g.id, g.rank]),
            );
            const moveFilter = (from: number, to: number) =>
              run(
                "reorder-filters",
                { Order: arrayMove(s.Filters.map((x) => x.ID), from, to) },
                "筛选分组顺序已更新",
              );
            return s.Filters.map((r, idx) => {
              const rank = rankById.get(r.ID);
              return (
                <div key={r.ID} className="saved-rule">
                  <div className="grow">
                    <b>
                      {rank ? `组 #${rank} · ` : ""}
                      {r.Name || describeRule(r, s)}
                    </b>
                    {r.Name && <p>{describeRule(r, s)}</p>}
                    <p>
                      {r.Membership === "in"
                        ? "仅供查看（不参与分组）"
                        : r.Paused
                          ? "已暂停（不参与分组）"
                          : `优先级分组 #${rank} · 自动加入新节点`}
                    </p>
                  </div>
                  <div className="tools">
                    <button
                      type="button"
                      title="提高分组优先级"
                      aria-label="上移筛选分组"
                      disabled={!!editing || idx === 0}
                      onClick={() => void moveFilter(idx, idx - 1)}
                    >
                      <ChevronUp />
                    </button>
                    <button
                      type="button"
                      title="降低分组优先级"
                      aria-label="下移筛选分组"
                      disabled={!!editing || idx === s.Filters.length - 1}
                      onClick={() => void moveFilter(idx, idx + 1)}
                    >
                      <ChevronDown />
                    </button>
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
                            r.Paused
                              ? "已启用自动加入"
                              : "已暂停，已有候选不变",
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
              );
            });
          })()}
        </div>
      )}
      {pending > 0 && (
        <p role="status">
          有 {pending} 个新增节点等待检测结果，符合条件后将追加到候选。
        </p>
      )}
      <p className="node-note">延迟由网关测得，列表排序不改变出口优先级。</p>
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
          {selected.size > picked.length && "（仅操作可见节点）"}
        </span>
        {selected.size > 0 && (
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
                {n.Name !== n.Original && (
                  <span className="node-meta">原名 {n.Original}</span>
                )}
                {rank && (
                  <span className="badge rank">
                    {s.Active === n.ID ? "使用中 · " : ""}候选 #{rank}
                  </span>
                )}
                <span className="node-meta">
                  {n.source}
                  {n.Provider ? " · " + n.Provider : ""} ·{" "}
                  {n.Type.toUpperCase()} · UDP{" "}
                  {n.Type === "http"
                    ? "不支持"
                    : n.UDP === true
                      ? "已声明支持"
                      : n.UDP === false
                        ? "关闭"
                        : "未声明"}{" "}
                  · 连通性检测 {stamp(n.Health.Checked)}
                </span>
              </span>
            </label>
            <Delay node={n} />
            <div className="tools">
              <button title="修改节点名称" onClick={() => setRenaming(n.ID)}>
                <PenLine />
              </button>
              <button
                disabled={!!progress || !eligible(n.ID)}
                title={
                  eligible(n.ID)
                    ? jobs
                        .get(n.ID)!
                        .map((x) => checks[items.indexOf(x)])
                        .join("、")
                    : "没有符合范围的检测项目"
                }
                onClick={() => runScopedMeasure([n.ID])}
              >
                检测
              </button>
              <button onClick={() => change([n.ID], !rank)}>
                {rank ? "移出候选" : "加入候选"}
              </button>
            </div>
            <details>
              <summary>
                {n.Checks.map(
                  (d, i) =>
                    ["TCP", "UDP", "QUIC"][i] +
                    " " +
                    (d.Region || d.Code || (d.Attempt ? "未确认" : "未测")) +
                    (d.Success && !d.Valid
                      ? "（已过期）"
                      : d.Error
                        ? d.Status === "valid"
                          ? "（本次未确认，沿用有效结果）"
                          : "（检测异常）"
                        : ""),
                ).join(" · ")}
                {s.Settings.Mainland &&
                n.Checks[0].Code &&
                n.Checks[0].Code !== "CN"
                  ? " · 地区不符"
                  : ""}
              </summary>
              <Details n={n} s={s} />
            </details>
            {renaming === n.ID && (
              <form
                className="tools alias-edit"
                onSubmit={(e) => {
                  e.preventDefault();
                  void run(
                    "alias",
                    {
                      ID: n.ID,
                      Name: new FormData(e.currentTarget).get("Name"),
                    },
                    "已保存节点名称",
                    () => setRenaming(""),
                  );
                }}
              >
                <input
                  autoFocus
                  name="Name"
                  aria-label="自定义名称"
                  placeholder={n.Original}
                  defaultValue={n.Name === n.Original ? "" : n.Name}
                />
                <button className="primary">保存</button>
                <button
                  type="button"
                  onClick={() =>
                    run("alias", { ID: n.ID, Name: "" }, "已恢复原名", () =>
                      setRenaming(""),
                    )
                  }
                >
                  恢复原名
                </button>
                <button type="button" onClick={() => setRenaming("")}>
                  取消
                </button>
              </form>
            )}
          </div>
        );
      })}
    </section>
  );
}
