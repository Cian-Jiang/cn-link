import { useState } from "react";
import { NodeList, Delay, byDelay, type Run } from "./NodeList";
import { DndContext, closestCenter } from "@dnd-kit/core";
import {
  SortableContext,
  useSortable,
  arrayMove,
  verticalListSortingStrategy,
} from "@dnd-kit/sortable";
import { CSS } from "@dnd-kit/utilities";
import {
  ChevronDown,
  ChevronUp,
  GripVertical,
  Plus,
  Upload,
  RefreshCw,
  Trash2,
  PenLine,
  ArrowDownUp,
  X,
  ArrowUpToLine,
} from "lucide-react";
import { type Feed, type State, stamp, bytes } from "./api";
import { udpSummary } from "./Policy";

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
  run: Run;
  reload: () => Promise<void>;
  edit: (feed?: Feed) => void;
  remove: (feed: Feed) => void;
  select: (id: string) => void;
  choosing: string;
};
export function Nodes({
  s,
  run,
  edit,
  remove,
  reload,
  select,
  choosing,
}: Props) {
  const [expanded, setExpanded] = useState(false);
  const nodes = s.Feeds.flatMap((f) =>
    f.Nodes.map((n) => ({ ...n, source: f.Name, feed: f.ID })),
  );
  const byId = new Map(nodes.map((n) => [n.ID, n]));
  const orderNodes = s.Order.filter((id) => byId.has(id));
  const bySpeed = [...orderNodes].sort((a, b) =>
    byDelay(byId.get(a)!, byId.get(b)!),
  );
  const canSort =
    orderNodes.length === s.Order.length &&
    bySpeed.some((id, i) => id !== s.Order[i]);
  const visible = expanded ? s.Order : s.Order.slice(0, 4);
  const order = (Order: string[]) => run("order", { Order }, "候选顺序已更新");
  const shift = (i: number, j: number) => order(arrayMove(s.Order, i, j));
  return (
    <>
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
          <p>粘贴订阅地址或上传本地文件，导入后选择允许使用的出口节点。</p>
        )}
        {s.Feeds.map((f) => (
          <div className="row" key={f.ID}>
            <div className="grow">
              <b>{f.Name}</b>
              {f.Local ? (
                <p>
                  本地文件 · {f.Nodes.length} 个节点 · 导入于 {stamp(f.Updated)}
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
                    onClick={() => run("feed", { ID: f.ID }, "订阅已更新")}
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
      <section>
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
            {s.Order.length > 1 && (
              <button
                disabled={!canSort}
                title="按当前延迟从低到高更新优先级，仅调整这一次"
                onClick={() => order(bySpeed)}
              >
                <ArrowDownUp />
                按延迟重排候选
              </button>
            )}
          </div>
        </header>
        {!s.Order.length && (
          <p>还未选择候选，互联网转发已阻断。请从下方节点列表加入。</p>
        )}
        {s.Order.length > 1 && (
          <p>
            按延迟重排会立即更新出口优先级，只执行一次，不会自动追随延迟变化。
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
              return (
                <SortRow id={id} key={id}>
                  <span className="num">{i + 1}</span>
                  <div className="grow">
                    <b>{n.Name}</b>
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
                  </div>
                  <Delay node={n} />
                  <div className="tools">
                    {s.Active !== id && (
                      <button type="button" onClick={() => select(id)}>
                        使用
                      </button>
                    )}
                    <button
                      title="设为首选"
                      disabled={!i}
                      onClick={() => shift(i, 0)}
                    >
                      <ArrowUpToLine />
                    </button>
                    <button
                      title="上移"
                      disabled={!i}
                      onClick={() => shift(i, i - 1)}
                    >
                      <ChevronUp />
                    </button>
                    <button
                      title="下移"
                      disabled={i === s.Order.length - 1}
                      onClick={() => shift(i, i + 1)}
                    >
                      <ChevronDown />
                    </button>
                    <button
                      title="移出候选"
                      onClick={() =>
                        run("remove-candidates", { Order: [id] }, "已移出候选")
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
            {expanded ? "收起候选" : "展开全部 " + s.Order.length + " 个候选"}
          </button>
        )}
      </section>
      <NodeList s={s} nodes={nodes} run={run} reload={reload} />
    </>
  );
}
