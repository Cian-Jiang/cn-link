import { useEffect, useState } from "react";
import { ArrowUpCircle, RefreshCw } from "lucide-react";
import { request, stamp } from "./api";

type Versions = {
  AppVersion: string;
  WireGuard: string;
  Linux: string;
  Mihomo: string;
  Alpine: string;
  Packages: string[];
  Update: {
    Online: boolean;
    Busy: boolean;
    Failed: boolean;
    Message: string;
    Latest: string;
    AppLatest: string;
    AppCurrent: string;
    KernelPackage: string;
    KernelInstalled: string;
    KernelCandidate: string;
    Checked: number;
  };
};

export function Components() {
  const [data, setData] = useState<Versions>();
  const [error, setError] = useState("");
  const [pending, setPending] = useState(false);
  const [choice, choose] = useState("");
  const u = data?.Update;
  useEffect(() => {
    if (pending) return;
    let live = true;
    let timer: number;
    async function load() {
      let delay = 8000;
      try {
        const result = await request("components", {});
        if (live) {
          setData(result);
          if (result.Update.Busy) delay = 2000;
          if (!result.Update.Busy) sessionStorage.removeItem("appUpgrade");
        }
      } catch {
        if (live) setData(undefined);
      } finally {
        if (live) timer = window.setTimeout(load, delay);
      }
    }
    void load();

    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [pending]);

  async function submit(ID: string, Name = "") {
    setPending(true);
    setError("");
    choose("");
    try {
      await request("maintenance", { ID, Name });
      if (ID === "cn-link") sessionStorage.setItem("appUpgrade", Name);
    } catch (e) {
      setError(e instanceof Error ? e.message : "请核对任务状态");
    } finally {
      setPending(false);
    }
  }
  const disabled = pending || !u?.Online || u.Busy;
  function action(id: string, label: string, note: string, target = "") {
    if (choice !== id + target)
      return (
        <button disabled={disabled} onClick={() => choose(id + target)}>
          {label}
        </button>
      );
    return (
      <div className="update-confirm">
        <p>{note}</p>
        <div className="tools">
          <button
            className="primary"
            disabled={disabled}
            onClick={() => void submit(id, target)}
          >
            确认{label}
          </button>
          <button onClick={() => choose("")}>取消</button>
        </div>
      </div>
    );
  }
  const appNewer =
    !!u?.AppLatest &&
    !!u.AppCurrent &&
    u.AppCurrent === data?.AppVersion &&
    u.AppLatest.localeCompare(u.AppCurrent, "en", { numeric: true }) > 0;
  const newer =
    !!u?.Latest &&
    !!data?.Mihomo &&
    u.Latest.localeCompare(data.Mihomo, "en", { numeric: true }) > 0;
  return (
    <section id="updates">
      <header>
        <h2>组件更新</h2>
        <ArrowUpCircle />
      </header>
      <div className="row">
        <div className="grow">
          <b>
            {!data
              ? "正在读取运行版本…"
              : !u?.Online
                ? "宿主机更新助手未连接"
                : u.Busy
                  ? "任务进行中"
                  : "手动更新"}
          </b>
          <p>
            {u?.Online
              ? u.Checked
                ? "上次检查 " + stamp(u.Checked)
                : "点击检查正式版，不会自动安装。"
              : "助手连接后可在这里检查和安装更新。参见部署教程。"}{" "}
          </p>
        </div>
        <button disabled={disabled} onClick={() => void submit("check")}>
          <RefreshCw />
          检查更新
        </button>
      </div>
      {error && (
        <p role="alert" className="bad">
          {error}
        </p>
      )}
      {u?.Message && (
        <p role="status" className={u.Failed ? "bad" : ""}>
          {u.Message}
        </p>
      )}
      {data && u && (
        <>
          <div className="row">
            <div className="grow">
              <b>CN-Link 网关</b>
              <p>
                {data.AppVersion && data.AppVersion !== "dev"
                  ? "运行版本 " + data.AppVersion
                  : "源码构建"}
                {u.AppLatest && " · 最新正式版 " + u.AppLatest}
              </p>
              {u.AppLatest && (
                <p>
                  <a
                    href={
                      "https://github.com/Cian-Jiang/cn-link/releases/tag/" +
                      u.AppLatest
                    }
                    target="_blank"
                    rel="noreferrer"
                  >
                    查看发行说明
                  </a>
                </p>
              )}
              {u.Online &&
                u.AppLatest &&
                (!u.AppCurrent || u.AppCurrent !== data.AppVersion) && (
                  <p>
                    网页升级适用于安装脚本部署的正式版。请核对部署方式和更新助手。
                  </p>
                )}
            </div>
            {appNewer
              ? action(
                  "cn-link",
                  "升级 CN-Link",
                  "升级到 " +
                    u.AppLatest +
                    "，保留原配置。下载后会暂停 VPN、备份数据库并重启网关。启动检查失败将自动回滚。请用原密码重新登录后台。",
                  u.AppLatest,
                )
              : u.AppLatest &&
                u.AppCurrent &&
                u.AppCurrent === data.AppVersion && <span>无需升级</span>}
          </div>
          <div className="row">
            <div className="grow">
              <b>Mihomo 代理内核</b>
              <p>
                运行中版本 {data.Mihomo || "未知"}
                {u.Latest && " · 最新正式版 " + u.Latest}
              </p>
            </div>
            {newer
              ? action(
                  "mihomo",
                  "升级 Mihomo",
                  "安装 " + u.Latest + " 并重启代理，VPN 转发会短暂中断。",
                  u.Latest,
                )
              : u.Latest && data.Mihomo && <span>无需升级</span>}
          </div>
          <div className="row">
            <div className="grow">
              <b>WireGuard {data.WireGuard}</b>
              <p>随 Linux 内核更新 · {data.Linux}</p>
              {u.KernelPackage ? (
                <p>
                  {u.KernelPackage} {u.KernelInstalled}{" "}
                  {u.KernelCandidate && " · 软件源 " + u.KernelCandidate}
                </p>
              ) : (
                <p>
                  {data.Linux.includes("linuxkit")
                    ? "本机由 Docker Desktop 管理，请通过 Docker Desktop 更新。"
                    : "宿主机未启用内核包更新。"}
                </p>
              )}
            </div>
            {u.KernelPackage &&
              u.KernelCandidate &&
              u.KernelCandidate !== u.KernelInstalled &&
              action(
                "kernel",
                "安装内核更新",
                "安装 " +
                  u.KernelPackage +
                  " " +
                  u.KernelCandidate +
                  " 及必要依赖。请先确认有宿主机维护入口。完成后需手动重启宿主机。",
                u.KernelCandidate,
              )}
          </div>
          <div className="row">
            <div className="grow">
              <b>网关系统依赖 · Alpine {data.Alpine}</b>
              <p>{data.Packages.join(" · ")}</p>
            </div>
            {action(
              "packages",
              "更新依赖",
              "更新当前 Alpine 分支的系统包，重建容器。VPN 将短暂中断，网页需要重新登录。",
            )}
          </div>
        </>
      )}
    </section>
  );
}
