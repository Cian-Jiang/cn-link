import { useState } from "react";
import { Stethoscope } from "lucide-react";
import { request } from "./api";

type Check = {
  Key: string;
  Status: "ok" | "warning" | "error" | "unknown";
  Title: string;
  Message: string;
};

const labels = {
  ok: "通过",
  warning: "请留意",
  error: "异常",
  unknown: "未确认",
};
export function DiagnosisPanel({
  go,
  reload,
}: {
  go: (i: number) => void;
  reload: () => Promise<void>;
}) {
  const [checks, setChecks] = useState<Check[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function diagnose() {
    setBusy(true);
    setChecks([]);
    setError("");
    try {
      const result = await request("diagnose", {});
      setChecks(result.Checks);
      await reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : "诊断中断，请重试");
    } finally {
      setBusy(false);
    }
  }
  return (
    <section className="diagnosis">
      <header>
        <h2>网关诊断</h2>
        <button onClick={() => void diagnose()} disabled={busy}>
          <Stethoscope />
          {busy ? "正在诊断…" : "开始诊断"}
        </button>
      </header>
      <p>
        检查网关和当前代理路径，不能确认家庭设备是否走隧道。检测到境外出口时仍执行地区限制。
      </p>
      {error && (
        <p role="alert" className="bad">
          {error}
        </p>
      )}
      <div aria-live="polite">
        {checks.map((c) => {
          const target = ["handshake", "wireguard"].includes(c.Key)
            ? 1
            : ["exit", "connectivity"].includes(c.Key)
              ? 2
              : 3;
          return (
            <div className="row" key={c.Key}>
              <div className="grow">
                <b>{c.Title}</b>{" "}
                <span
                  className={
                    "badge " +
                    (c.Status === "ok"
                      ? "good"
                      : c.Status === "unknown"
                        ? ""
                        : "warn")
                  }
                >
                  {labels[c.Status]}
                </span>
                <p>{c.Message}</p>
              </div>
              <button className="plain" onClick={() => go(target)}>
                {["", "VPN 客户端", "订阅与节点", "设置"][target]}
              </button>
            </div>
          );
        })}
      </div>
    </section>
  );
}
