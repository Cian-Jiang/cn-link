import { useEffect, useRef, useState } from "react";
import {
  NodeList,
  Delay,
  byDelay,
  activeFilterGroups,
  Statistics,
  type Run,
} from "./NodeList";
import { DndContext, closestCenter } from "@dnd-kit/core";
import {
  SortableContext,
  useSortable,
  arrayMove,
  verticalListSortingStrategy,
} from "@dnd-kit/sortable";
import { CSS } from "@dnd-kit/utilities";
import {
  Activity,
  ChevronDown,
  ChevronUp,
  GripVertical,
  Layers,
  Plus,
  Upload,
  RefreshCw,
  Square,
  Undo2,
  Star,
  Trash2,
  PenLine,
  ArrowDownUp,
  X,
} from "lucide-react";
import {
  request,
  type Feed,
  type State,
  type Period,
  stamp,
  bytes,
} from "./api";
import { checks, items, udpSummary, attribution } from "./Policy";

function SortRow({ id, children }: { id: string; children: React.ReactNode }) {
  const { setNodeRef, attributes, listeners, transform, transition } =
    useSortable({ id });
  return (
    <div
      ref={setNodeRef}
      className="row candidate"
      style={{ transform: CSS.Transform.toString(transform), transition }}
    >
      <button
        className="plain grip"
        title="拖动排序"
        {...attributes}
        {...listeners}
      >
        <GripVertical />
      </button>
      {children}
    </div>
  );
}
type Props = {
  s: State;
  active: boolean;
  run: Run;
  reload: () => Promise<void>;
  edit: (feed?: Feed) => void;
  remove: (feed: Feed) => void;
  select: (id: string) => void;
  choosing: string;
};
export function Nodes({
  s,
  active,
  run,
  edit,
  remove,
  reload,
  select,
  choosing,
}: Props) {
  const [tab, setTab] = useState(s.Feeds.length ? (s.Order.length ? 0 : 1) : 2);
  const [scope, setScope] = useState("all");
  const [period, setPeriod] = useState<Period>("24h");
  const [expanded, setExpanded] = useState(false);
  const [chosen, setChosen] = useState(["delay"]);
  const [progress, setProgress] = useState<{
    total: number;
    done: number;
  } | null>(null);
  const [message, setMessage] = useState("");
  const stop = useRef(false);
  const [stopping, setStopping] = useState(false);
  useEffect(
    () => () => {
      stop.current = true;
    },
    [],
  );
  const nodes = (active ? s.Feeds : []).flatMap((f) =>
    f.Nodes.map((n) => ({ ...n, source: f.Name, feed: f.ID })),
  );
  const byId = new Map(nodes.map((n) => [n.ID, n]));
  const orderNodes = active ? s.Order.filter((id) => byId.has(id)) : [];
  const groups = active ? activeFilterGroups(s) : [];
  const hasGroups = groups.length > 0;
  const labels = new Map(groups.map((g) => [g.id, g]));
  const groupById = new Map(
    nodes.map((n) => [n.ID, labels.get(s.Filters[n.Group]?.ID)]),
  );
  const groupRank = (id: string) =>
    groupById.get(id)?.rank ?? Number.MAX_SAFE_INTEGER;
  const byGroupOnly = [...orderNodes].sort(
    (a, b) => groupRank(a) - groupRank(b),
  );
  const byGroupAndSpeed = [...orderNodes].sort((a, b) => {
    const diff = groupRank(a) - groupRank(b);
    return diff !== 0 ? diff : byDelay(byId.get(a)!, byId.get(b)!);
  });
  const canSortGroup =
    hasGroups &&
    orderNodes.length === s.Order.length &&
    byGroupOnly.some((id, i) => id !== s.Order[i]);
  const canSortSpeed =
    orderNodes.length === s.Order.length &&
    byGroupAndSpeed.some((id, i) => id !== s.Order[i]);
  const visible = expanded ? s.Order : s.Order.slice(0, 4);
  const order = (Order: string[]) => run("order", { Order }, "候选顺序已更新");
  const shift = (i: number, j: number) => order(arrayMove(s.Order, i, j));
  function stopMeasure() {
    stop.current = true;
    setStopping(true);
  }
  const plan = new Map(
    nodes.map((n) => [
      n.ID,
      chosen.filter((item) => {
        if (scope === "all") return true;
        if (item === "delay") return scope === "untested" && !n.Health.Checked;
        const d = n.Checks[items.indexOf(item) - 1];
        return scope === "untested" ? !d.Attempt : !!d.Success && !d.Valid;
      }),
    ]),
  );
  const candidateTargets = orderNodes.filter((id) => plan.get(id)!.length > 0);
  const candidateCount = candidateTargets.reduce(
    (sum, id) => sum + plan.get(id)!.length,
    0,
  );
  async function measure(ids: string[]) {
    const activeIds = ids.filter((id) => (plan.get(id)?.length ?? 0) > 0);
    if (!activeIds.length || progress) return;
    stop.current = false;
    setStopping(false);
    setMessage("");
    const missed = new Map<string, number>();
    const paused = new Set<string>();
    const total = activeIds.reduce((sum, id) => sum + plan.get(id)!.length, 0);
    let done = 0,
      skipped = 0,
      errors = 0;
    let detail = "";
    setProgress({ done, total });
    try {
      // Keep the original targets when fresh results change the visible rows.
      for (let i = 0; i < activeIds.length && !stop.current; i++) {
        const planned = plan.get(activeIds[i])!;
        const batchItems = planned.filter((item) => !paused.has(item));
        skipped += planned.length - batchItems.length;
        if (!batchItems.length) continue;
        const batch = [activeIds[i]];
        if (batchItems.length === 1 && batchItems[0] === "delay") {
          while (batch.length < 8 && i + 1 < activeIds.length) {
            const next = plan.get(activeIds[i + 1])!;
            if (next.length !== 1 || next[0] !== "delay") break;
            batch.push(activeIds[++i]);
          }
        }
        const result = await request("test", {
          Order: batch,
          Items: batchItems,
        });
        if (result.Value || result.FailedItems?.length) {
          errors++;
          detail = result.Value;
        }
        for (const item of batchItems) {
          if (item === "delay") continue;
          const count = result.FailedItems?.includes(item)
            ? (missed.get(item) || 0) + 1
            : 0;
          missed.set(item, count);
          if (count === 3) paused.add(item);
        }
        done += batch.length * batchItems.length;
        setProgress({ done: done + skipped, total });
        if (paused.size)
          setMessage(
            [...paused].join("、").toUpperCase() + " 连续三次失败，本轮已暂停",
          );
      }
      setMessage(
        [
          (done + skipped < total ? "已停止，" : "") +
            "已检测 " +
            done +
            " / " +
            total +
            " 项",
          errors === 1 && detail
            ? detail
            : errors
              ? errors + " 个节点有未确认的项目，详情见节点列表"
              : "",
          skipped
            ? [...paused].join("、").toUpperCase() +
              " 连续失败，跳过 " +
              skipped +
              " 项"
            : "",
        ]
          .filter(Boolean)
          .join(" · "),
      );
    } catch (e) {
      setMessage(
        "已检测 " +
          done +
          " / " +
          total +
          " 项，" +
          (e instanceof Error ? e.message : "检测中断"),
      );
    } finally {
      await reload();
      setProgress(null);
    }
  }
  return (
    <>
      {active && (
        <>
          <div
            className="source-tabs node-tabs"
            role="group"
            aria-label="订阅与节点子页面"
          >
            {["出口优先级", "全部节点", "订阅管理"].map((name, i) => (
              <button
                key={name}
                aria-pressed={tab === i}
                onClick={() => setTab(i)}
              >
                {name}
              </button>
            ))}
          </div>
          {(tab !== 2 || progress || message) && (
            <section className="check-panel">
              {tab !== 2 && (
                <>
                  <div className="setting-line">
                    {checks.map((title, i) => (
                      <label className="opt" key={title}>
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
                      disabled={!!progress || !candidateCount}
                      onClick={() => void measure(candidateTargets)}
                    >
                      <Activity />
                      检测全部候选 ({candidateTargets.length} 个节点 ·{" "}
                      {candidateCount} 项)
                    </button>
                  </div>
                  <p>
                    {scope === "expired" ? "连通性和延迟没有有效期。" : ""}
                    检测范围逐项判断，出口查询会访问外部服务。{attribution}
                  </p>
                  <div className="setting-line">
                    <label>
                      统计时段{" "}
                      <select
                        value={period}
                        onChange={(e) => setPeriod(e.target.value as Period)}
                      >
                        <option value="24h">最近 24 小时</option>
                        <option value="7d">最近 7 天</option>
                        <option value="30d">最近 30 天</option>
                      </select>
                    </label>
                    <span className="muted">
                      仅计可判断的样本，不额外检测或重排。
                    </span>
                    {s.CanUndo && (
                      <button
                        onClick={() =>
                          run("undo-candidates", {}, "已撤销上次候选调整")
                        }
                      >
                        <Undo2 />
                        撤销上次候选调整
                      </button>
                    )}
                  </div>
                </>
              )}
              {progress && (
                <div className="setting-line">
                  <progress
                    aria-label="检测进度"
                    value={progress.done}
                    max={progress.total}
                  />
                  <button disabled={stopping} onClick={stopMeasure}>
                    <Square />
                    {stopping ? "当前批次结束后停止" : "停止检测"}{" "}
                    {progress.done}/{progress.total} 项
                  </button>
                </div>
              )}
              {message && (
                <p role="status" className="measure-message">
                  {message}
                </p>
              )}
            </section>
          )}
          {tab === 2 && (
            <section>
              <header>
                <h2>
                  订阅来源 <small>{s.Feeds.length}</small>
                </h2>
                <button className="primary" onClick={() => edit()}>
                  <Plus />
                  添加订阅
                </button>
              </header>
              {!s.Feeds.length && (
                <p>
                  粘贴订阅地址或上传本地文件，导入后选择允许使用的出口节点。
                </p>
              )}
              {s.Feeds.map((f) => (
                <div className="row" key={f.ID}>
                  <div className="grow">
                    <b>{f.Name}</b>
                    {f.Local ? (
                      <p>
                        本地文件 · {f.Nodes.length} 个节点 · 导入于{" "}
                        {stamp(f.Updated)}
                      </p>
                    ) : (
                      <>
                        <p>
                          {f.Nodes.length} 个节点 ·{" "}
                          {f.Hours ? "每 " + f.Hours + " 小时" : "仅手动更新"} ·
                          上次成功 {stamp(f.Updated)}{" "}
                          {f.Next ? "· 下次 " + stamp(f.Next) : ""}
                        </p>
                        <p>
                          剩余 {bytes(f.Remaining)}　到期{" "}
                          {f.Expires ? stamp(f.Expires) : "未提供"}
                        </p>
                      </>
                    )}
                    {f.Error && <p className="bad">{f.Error}</p>}
                    {f.Changes && (
                      <details className="feed-changes">
                        <summary>
                          上次成功更新 · 新增 {f.Changes.Added?.length ?? 0} ·
                          移除 {f.Changes.Removed?.length ?? 0} · 参数变化{" "}
                          {f.Changes.Changed?.length ?? 0}
                        </summary>
                        {Object.entries({
                          Added: "新增",
                          Removed: "移除",
                          Changed: "参数变化",
                          Joined: "加入候选",
                          Lost: "移出候选",
                        }).map(([key, label]) => {
                          const names =
                            f.Changes![
                              key as
                                | "Added"
                                | "Removed"
                                | "Changed"
                                | "Joined"
                                | "Lost"
                            ];
                          return (
                            <p key={key}>
                              {label} · {names?.join("、") || "无"}
                            </p>
                          );
                        })}
                        <p>{f.Changes.ActiveImpact || "当前出口未受影响"}</p>
                      </details>
                    )}
                  </div>
                  <div className="tools">
                    {f.Local ? (
                      <button disabled={f.Fetching} onClick={() => edit(f)}>
                        <Upload />
                        重新上传
                      </button>
                    ) : (
                      <>
                        <button
                          disabled={f.Fetching}
                          onClick={() =>
                            run("feed", { ID: f.ID }, "订阅已更新")
                          }
                        >
                          <RefreshCw />
                          {f.Fetching ? "更新中" : "更新"}
                        </button>
                        <button title="编辑订阅" onClick={() => edit(f)}>
                          <PenLine />
                        </button>
                      </>
                    )}
                    <button title="删除订阅" onClick={() => remove(f)}>
                      <Trash2 />
                    </button>
                  </div>
                </div>
              ))}
            </section>
          )}
          {tab === 0 && (
            <section className="priority-panel">
              <header>
                <h2>
                  出口优先级 <small>{s.Order.length}</small>
                </h2>
                <div className="tools">
                  <span className="muted">
                    {s.Probing
                      ? "正在检查…"
                      : s.Settings.Restore
                        ? "稳定恢复后自动切回"
                        : "自动回切已关闭"}
                  </span>
                  {hasGroups && s.Order.length > 1 && (
                    <button
                      type="button"
                      disabled={!canSortGroup}
                      title="按已启用的筛选分组顺序整理，各组内部保持当前人工顺序，未分组排在最后"
                      onClick={() => order(byGroupOnly)}
                    >
                      <Layers />
                      仅按分组整理
                    </button>
                  )}
                  {s.Order.length > 1 && (
                    <button
                      type="button"
                      disabled={!canSortSpeed}
                      title={
                        hasGroups
                          ? "先按筛选分组排列，再在每个分组内部按当前延迟从低到高排序，仅调整这一次"
                          : "按当前延迟从低到高更新优先级，仅调整这一次"
                      }
                      onClick={() => order(byGroupAndSpeed)}
                    >
                      <ArrowDownUp />
                      {hasGroups ? "按分组与延迟重排" : "按延迟重排候选"}
                    </button>
                  )}
                </div>
              </header>
              {!s.Order.length && (
                <p>还未选择候选，互联网转发已阻断。请到“全部节点”加入。</p>
              )}
              {s.Order.length > 1 && (
                <p>
                  {hasGroups
                    ? "仅点击重排时调整已有顺序。新候选加入对应组末尾，未分组的放在最后。"
                    : "按延迟重排会立即更新出口优先级，只执行一次，不会自动追随延迟变化。"}
                </p>
              )}
              <DndContext
                collisionDetection={closestCenter}
                onDragEnd={({ active, over }) => {
                  if (over && active.id !== over.id)
                    void shift(
                      s.Order.indexOf(String(active.id)),
                      s.Order.indexOf(String(over.id)),
                    );
                }}
              >
                <SortableContext
                  items={visible}
                  strategy={verticalListSortingStrategy}
                >
                  {visible.map((id, i) => {
                    const n = byId.get(id);
                    if (!n) return null;
                    const g = groupById.get(id);
                    return (
                      <SortRow id={id} key={id}>
                        <span className="num">{i + 1}</span>
                        <div className="grow">
                          <b>
                            {n.Favorite && (
                              <Star aria-label="已收藏" fill="currentColor" />
                            )}
                            {n.Name}
                          </b>{" "}
                          {n.Note && <p>备注 · {n.Note}</p>}
                          <Statistics node={n} period={period} />
                          {hasGroups && (
                            <span className="badge">
                              {g ? `组 #${g.rank} · ${g.label}` : "未分组"}
                            </span>
                          )}
                          <p>
                            {n.source}
                            {n.Provider ? " · " + n.Provider : ""}{" "}
                            {s.Active === id ? " · 正在使用" : ""}
                            {choosing === id ? " · 正在确认" : ""}
                            {s.Settings.Mainland &&
                              (n.Checks[0].Code && n.Checks[0].Code !== "CN"
                                ? " · 地区不符，已排除"
                                : n.Checks[0].Valid && n.Checks[0].Code === "CN"
                                  ? " · 中国大陆"
                                  : " · 待确认 TCP 地区")}
                            {s.Active === id ? " · " + udpSummary(n, s) : ""}
                          </p>
                          {n.Checks.some((d) => d.Attempt > 0) && (
                            <p>
                              {n.Checks.map(
                                (d, idx) =>
                                  ["TCP", "UDP", "QUIC"][idx] +
                                  " " +
                                  (d.Region ||
                                    d.Code ||
                                    (d.Attempt ? "未确认" : "未测")) +
                                  (d.Success && !d.Valid
                                    ? "（已过期）"
                                    : d.Error
                                      ? d.Status === "valid"
                                        ? "（沿用有效结果）"
                                        : "（异常）"
                                      : ""),
                              ).join(" · ")}
                            </p>
                          )}
                        </div>
                        <Delay node={n} />
                        <div className="tools">
                          {s.Active !== id && (
                            <button type="button" onClick={() => select(id)}>
                              使用
                            </button>
                          )}
                          <button
                            type="button"
                            disabled={!!progress || !plan.get(id)?.length}
                            title={
                              plan
                                .get(id)
                                ?.map((item) => checks[items.indexOf(item)])
                                .join("、") || "没有符合范围的检测项目"
                            }
                            onClick={() => void measure([id])}
                          >
                            检测
                          </button>
                          <button
                            type="button"
                            title="上移"
                            disabled={!i}
                            onClick={() => shift(i, i - 1)}
                          >
                            <ChevronUp />
                          </button>
                          <button
                            type="button"
                            title="下移"
                            disabled={i === s.Order.length - 1}
                            onClick={() => shift(i, i + 1)}
                          >
                            <ChevronDown />
                          </button>
                          <button
                            title="移出候选"
                            onClick={() =>
                              run(
                                "remove-candidates",
                                { Order: [id] },
                                "已移出候选",
                              )
                            }
                          >
                            <X />
                          </button>
                        </div>
                      </SortRow>
                    );
                  })}
                </SortableContext>
              </DndContext>
              {s.Order.length > 4 && (
                <button
                  type="button"
                  className="plain expand-candidates"
                  onClick={() => setExpanded(!expanded)}
                >
                  {expanded ? <ChevronUp /> : <ChevronDown />}
                  {expanded
                    ? "收起候选"
                    : "展开全部 " + s.Order.length + " 个候选"}
                </button>
              )}
            </section>
          )}
        </>
      )}
      <NodeList
        s={s}
        nodes={nodes}
        run={run}
        chosen={chosen}
        jobs={plan}
        visible={active && tab === 1}
        period={period}
        progress={progress}

        setMessage={setMessage}
        measure={measure}
      />
    </>
  );
}
