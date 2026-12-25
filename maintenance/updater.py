"""Host-side CN-Link maintenance worker. No HTTP listener or Docker socket in the web app."""
import argparse
import fcntl
import json
import os
import platform
import re
import subprocess
import threading
import time
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
ACTIONS = ("check", "mihomo", "packages", "kernel")


def run(*args, timeout=90, stdin=None):
    result = subprocess.run(args, input=stdin, text=True, stdout=subprocess.PIPE,
                            timeout=timeout, check=True, cwd=ROOT,
                            env={**os.environ, "LC_ALL": "C", "DEBIAN_FRONTEND": "noninteractive"})
    return result.stdout.strip()


def version(tag):
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", tag):
        raise ValueError("Invalid release tag")
    return tuple(map(int, tag[1:].split(".")))


def latest():
    with urllib.request.urlopen("https://api.github.com/repos/MetaCubeX/mihomo/releases/latest", timeout=15) as r:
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
        self.requests = self.base/"requests"
        self.status = self.base/"status"/"state.json"
        self.requests.mkdir(parents=True, exist_ok=True)
        self.status.parent.mkdir(parents=True, exist_ok=True)
        self.lock = (self.base/"worker.lock").open("a")
        fcntl.flock(self.lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        self.s = json.loads(self.status.read_text()) if self.status.exists() else {}
        if self.s.get("Busy"):
            self.s.update(Message="上次任务中断，请核对运行版本和服务状态", Failed=True)
        self.s.update(Busy=False, KernelPackage=self.package, Latest="", KernelCandidate="", KernelInstalled="", Checked=0)
        for action in ACTIONS:
            if (self.requests/action).is_dir():
                (self.requests/action).rmdir()
                self.s.update(Message="助手启动前的请求已取消，请重新提交", Failed=True)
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
        self.publish(Latest="", KernelInstalled="", KernelCandidate="", Checked=0)
        try:
            self.publish(Latest=latest())
        except Exception:
            errors.append("无法获取 GitHub 正式版")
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

    def execute(self, action):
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
            for action in ACTIONS:
                path = self.requests/action
                if not path.is_dir():
                    continue
                self.publish(Busy=True, Failed=False, Message="正在检查版本" if action == "check" else "正在准备更新")
                path.rmdir()
                try:
                    self.publish(Message=self.execute(action), Failed=False)
                except ValueError as exc:
                    self.publish(Message=str(exc), Failed=True)
                except Exception as exc:
                    print(type(exc).__name__, flush=True)
                    self.publish(Message="任务失败，请检查宿主机更新助手日志及运行版本", Failed=True)
                finally:
                    self.publish(Busy=False)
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
    os.environ.pop("MIHOMO_VERSION", None)
    Worker(args).serve()
