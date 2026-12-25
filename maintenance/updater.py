"""Host-side CN-Link maintenance worker. No HTTP listener or Docker socket in the web app."""
import argparse
import fcntl
import ipaddress
import json
import os
import platform
import re
import shutil
import subprocess
import threading
import time
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
APP_REPO = "Cian-Jiang/cn-link"
APP_IMAGE = "ghcr.io/cian-jiang/cn-link:"
ACTIONS = ("check", "cn-link", "mihomo", "packages", "kernel")


def run(*args, timeout=90, stdin=None):
    result = subprocess.run(args, input=stdin, text=True, stdout=subprocess.PIPE,
                            timeout=timeout, check=True, cwd=ROOT,
                            env={**os.environ, "LC_ALL": "C", "DEBIAN_FRONTEND": "noninteractive"})
    return result.stdout.strip()


def version(tag):
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", tag):
        raise ValueError("Invalid release tag")
    return tuple(map(int, tag[1:].split(".")))


def latest(repo="MetaCubeX/mihomo"):
    with urllib.request.urlopen(f"https://api.github.com/repos/{repo}/releases/latest", timeout=15) as r:
        release = json.load(r)
    if release["draft"] or release["prerelease"]:
        raise ValueError("Not a stable release")
    tag = release["tag_name"]
    version(tag)
    return tag


def kernel_versions(package):
    installed = run("dpkg-query", "-W", "-f=${db:Status-Status} ${Version}", package)
    if not installed.startswith("installed "):
        raise ValueError("Kernel meta package is not installed")
    candidate = re.search(r"Candidate: (\S+)", run("apt-cache", "policy", package))
    if not candidate or candidate[1] == "(none)":
        raise ValueError("Missing kernel package candidate")
    current = installed.split()[1]
    run("dpkg", "--compare-versions", candidate[1], "ge", current)
    return current, candidate[1]


class Worker:
    def __init__(self, args):
        self.project = args.project
        self.package = args.kernel_package or ""
        self.env = Path(args.env_file).resolve()
        self.dc = ["docker", "compose", "-f", str(ROOT/"compose.yaml"), "-p", args.project, "--env-file", str(self.env)]
        self.base = ROOT/".local"/"updates"/args.project
        self.pending = self.base/"app-pending.json"
        self.web_backup = self.base/"web-previous.env"
        self.backup = self.base/"app-backup"
        self.requests = self.base/"requests"
        self.status = self.base/"status"/"state.json"
        self.requests.mkdir(parents=True, exist_ok=True)
        self.status.parent.mkdir(parents=True, exist_ok=True)
        self.lock = (self.base/"worker.lock").open("a")
        fcntl.flock(self.lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        self.s = json.loads(self.status.read_text()) if self.status.exists() else {}
        if self.s.get("Busy"):
            self.s.update(Message="上次任务中断，请核对运行版本和服务状态", Failed=True)
        self.s.update(Busy=False, AppUpdating=False, AppLatest="", AppCurrent="", KernelPackage=self.package, Latest="", KernelCandidate="", KernelInstalled="", Checked=0)
        self.s.update(WebSupported=(ROOT/"maintenance/access.sh").is_file(), WebChanging=False, WebPlan=None)
        for action in (*ACTIONS, *(p.name for p in self.requests.glob("web-*"))):
            if (self.requests/action).is_dir():
                (self.requests/action).rmdir()
                self.s.update(Message="助手启动前的请求已取消，请重新提交", Failed=True)
        if self.web_backup.exists():
            self.restore_web()
        if self.pending.exists():
            self.recover_app()
            self.s.update(Busy=False, AppUpdating=False)
        self.publish()

    def publish(self, **changes):
        self.s.update(changes)
        tmp = self.status.with_suffix(".tmp")
        tmp.write_text(json.dumps(self.s, ensure_ascii=False))
        tmp.replace(self.status)

    def compose(self, *args, timeout=90):
        return run(*self.dc, *args, timeout=timeout)

    def check(self):
        errors = []
        self.publish(Latest="", AppLatest="", AppCurrent="", KernelInstalled="", KernelCandidate="", Checked=0)
        try:
            self.publish(AppLatest=latest(APP_REPO))
            self.publish(AppCurrent=self.running_app()[0])
        except Exception:
            errors.append("无法检查 CN-Link 正式版或运行镜像")
        try:
            self.publish(Latest=latest())
        except Exception:
            errors.append("无法获取 Mihomo 正式版")
        if self.package:
            try:
                run("apt-get", "-o", "APT::Update::Error-Mode=any", "update", timeout=300)
                installed, candidate = kernel_versions(self.package)
                self.publish(KernelInstalled=installed, KernelCandidate=candidate)
            except Exception:
                errors.append("请检查 APT 软件源及已安装的内核元包")
        self.publish(Checked=int(time.time()))
        if errors:
            raise ValueError("，".join(errors))
        return "检查完成"

    def ready(self):
        for _ in range(30):
            try:
                self.compose("exec", "-T", "cn-link", "wget", "-q", "-T", "3", "-O", "/dev/null",
                             "http://127.0.0.1:8080/ready?gateway=1", timeout=8)
                return
            except (subprocess.SubprocessError, OSError):
                time.sleep(2)
        raise RuntimeError("Gateway not ready")

    def restart(self, service):
        args = ["up", "-d", "--no-build", "--pull", "never", "--force-recreate"]
        if service == "mihomo":
            args.extend(["--no-deps", "mihomo"])
        self.compose(*args, timeout=180)
        self.ready()

    def pin(self, tag):
        version(tag)
        lines = self.env.read_text().splitlines()
        lines = [x for x in lines if not re.match(r"^\s*(export\s+)?MIHOMO_VERSION\s*=", x)]
        tmp = self.env.with_name(self.env.name+".updating")
        with tmp.open("x") as f:
            f.write("\n".join(lines + ["MIHOMO_VERSION="+tag, ""]))
        tmp.replace(self.env)

    def running_app(self):
        cid = self.compose("ps", "-q", "cn-link")
        info = json.loads(run("docker", "inspect", cid))[0]
        image = info["Config"]["Image"]
        if not image.startswith(APP_IMAGE):
            return "", info
        tag = image.removeprefix(APP_IMAGE)
        version(tag)
        return tag, info

    def write_compose(self, text):
        tmp = ROOT/"compose.yaml.updating"
        tmp.write_text(text)
        tmp.replace(ROOT/"compose.yaml")

    def snapshot(self, saved, restore=False):
        # Read the whole stopped SQLite directory, including any journal.
        # The backup is not mounted into either gateway container.
        command = "test -s /data/gateway.db && cp -a /data/. /backup/"
        if restore:
            command = ("test -s /backup/gateway.db && "
                       "rm -f /data/gateway.db /data/gateway.db-journal /data/gateway.db-wal /data/gateway.db-shm && "
                       "cp -a /backup/. /data/")
        run("docker", "run", "--rm", "--network=none", "--entrypoint", "sh",
            "--mount", f"type=volume,src={saved['volume']},dst=/data"+("" if restore else ",readonly"),
            "--mount", f"type=bind,src={self.backup},dst=/backup"+(",readonly" if restore else ""),
            saved["image"], "-ec", command, timeout=180)

    def recover_app(self):
        saved = json.loads(self.pending.read_text())
        self.publish(Busy=True, AppUpdating=True, Message="正在恢复升级前的 CN-Link 和数据库")
        if saved["snapshot"]:
            self.compose("stop", timeout=120)
            self.snapshot(saved, restore=True)
        self.write_compose(saved["compose"])
        run("docker", "tag", saved["image"], APP_IMAGE+saved["tag"])
        self.restart("cn-link")
        tag, info = self.running_app()
        if tag != saved["tag"] or info["Image"] != saved["image"]:
            raise RuntimeError("Previous image did not start")
        self.pending.unlink()
        self.publish(AppCurrent=tag, Failed=True, Message=f"升级未完成，已恢复 CN-Link {tag} 和原配置")

    def update_app(self):
        tag = self.s["AppLatest"]
        old, info = self.running_app()
        if not old or old != self.s["AppCurrent"] or not tag or version(tag) <= version(old) or latest(APP_REPO) != tag:
            raise ValueError("版本已变化，请重新检查 CN-Link 更新")
        text = (ROOT/"compose.yaml").read_text()
        original = "    image: "+APP_IMAGE+old
        if text.splitlines().count(original) != 1:
            raise ValueError("当前 Compose 不匹配正式版安装配置，未改动服务")
        volume = next((m["Name"] for m in info["Mounts"] if m["Destination"] == "/srv/data" and m["Type"] == "volume"), "")
        if volume != self.project+"_state":
            raise ValueError("无法确认原数据卷，未改动服务")
        self.publish(Message=f"正在下载 CN-Link {tag}，当前服务继续运行")
        run("docker", "pull", APP_IMAGE+tag, timeout=600)
        expected = run("docker", "image", "inspect", "--format", "{{.Id}}", APP_IMAGE+tag)
        if run("docker", "image", "inspect", "--format", '{{index .Config.Labels "org.opencontainers.image.version"}}', APP_IMAGE+tag) != tag:
            raise ValueError("镜像版本与发行版不符，未改动服务")
        run("docker", "tag", info["Image"], self.project+"-cn-link:rollback")
        if self.backup.exists():
            shutil.rmtree(self.backup)
        self.backup.mkdir(mode=0o700)
        saved = dict(compose=text, tag=old, image=info["Image"], volume=volume, snapshot=False)
        def record():
            tmp = self.pending.with_suffix(".tmp")
            tmp.write_text(json.dumps(saved))
            tmp.replace(self.pending)
        record()
        try:
            self.publish(Message="正在停止转发并备份数据库")
            self.compose("stop", timeout=120)
            self.snapshot(saved)
            saved["snapshot"] = True
            record()
            self.write_compose(text.replace(original+"\n", "    image: "+APP_IMAGE+tag+"\n", 1))
            self.publish(Message=f"正在启动 CN-Link {tag} 并检查网关")
            self.restart("cn-link")
            actual, running = self.running_app()
            if actual != tag or running["Image"] != expected:
                raise RuntimeError("Unexpected running gateway")
            self.pending.unlink()
        except Exception:
            try:
                self.recover_app()
            except Exception as exc:
                raise ValueError("自动恢复未完成，已保留备份，请检查宿主机助手日志") from exc
            raise ValueError(self.s["Message"])
        self.publish(AppCurrent=tag)
        return f"CN-Link 已升级至 {tag}，网关已就绪"

    def update_container(self, service):
        cid = self.compose("ps", "-q", service)
        image = run("docker", "inspect", "--format", "{{.Config.Image}}", cid)
        old_id = run("docker", "inspect", "--format", "{{.Image}}", cid)
        if service == "mihomo":
            old = image.removeprefix("metacubex/mihomo:")
            tag = self.s["Latest"]
            if version(tag) <= version(old) or latest() != tag:
                raise ValueError("请重新检查 Mihomo 版本")
            run("docker", "pull", "metacubex/mihomo:"+tag, timeout=600)
            self.pin(tag)
        else:
            if (image.removesuffix(":latest") != self.project+"-cn-link"
                    and not re.fullmatch(r"ghcr.io/cian-jiang/cn-link:v[0-9]+\.[0-9]+\.[0-9]+", image)):
                raise ValueError("网关镜像与项目不匹配")
            run("docker", "build", "--network=default", "--no-cache", "-t", image, "-",
                stdin=f"FROM {image}\nRUN apk upgrade --no-cache\n", timeout=600)
        try:
            self.publish(Message="正在重启并检查 WireGuard 和 Mihomo")
            self.restart(service)
            if service == "mihomo" and self.compose("ps", "--format", "{{.Image}}", "mihomo") != "metacubex/mihomo:"+tag:
                raise RuntimeError("Unexpected running image")
        except Exception:
            self.publish(Message="健康检查未通过，正在还原原版本")
            try:
                if service == "mihomo":
                    self.pin(old)
                else:
                    run("docker", "tag", old_id, image)
                self.restart(service)
            except Exception:
                raise ValueError("还原未确认，请从宿主机检查 Compose 服务")
            raise ValueError("更新未通过检查，已恢复原版本")
        return "更新完成，网关已就绪"

    def web_plan(self, ip, port):
        if not 1 <= port <= 65535:
            raise ValueError("管理端口应为 1–65535")
        fingerprint = ""
        if ip:
            if str(ipaddress.IPv4Address(ip)) != ip:
                raise ValueError("请填写公网 IPv4")
            fingerprint = run("bash", "maintenance/access.sh", "certificate", ip).split("=", 1)[1]
        return dict(IP=ip, Port=port, Fingerprint=fingerprint)

    def restore_web(self):
        self.publish(WebChanging=False, WebPlan=None, WebMessage="正在恢复原管理入口")
        self.write_env(self.web_backup.read_text())
        self.restart("cn-link")
        self.web_backup.unlink()
        self.publish(WebMessage="新入口未通过检查或未及时登录，已恢复原管理入口", WebFailed=True)

    def write_env(self, data):
        tmp = self.env.with_name(self.env.name+".web-tmp")
        with tmp.open("w") as f:
            f.write(data)
        tmp.replace(self.env)

    def change_web(self, action, ip, port):
        if self.pending.exists() or self.web_backup.exists():
            raise ValueError("上次任务尚未恢复，请检查助手日志")
        plan = self.web_plan(ip, port)
        if action == "prepare":
            self.publish(WebPlan=plan, WebMessage="", WebFailed=False)
            return "管理入口已准备好，等待确认"
        if self.s.get("WebPlan") != plan:
            raise ValueError("入口或证书已变化，请重新预览")
        # Only replace the three installer-owned settings. Keep all unrelated
        # lines, in particular the quoted password, verbatim.
        original = self.env.read_text()
        lines = [line for line in original.splitlines()
                 if not re.match(r"^\s*(export\s+)?(WEB_PORT|WEB_PUBLIC_IP|WEB_MAPPING)\s*=", line)]
        lines.extend([f"WEB_PORT={port}", f"WEB_PUBLIC_IP={ip}"])
        if ip:
            lines.append("WEB_MAPPING=0.0.0.0:${WEB_PORT}:8443")
        staged = "\n".join(lines)+"\n"
        confirmation = self.requests/"web-login"
        if confirmation.is_dir():
            confirmation.rmdir()
        tmp = self.web_backup.with_suffix(".tmp")
        tmp.write_text(original)
        tmp.replace(self.web_backup)
        try:
            self.publish(WebChanging=True, WebMessage="正在切换管理入口", WebFailed=False)
            self.write_env(staged)
            self.restart("cn-link")
            target = "8443" if ip else "8080"
            bound = self.compose("port", "cn-link", target)
            if bound != f"{'0.0.0.0' if ip else '127.0.0.1'}:{port}":
                raise RuntimeError("Unexpected web port mapping")
            if ip:
                if "CN_LINK_FIREWALL=0" not in lines:
                    run("bash", "maintenance/access.sh", "open", str(port))
                self.publish(WebMessage="新入口已启动，等待在新地址登录")
                deadline = time.monotonic() + 180
                while not confirmation.is_dir():
                    if time.monotonic() >= deadline:
                        raise TimeoutError("No login at the new address")
                    time.sleep(1)
                confirmation.rmdir()
            self.web_backup.unlink()
        except Exception:
            self.restore_web()
            raise ValueError(self.s["WebMessage"])
        self.publish(WebPlan=None, WebChanging=False, WebMessage="管理入口设置已生效", WebFailed=False)
        return "管理入口设置已生效"

    def execute(self, action):
        match = re.fullmatch(r"web-(prepare|apply)-([0-9.]{0,15})-([0-9]{1,5})", action)
        if match:
            return self.change_web(match[1], match[2], int(match[3]))
        if self.web_backup.exists():
            raise ValueError("管理入口尚未恢复，请检查宿主机助手日志")
        if self.pending.exists():
            raise ValueError("上次升级尚未恢复，请检查宿主机助手日志")
        if action == "cn-link":
            return self.update_app()
        if action == "check":
            return self.check()
        if action in ("packages", "mihomo"):
            return self.update_container("cn-link" if action == "packages" else "mihomo")
        if action != "kernel" or not self.package or not self.s["KernelCandidate"]:
            raise ValueError("未授权内核包或未检查版本")
        old, target = kernel_versions(self.package)
        if (old, target) != (self.s["KernelInstalled"], self.s["KernelCandidate"]):
            raise ValueError("软件源或内核包已变化，请重新检查")
        run("dpkg", "--compare-versions", target, "gt", old)
        run("apt-get", "--no-remove", "-y", "install", "--only-upgrade", self.package+"="+target, timeout=1800)
        installed, _ = kernel_versions(self.package)
        if installed != target:
            raise ValueError("未能确认安装结果，请检查 APT")
        self.publish(KernelInstalled=installed)
        return "内核包已安装，请安排宿主机重启并核对运行内核"

    def serve(self):
        def heartbeat():
            while True:
                time.sleep(4)
                self.status.touch(exist_ok=True)
        threading.Thread(target=heartbeat, daemon=True).start()
        while True:
            for action in (*ACTIONS, *(p.name for p in self.requests.glob("web-*"))):
                path = self.requests/action
                if not path.is_dir():
                    continue
                if action == "web-login":
                    path.rmdir()
                    continue
                web = action.startswith("web-")
                message = "正在检查版本" if action == "check" else "正在准备更新"
                self.publish(Busy=True, AppUpdating=action == "cn-link", Failed=False,
                             Message="正在处理管理入口" if web else message)
                path.rmdir()
                try:
                    self.publish(Message=self.execute(action), Failed=False)
                except ValueError as exc:
                    if web:
                        self.publish(WebMessage=str(exc), WebFailed=True, WebPlan=None)
                    self.publish(Message=str(exc), Failed=True)
                except Exception as exc:
                    if web:
                        self.publish(WebMessage="无法更改管理入口，请检查助手日志、证书和端口", WebFailed=True, WebPlan=None)
                    print(type(exc).__name__, flush=True)
                    self.publish(Message="任务失败，请检查宿主机更新助手日志及运行版本", Failed=True)
                finally:
                    self.publish(Busy=False, AppUpdating=False, WebChanging=False)
            time.sleep(1)


if __name__ == "__main__":
    os.umask(0o077)
    parser = argparse.ArgumentParser()
    parser.add_argument("--project", default="cn-link", type=lambda x: x if re.fullmatch("[a-z0-9][a-z0-9_-]*", x) else parser.error("Invalid project"))
    parser.add_argument("--env-file", default=".env")
    parser.add_argument("--kernel-package", choices=["linux-image-amd64", "linux-image-arm64", "linux-generic", "linux-image-generic", "linux-virtual", "linux-image-virtual", "linux-image-cloud-amd64", "linux-image-cloud-arm64"])
    args = parser.parse_args()
    if args.kernel_package and (platform.system() != "Linux" or os.geteuid() != 0):
        parser.error("Kernel package updates require a Linux host with root privileges")
    for name in ("MIHOMO_VERSION", "WEB_PORT", "WEB_PUBLIC_IP", "WEB_MAPPING"):
        os.environ.pop(name, None)
    Worker(args).serve()
