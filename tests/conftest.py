"""把节点包按 sa_audit 这个名字加载（目录名带横杠，不能直接 import），审核模型用本地假端点。

真二进制、真 ffmpeg，只把模型换成假的：假模型按 FakeModel.reply 回正文，并记下收到的每个请求体。
Linux x86-64 上直接用 bin/sa-audit；别的平台设 SA_AUDIT_BIN，或本机有 go 时自动编一个本机版。
folder_paths 用替身（节点只用它的输出目录，改到临时目录）。
"""
import http.server
import importlib.util
import json
import os
import platform
import shutil
import subprocess
import sys
import threading
import types

import pytest

PKG_DIR = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


class FakeModel:
    """OpenAI 兼容的假审核模型（按 v6 协议回事实 JSON）。"""

    def __init__(self):
        self.requests = []
        self.headers = []
        self.reply = "{}"  # v6 协议：模型只填事实，空对象 = 什么都没看到
        self.status = 200
        handler = self._handler()
        self.httpd = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=self.httpd.serve_forever, daemon=True).start()
        self.url = f"http://127.0.0.1:{self.httpd.server_address[1]}"

    def _handler(self):
        model = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_POST(self):
                body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                model.requests.append(body)
                model.headers.append(dict(self.headers))
                if model.status != 200:
                    payload = {"error": {"message": "fake failure"}}
                else:
                    payload = {
                        "choices": [{"message": {"content": model.reply}}],
                        "usage": {"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110},
                    }
                data = json.dumps(payload, ensure_ascii=False).encode()
                self.send_response(model.status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def log_message(self, *args):
                pass

        return Handler


def _binary(tmp_dir: str) -> str:
    if os.environ.get("SA_AUDIT_BIN"):
        return os.environ["SA_AUDIT_BIN"]
    if sys.platform.startswith("linux") and platform.machine() in ("x86_64", "AMD64"):
        return os.path.join(PKG_DIR, "bin", "sa-audit")
    if shutil.which("go") is None:
        pytest.skip("非 Linux x86-64 又没有 go：设 SA_AUDIT_BIN 指向本机可运行的 sa-audit")
    out = os.path.join(tmp_dir, "sa-audit")
    machine = platform.machine().lower()
    goarch = {"x86_64": "amd64", "aarch64": "arm64"}.get(machine, machine)
    subprocess.run(
        [os.path.join(PKG_DIR, "build_binary.sh"), out], check=True,
        env={**os.environ, "GOOS": sys.platform, "GOARCH": goarch},
    )
    return out


@pytest.fixture(scope="session")
def fake_model():
    return FakeModel()


@pytest.fixture(scope="session")
def binary(tmp_path_factory):
    return _binary(str(tmp_path_factory.mktemp("bin")))


def _install_folder_paths(output_dir: str) -> None:
    fp = types.ModuleType("folder_paths")
    fp.get_output_directory = lambda: output_dir  # 节点每次审核都写报告文件
    sys.modules["folder_paths"] = fp


@pytest.fixture(scope="session")
def pkg(fake_model, binary, tmp_path_factory):
    _install_folder_paths(str(tmp_path_factory.mktemp("output")))
    os.environ["SA_AUDIT_BIN"] = binary
    os.environ["AUDIT_MODEL_BASE_URL"] = fake_model.url
    os.environ["AUDIT_MODEL_MAX_RETRIES"] = "0"
    spec = importlib.util.spec_from_file_location(
        "sa_audit", os.path.join(PKG_DIR, "__init__.py"), submodule_search_locations=[PKG_DIR]
    )
    mod = importlib.util.module_from_spec(spec)
    sys.modules["sa_audit"] = mod
    spec.loader.exec_module(mod)
    assert mod.NODE_CLASS_MAPPINGS, "节点包没注册上，看上面打印的 Import failed"
    yield mod
    sys.modules["sa_audit.sa_runtime"]._process.stop()


@pytest.fixture
def model(fake_model):
    fake_model.requests.clear()
    fake_model.headers.clear()
    fake_model.reply = "{}"
    fake_model.status = 200
    return fake_model
