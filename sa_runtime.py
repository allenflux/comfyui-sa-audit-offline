"""sa-audit 原版二进制的进程管理。

判定不在 Python 里重写：bin/sa-audit（sa_vendor/sa-audit 原样编译）在 ComfyUI 进程里按需起成只监听 127.0.0.1 的
子进程，节点照原服务的请求体 POST /v1/audit，响应原样交回。图片、视频只收网址，由原服务自己下载，与线上完全一致。

- 审核模型：连云端模型服务，地址取节点上填的 model_base_url，空着用环境变量 AUDIT_MODEL_BASE_URL；模型名由节点给
  （节点 model_name，空着用环境变量 AUDIT_MODEL_NAME，再空用缺省值）。地址或模型名变了自动重启子进程。其余 AUDIT_MODEL_*
  （含 API key）由子进程继承环境变量，含义同原服务 README。
"""
import atexit
import collections
import json
import logging
import os
import platform
import secrets
import socket
import subprocess
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

PKG_DIR = os.path.dirname(os.path.abspath(__file__))
DEFAULT_BINARY = os.path.join(PKG_DIR, "bin", "sa-audit")

# 原服务单次审核预算 290 秒（internal/server/server.go 的 Budget），到点会回 branch_failed 结论；这里多等一会儿收那个结论
REQUEST_TIMEOUT = 320
STARTUP_TIMEOUT = 15

log = logging.getLogger("sa_audit")

# 只连本机：不走 http_proxy 之类的代理环境变量
_local = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def _free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def _binary_path() -> str:
    binary_override = os.environ.get("SA_AUDIT_BIN", "").strip()
    if binary_override:
        binary = os.path.abspath(os.path.expanduser(binary_override))
        source = "环境变量 SA_AUDIT_BIN 指定的文件"
    else:
        system, machine = platform.system(), platform.machine()
        if system != "Linux" or machine.lower() not in {"x86_64", "amd64"}:
            raise RuntimeError(
                f"[comfyui-sa-audit] 包内 `bin/sa-audit` 仅支持 Linux x86-64，当前为 {system}/{machine}。"
                "请按 README 使用包内 Go 源码提前构建当前平台的程序，再设置 `SA_AUDIT_BIN` 为其绝对路径。"
            )
        binary = DEFAULT_BINARY
        source = "包内默认文件"

    if not os.path.isfile(binary):
        raise RuntimeError(
            f"[comfyui-sa-audit] 找不到 {source} `{binary}`。请完整解压离线包，"
            "或设置 `SA_AUDIT_BIN` 为可运行的 sa-audit 文件路径（例如 `/opt/comfy-tools/sa-audit`）。"
        )
    if not os.access(binary, os.X_OK):
        raise RuntimeError(
            f"[comfyui-sa-audit] {source} `{binary}` 缺少执行权限。"
            "请恢复执行权限（Linux/macOS 可执行 `chmod +x`），或设置 `SA_AUDIT_BIN` 为可执行程序路径。"
        )
    return binary


class _AuditProcess:
    """sa-audit 子进程：第一次用时启动，挂了或换了模型地址时下次用时重启，ComfyUI 退出时停掉。"""

    def __init__(self):
        self._lock = threading.Lock()
        self._proc = None
        self._base = ""
        self._token = ""
        self._config = None
        self._tail = collections.deque(maxlen=30)

    def endpoint(self, model_url: str = "", model_env=None):
        """model_url 是节点上填的模型地址，空着就用环境变量 AUDIT_MODEL_BASE_URL；
        model_env 是额外给子进程的 AUDIT_MODEL_* 设置（模型名）。地址或设置变了就重启子进程。"""
        url = model_url.strip().rstrip("/") or os.environ.get("AUDIT_MODEL_BASE_URL", "").strip().rstrip("/")
        if not url:
            raise RuntimeError(
                "[comfyui-sa-audit] 请填写节点参数 `model_base_url`，或设置环境变量 `AUDIT_MODEL_BASE_URL`。"
                "例如 `http://127.0.0.1:8009`。如果模型服务需要鉴权，同时设置 `AUDIT_MODEL_API_KEY`。"
            )
        try:
            parsed = urllib.parse.urlsplit(url)
            valid = (
                parsed.scheme in {"http", "https"} and parsed.hostname and parsed.port != 0
                and not parsed.query and not parsed.fragment
                and not parsed.path.endswith(("/v1", "/v1/chat/completions"))
            )
        except ValueError:
            valid = False
        if not valid:
            raise RuntimeError(
                "[comfyui-sa-audit] `model_base_url` 或 `AUDIT_MODEL_BASE_URL` 必须是有效的 HTTP(S) 服务根地址，"
                "例如 `http://127.0.0.1:8009`。节点会自动追加 `/v1/chat/completions`。"
            )
        config = (url, tuple(sorted((model_env or {}).items())))
        with self._lock:
            if self._proc is not None and self._proc.poll() is None and self._config != config:
                log.info("审核模型改为 %s，重启 sa-audit", url)
                self._stop_locked()
            if self._proc is None or self._proc.poll() is not None:
                self._start(url, dict(config[1]))
                self._config = config
            return self._base, self._token

    def stop(self):
        with self._lock:
            self._stop_locked()

    def _stop_locked(self):
        proc, self._proc = self._proc, None
        if proc is None or proc.poll() is not None:
            return
        proc.terminate()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()

    def _start(self, model_url: str, model_env: dict):
        binary = _binary_path()
        port = _free_port()
        token = secrets.token_hex(32)
        env = dict(os.environ)
        env.update(model_env)
        env["AUDIT_MODEL_BASE_URL"] = model_url
        env["AUDIT_API_TOKEN"] = token
        env["AUDIT_LISTEN"] = f"127.0.0.1:{port}"

        self._tail.clear()
        try:
            proc = subprocess.Popen(
                [binary], env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT
            )
        except OSError as exc:
            raise RuntimeError(
                f"[comfyui-sa-audit] 无法运行 `{binary}`（{exc.strerror}）。"
                "请检查当前操作系统和架构、执行权限及挂载的 noexec 选项。"
                "可用 `SA_AUDIT_BIN` 指向当前平台可执行的 sa-audit。"
            ) from exc
        threading.Thread(target=self._pump, args=(proc,), name="sa-audit-log", daemon=True).start()

        base = f"http://127.0.0.1:{port}"
        deadline = time.monotonic() + STARTUP_TIMEOUT
        while True:
            if proc.poll() is not None:
                time.sleep(0.2)  # 等日志线程把最后几行收完
                raise RuntimeError(f"sa-audit 启动失败（退出码 {proc.returncode}）：{' | '.join(self._tail)}")
            try:
                with _local.open(base + "/healthz", timeout=1) as r:
                    if r.status == 200:
                        break
            except OSError:
                pass
            if time.monotonic() > deadline:
                proc.kill()
                proc.wait()
                raise RuntimeError(f"sa-audit {STARTUP_TIMEOUT} 秒内没起来：{' | '.join(self._tail)}")
            time.sleep(0.1)

        self._proc, self._base, self._token = proc, base, token
        log.info("sa-audit 已启动：pid=%s %s，审核模型 %s", proc.pid, base, model_url)

    def _pump(self, proc):
        for raw in proc.stdout:
            line = raw.decode("utf-8", "replace").rstrip()
            self._tail.append(line)
            log.info("[sa-audit] %s", line)


_process = _AuditProcess()
atexit.register(_process.stop)


def call(body: dict, model_url: str = "", model_env=None) -> dict:
    """POST /v1/audit。200（含某一路 branch_failed）返回响应体；接口级错误抛 RuntimeError。"""
    base, token = _process.endpoint(model_url, model_env)
    req = urllib.request.Request(
        base + "/v1/audit",
        data=json.dumps(body, ensure_ascii=False).encode("utf-8"),
        headers={"Authorization": "Bearer " + token, "Content-Type": "application/json"},
        method="POST",
    )
    try:
        with _local.open(req, timeout=REQUEST_TIMEOUT) as r:
            result = json.loads(r.read())
    except urllib.error.HTTPError as exc:
        detail = exc.read().decode("utf-8", "replace")
        try:
            detail = json.loads(detail)["error"]["message"]
        except (ValueError, KeyError, TypeError):
            pass
        raise RuntimeError(f"sa-audit 返回 {exc.code}：{detail}") from None

    errors = [result.get("error"), *(branch.get("error") for branch in result.get("branches", []))]
    details = [error.get("message", "") for error in errors if error]
    if any(detail.startswith("401 Unauthorized:") for detail in details):
        log.error("[comfyui-sa-audit] 审核模型服务鉴权失败（HTTP 401）。请设置或更新 `AUDIT_MODEL_API_KEY`，"
                  "将它设为该模型服务的 API 密钥，并重启 ComfyUI。")
    if any(detail.startswith("ffmpeg 不可用:") for detail in details):
        log.error("[comfyui-sa-audit] 视频抽帧缺少离线依赖。请在 ComfyUI 运行环境的 `PATH` 中提供 "
                  "`ffmpeg` 和 `ffprobe`，确认两个命令都可执行后重启 ComfyUI。")
    return result
