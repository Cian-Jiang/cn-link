"""Exercise installer and HTTPS recovery in a temporary tree without Docker or networking."""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from maintenance import updater

SOURCE = Path(__file__).resolve().parents[1]
IP = "203.0.113.15"


class DeploymentTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        (self.root/"maintenance").mkdir()
        for name in ("maintenance/access.sh", "maintenance/updater.py", "Dockerfile", "compose.yaml"):
            shutil.copyfile(SOURCE/name, self.root/name)
        root = patch.object(updater, "ROOT", self.root)
        root.start()
        self.addCleanup(root.stop)

    def test_docker_cleanup(self):
        script = (SOURCE/"install.sh").read_text()
        function = script[script.index("install_docker_official()"):script.index("if ! docker compose version")]
        subprocess.run(["bash", "-euc", function + """
            curl() { echo "$4" > path; echo 'exit 0' > "$4"; }
            start_docker() { :; }
            install_docker_official
            source maintenance/access.sh
            test ! -e "$(cat path)"
        """], cwd=self.root, check=True)

    def installer(self, docker):
        script = (SOURCE/"install.sh").read_text()
        script = script.replace("dir=/opt/cn-link", 'dir="$PWD/target"')
        self.assertNotIn("/opt/cn-link", script)
        script = script.replace("$EUID == 0", "1 == 1").replace("/dev/net/tun", "/dev/null")
        script = script.replace("/run/systemd/system", "$PWD/no-systemd")
        mocks = """
uname() { if [[ $1 == -s ]]; then echo Linux; else echo x86_64; fi; }
ss() { :; }
sleep() { :; }
firewall-cmd() { return 1; }
ufw() { if [[ $1 == status ]]; then echo 'Status: active'; else echo "$*" >> rules; fi; }
"""
        (self.root/"install.sh").write_text(mocks + docker + script)
        return ["bash", "install.sh", "--local"], dict(PATH=os.environ["PATH"], CN_LINK_NONINTERACTIVE="1")

    def test_resume_first_install(self):
        cmd, env = self.installer("""
docker() {
  case " $* " in
    *" up "*) touch volume ;;
    *" exec "*) [[ -e ready ]] ;;
    *" down "*) if [[ " $* " == *" -v "* || " $* " == *" --volumes "* ]]; then rm volume; fi ;;
    *" port "*) echo 0.0.0.0:52989 ;;
  esac
}
""")
        failed = subprocess.run(cmd, cwd=self.root, capture_output=True, text=True,
                                env=dict(env, WG_PORT="52989", WEB_PORT="19877", WEB_PUBLIC_IP=IP))
        self.assertIn("首次启动网关未就绪", failed.stderr)
        self.assertIn("请改 .env 的 WG_PORT 后重跑", failed.stderr)
        target = self.root/"target"
        original = (target/".env").read_text()
        self.assertIn("ADMIN_PASSWORD=", original)
        self.assertTrue((target/"volume").exists())
        (target/"ready").touch()
        resumed = subprocess.run(cmd, cwd=self.root, env=dict(env, WG_PORT="52000"), check=True, capture_output=True, text=True)
        self.assertIn("本次传入的 52000 未生效", resumed.stderr)
        self.assertEqual((target/".env").read_text(), original)
        self.assertFalse((target/".install-pending").exists())
        self.assertEqual((target/"rules").read_text().splitlines(), [
            "allow proto udp from 0.0.0.0/0 to any port 52989",
            "allow proto tcp from 0.0.0.0/0 to any port 19877"])

    def existing_install(self):
        # An old gateway that is running. The new one migrates the database and leaves a journal.
        cmd, env = self.installer("""
docker() {
  case " $* " in
    *" run "*)
      [[ ! -e no-backup ]] || return 1
      local script=${!#} src
      src=$(printf '%s\\n' "$@" | sed -n 's/^type=bind,src=\\(.*\\),dst=.*/\\1/p')
      script=${script//\\/data/$PWD/data}
      sh -ec "${script//\\/backup/$src}" ;;
    *" stop "*) echo stop >> log ;;
    *" start "*) echo start >> log ;;
    *" down "*) echo down >> log ;;
    *" up "*)
      if grep -q '^# old' compose.yaml; then echo up-old >> log; return; fi
      echo up-new >> log
      echo migrated > data/gateway.db
      echo stale > data/gateway.db-journal ;;
    *" exec "*) [[ -e healthy ]] || grep -q '^# old' compose.yaml ;;
    *" port "*) echo 0.0.0.0:52989 ;;
  esac
}
""")
        target = self.root/"target"
        (target/"data").mkdir(parents=True)
        (target/".cn-link-install").touch()
        (target/"data/gateway.db").write_text("original")
        (target/".env").write_text("WG_PORT=52989\nWEB_PORT=19877\n")
        (target/"compose.yaml").write_text("# old\n")
        def install():
            result = subprocess.run(cmd, cwd=self.root, env=env, capture_output=True, text=True)
            log = (target/"log").read_text().split()
            (target/"log").unlink()
            return result, log
        return target, install

    def test_failed_upgrade_restores_database(self):
        target, install = self.existing_install()
        env = (target/".env").read_text()
        failed, log = install()
        self.assertIn("已恢复原配置", failed.stderr)
        self.assertEqual(log, ["stop", "up-new", "stop", "up-old"])
        self.assertEqual([p.name for p in (target/"data").iterdir()], ["gateway.db"])
        self.assertEqual((target/"data/gateway.db").read_text(), "original")
        self.assertEqual((target/".env").read_text(), env)
        self.assertEqual(list(target.glob(".upgrade-backup.*")), [])

        (target/"healthy").touch()
        upgraded, log = install()
        self.assertEqual((upgraded.returncode, log), (0, ["stop", "up-new"]), upgraded.stderr)
        self.assertEqual((target/"data/gateway.db").read_text(), "migrated\n")
        self.assertEqual(list(target.glob(".upgrade-backup.*")), [])

    def test_failed_backup_keeps_old_service(self):
        target, install = self.existing_install()
        (target/"no-backup").touch()
        failed, log = install()
        self.assertIn("数据库备份失败，已重新启动原服务", failed.stderr)
        self.assertEqual(log, ["stop", "start"])
        self.assertEqual((target/"compose.yaml").read_text(), "# old\n")
        self.assertEqual(list(target.glob(".upgrade-backup.*")), [])

    def test_stale_install_marker(self):
        for healthy in (False, True):
            with self.subTest(healthy=healthy):
                target, install = self.existing_install()
                (target/".install-pending").touch()
                if healthy:
                    (target/"healthy").touch()
                result, log = install()
                self.assertNotIn("down", log)
                self.assertFalse((target/".install-pending").exists())
                if healthy:
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertIn("port 52989", (target/"rules").read_text())
                else:
                    self.assertEqual(log[-1], "up-old")
                shutil.rmtree(target)

    def worker(self):
        worker = updater.Worker(SimpleNamespace(project="test", kernel_package="", env_file=self.root/".env"))
        self.addCleanup(worker.lock.close)
        return worker

    def test_preview_replaces_wrong_ip_or_wrong_key_only_in_staging(self):
        other = "203.0.113.16"
        for ip in (IP, other):
            updater.run("bash", "maintenance/access.sh", "renew", ip)
        tls = self.root/".local"/"https"/IP
        original = (tls/"server.crt").read_bytes()
        shutil.copyfile(tls.parent/other/"server.key", tls/"server.key")
        for wrong_ip in (False, True):
            if wrong_ip:
                shutil.copyfile(tls.parent/other/"server.crt", tls/"server.crt")
            current = [p.read_bytes() for p in (tls/"server.crt", tls/"server.key")]
            self.assertEqual(updater.run("bash", "maintenance/access.sh", "preview", IP), "staged")
            self.assertEqual([p.read_bytes() for p in (tls/"server.crt", tls/"server.key")], current)
            self.assertNotEqual((tls.parent/"staging"/IP/"server.crt").read_bytes(), original)

    def test_https_preview_and_recovery(self):
        env = self.root/".env"
        env.write_text(f"WEB_PUBLIC_IP={IP}\nWEB_PORT=19877\nCN_LINK_FIREWALL=0\n")
        tls = self.root/".local"/"https"/IP
        tls.mkdir(parents=True)
        subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt",
                        "ec_paramgen_curve:prime256v1", "-nodes", "-days", "1", "-subj", f"/CN={IP}",
                        "-keyout", "server.key", "-out", "server.crt"], cwd=tls, check=True)
        def running():
            return [p.read_bytes() for p in (env, tls/"server.crt", tls/"server.key")]

        original = running()
        worker = self.worker()
        worker.change_web("prepare", IP, 19878)
        self.assertEqual(running(), original)
        with patch.object(worker, "restart", side_effect=[RuntimeError(), None]):
            with self.assertRaisesRegex(ValueError, "已恢复"):
                worker.change_web("apply", IP, 19878)
        self.assertEqual(running(), original)

        worker.change_web("prepare", IP, 19878)
        with patch.object(worker, "restart", side_effect=KeyboardInterrupt), self.assertRaises(KeyboardInterrupt):
            worker.change_web("apply", IP, 19878)
        self.assertNotEqual(running(), original)
        worker.lock.close()
        with patch.object(updater.Worker, "restart"):
            worker = self.worker()
        self.assertEqual(running(), original)

        worker.change_web("prepare", IP, 19878)
        fp = worker.s["WebPlan"]["Fingerprint"]
        with patch.object(worker, "restart", side_effect=lambda _: (worker.requests/"web-login").mkdir()), \
             patch.object(worker, "compose", return_value="0.0.0.0:19878"):
            worker.change_web("apply", IP, 19878)
        self.assertEqual(worker.cert_fingerprint(IP, False), fp)
        self.assertEqual(worker.env_value("WEB_PORT"), "19878")
        worker.change_web("prepare", IP, 19879)
        self.assertEqual(worker.s["WebPlan"]["Fingerprint"], fp)
