"""节点逻辑：真 sa-audit 二进制 + 假审核模型（conftest.FakeModel，按 v6 协议回事实 JSON）。"""
import base64
import http.server
import io
import json
import os
import secrets
import shutil
import socket
import subprocess
import threading
import time
import urllib.request

import pytest


def _facts(**checks) -> str:
    """v6 模型输出：checks 里每项 (证据, 是否命中)。"""
    return json.dumps({"image_text": "", "checks": {
        name: {"evidence": ev, "hit": hit} for name, (ev, hit) in checks.items()
    }}, ensure_ascii=False)


def _run(text="", minor=False, qrcode=False, ad=False, blood_violence=False, contact=False, external_link=False,
         age_limit=18, model_base_url="", **optional):
    """model_base_url 缺省留空：用 conftest 设的环境变量 AUDIT_MODEL_BASE_URL（假模型）。"""
    from sa_audit import nodes

    return nodes.SAAudit().run(text, minor, qrcode, ad, blood_violence, contact, external_link, age_limit,
                               model_base_url, **optional)


def _report(out) -> dict:
    report = json.loads(out["ui"]["text"][0])
    assert out["result"][0] == out["ui"]["text"][0]
    assert out["result"][1] == (report["decision"] == "pass")
    assert out["result"][2] == report["message"]
    return report


def _messages(request):
    """v6 请求：一条 system（审核项说明）+ 一条 user（图在前、待审文本在后）。"""
    system, user = request["messages"]
    assert system["role"] == "system" and user["role"] == "user"
    return system["content"], user["content"]


def test_text_only(pkg, model):
    model.reply = _facts(contact=("文：abc123", True))
    report = _report(_run(text="加微信 abc123", contact=True))

    (request,) = model.requests
    assert request["model"] == "PanShi-Audit0.2-12B"
    assert request["temperature"] == 0 and request["max_tokens"] == 1536
    schema = request["response_format"]["json_schema"]["schema"]
    assert list(schema["properties"]) == ["image_text", "checks"]
    assert list(schema["properties"]["checks"]["properties"]) == ["contact"]
    system, user = _messages(request)
    assert "## checks.contact：联系方式" in system and "checks.ad" not in system
    assert user == [{"type": "text", "text": "待审文本：\n<<<\n加微信 abc123\n>>>\n按 JSON 格式填写。"}]
    assert report["decision"] == "reject"
    assert report["labels"] == ["contact"]
    assert "联系方式：abc123" in report["message"]
    assert report["checks"]["executed"] == ["contact"]
    assert report["stats"]["scene"] == "text"


def test_only_enabled_checks_are_sent(pkg, model):
    report = _report(_run(text="你好", minor=True, contact=True, age_limit=20))

    system, _ = _messages(model.requests[0])
    assert "联系方式" in system
    # 原服务的 v6 规则：纯文本且文本里没有年龄证据时，未成年那一节不下发给模型
    assert "未成年人" not in system
    assert report["decision"] == "pass"
    assert report["checks"] == {"executed": ["minor", "contact"], "age_limit": 20}


def test_no_checks_no_model_call(pkg, model):
    report = _report(_run(text="你好"))

    assert model.requests == []
    assert report["decision"] == "pass" and report["checks"]["executed"] == []


def test_checks_json_replaces_toggles(pkg, model):
    report = _report(_run(text="你好", contact=True, checks_json='{"ad": true, "age_limit": 30}'))

    assert report["checks"]["executed"] == ["ad"]
    # 原服务的行为原样透出：minor 没开却传了 age_limit → PARAM_IGNORED
    assert [w["code"] for w in report["checks"]["warnings"]] == ["PARAM_IGNORED"]


def test_external_link(pkg, model):
    model.reply = _facts(external_link=("文：abc.com", True))
    report = _report(_run(text="官网 abc.com 见", external_link=True))

    system, _ = _messages(model.requests[0])
    assert "## checks.external_link：外链与导流地址" in system
    assert "检测强度 standard" in system
    assert report["decision"] == "reject" and report["labels"] == ["external_link"]


def _start_service(binary, model_url):
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]
    from sa_audit import nodes

    # 原服务配成与节点同一个模型名（节点把原服务缺省的 27B 换成了云端服务上的名字）
    env = {**os.environ, "AUDIT_API_TOKEN": "t", "AUDIT_LISTEN": f"127.0.0.1:{port}",
           "AUDIT_MODEL_BASE_URL": model_url, "AUDIT_MODEL_MAX_RETRIES": "0", "AUDIT_MODEL_NAME": nodes.DEFAULT_MODEL_NAME}
    proc = subprocess.Popen([binary], env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    base = f"http://127.0.0.1:{port}"
    for _ in range(100):
        try:
            urllib.request.urlopen(base + "/healthz", timeout=1)
            return proc, base
        except OSError:
            time.sleep(0.1)
    proc.kill()
    raise RuntimeError("原服务没起来")


def _serve(data: bytes, mime: str):
    class Handler(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            self.send_response(200)
            self.send_header("Content-Type", mime)
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def log_message(self, *args):
            pass

    httpd = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=httpd.serve_forever, daemon=True).start()
    return httpd, f"http://127.0.0.1:{httpd.server_address[1]}/img/{secrets.token_hex(8)}"


def _jpeg(color, size=(64, 48)) -> bytes:
    from PIL import Image

    buf = io.BytesIO()
    Image.new("RGB", size, color).save(buf, "JPEG", quality=90)
    return buf.getvalue()


def test_image_urls_reach_model_unchanged(pkg, model):
    """image_urls：原服务自己下载，不超 400KB 的原图字节原样（data URL）送进模型。"""
    pics = [_jpeg((220, 20, 20)), _jpeg((20, 20, 220))]
    servers = [_serve(p, "image/jpeg") for p in pics]
    try:
        report = _report(_run(text="看图", ad=True, image_urls="\n".join(url for _, url in servers)))
    finally:
        for httpd, _ in servers:
            httpd.shutdown()

    _, parts = _messages(model.requests[0])
    assert [p["type"] for p in parts] == ["image_url", "image_url", "text"]
    for part, pic in zip(parts, pics):
        head, data = part["image_url"]["url"].split(",", 1)
        assert head == "data:image/jpeg;base64" and base64.b64decode(data) == pic
    assert report["stats"]["scene"] == "image" and report["stats"]["image_count"] == 2


def test_same_as_service(pkg, model, binary):
    """节点 == 原服务收到同一个请求：送模型的请求逐字节相同，结论相同。"""
    model.reply = _facts(qrcode=("图：右下角有二维码", True))
    httpd, url = _serve(_jpeg((30, 160, 90)), "image/jpeg")
    proc, base = _start_service(binary, model.url)
    try:
        out = _report(_run(text="扫码领取", qrcode=True, image_urls=url))
        req = urllib.request.Request(
            base + "/v1/audit", method="POST", headers={"Authorization": "Bearer t"},
            data=json.dumps({"text": "扫码领取", "images": [url], "checks": {"qrcode": True}}).encode(),
        )
        direct = json.loads(urllib.request.urlopen(req, timeout=60).read())
    finally:
        proc.kill()
        httpd.shutdown()

    via_node, via_service = model.requests
    assert via_node == via_service
    for r in (out, direct):
        r.pop("run_id")
        r["stats"].pop("elapsed_ms")
    assert out == direct
    assert out["decision"] == "reject" and out["labels"] == ["qrcode"]


@pytest.fixture(scope="module")
def mp4(tmp_path_factory):
    if shutil.which("ffmpeg") is None:
        pytest.skip("没有 ffmpeg")
    path = str(tmp_path_factory.mktemp("video") / "clip.mp4")
    subprocess.run(
        ["ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=duration=3:size=320x240:rate=10",
         "-pix_fmt", "yuv420p", path], check=True,
    )
    return path


def test_video_url(pkg, model, mp4):
    """video_url：原服务自己拉流、按场景切换抽帧。"""
    model.reply = _facts(blood_violence=("图：画面中央有大片血迹", True))
    with open(mp4, "rb") as f:
        httpd, url = _serve(f.read(), "video/mp4")
    try:
        report = _report(_run(blood_violence=True, video_url=url))
    finally:
        httpd.shutdown()

    _, parts = _messages(model.requests[0])
    frames = [p for p in parts if p["type"] == "image_url"]
    assert 1 <= len(frames) <= 6
    assert all(p["image_url"]["url"].startswith("data:image/jpeg;base64,") for p in frames)
    assert parts[-1]["text"].startswith(f"以上 {len(frames)} 张图是同一段视频按时间顺序抽出的画面。")
    assert report["stats"]["scene"] == "video" and report["stats"]["frame_count"] == len(frames)
    assert report["decision"] == "reject" and report["labels"] == ["blood_violence"]


def test_model_failure_is_branch_failed(pkg, model):
    model.status = 500
    report = _report(_run(text="你好", contact=True))

    assert report["decision"] == "reject"
    assert report["error"]["code"] == "branch_failed"


def test_model_unauthorized_names_the_key_in_log(pkg, model, caplog):
    model.status = 401
    report = _report(_run(text="你好", contact=True))

    assert report["error"]["code"] == "branch_failed"
    assert "AUDIT_MODEL_API_KEY" in caplog.text


def test_nothing_to_audit(pkg, model):
    """接口级错误：原服务回 400，节点报错（工作流失败），报错里带原服务的状态与原文。"""
    with pytest.raises(RuntimeError, match="sa-audit 返回 400：text / images / video 至少传一个"):
        _run(contact=True)


def test_request_json_same_as_service(pkg, model, binary):
    """request_json 原样交给原服务：同一个请求体，节点与直接调原服务的结果、发给模型的请求都相同。"""
    model.reply = _facts(contact=("图：微信号 abc123", True))
    httpd, url = _serve(_jpeg((30, 160, 90)), "image/jpeg")
    body = json.dumps({"text": "加我", "images": [{"url": url}], "checks": {"contact": True, "age_limit": 30}},
                      ensure_ascii=False)
    proc, base = _start_service(binary, model.url)
    try:
        # 节点的其他输入故意填别的，request_json 非空时应被忽略
        out = _report(_run(text="别的文本", qrcode=True, image_urls="http://127.0.0.1:9/x.jpg", request_json=body))
        req = urllib.request.Request(base + "/v1/audit", method="POST", headers={"Authorization": "Bearer t"},
                                     data=body.encode())
        direct = json.loads(urllib.request.urlopen(req, timeout=60).read())
    finally:
        proc.kill()
        httpd.shutdown()

    via_node, via_service = model.requests
    assert via_node == via_service
    for r in (out, direct):
        r.pop("run_id")
        r["stats"].pop("elapsed_ms")
    assert out == direct
    assert out["labels"] == ["contact"] and out["checks"]["warnings"][0]["code"] == "PARAM_IGNORED"


def test_request_json_original_parsing(pkg, model):
    """原服务的解析规则原样生效：嵌套 query 也认；不是 JSON 对象时节点报错。"""
    report = _report(_run(request_json='{"query": {"query": {"text": "你好", "checks": {"contact": true}}}}'))
    assert report["stats"]["scene"] == "text" and report["checks"]["executed"] == ["contact"]

    with pytest.raises(ValueError, match="request_json 不是合法 JSON"):
        _run(request_json="不是 JSON")
    assert len(model.requests) == 1  # 非法请求体在节点里就拦下，不调原服务


def test_model_url_required(pkg, monkeypatch):
    monkeypatch.delenv("AUDIT_MODEL_BASE_URL")
    with pytest.raises(RuntimeError, match="model_base_url"):
        _run(text="你好", contact=True)


def test_model_url_requires_service_root(pkg):
    with pytest.raises(RuntimeError, match="AUDIT_MODEL_BASE_URL"):
        _run(text="你好", contact=True, model_base_url="http://127.0.0.1:8009/v1/chat/completions")


def test_default_binary_platform_and_explicit_override(pkg, monkeypatch, tmp_path):
    from sa_audit import sa_runtime

    monkeypatch.setattr(sa_runtime.platform, "system", lambda: "Linux")
    monkeypatch.setattr(sa_runtime.platform, "machine", lambda: "aarch64")
    monkeypatch.delenv("SA_AUDIT_BIN")
    with pytest.raises(RuntimeError, match="Linux/aarch64.*SA_AUDIT_BIN"):
        sa_runtime._binary_path()

    binary = tmp_path / "sa-audit"
    monkeypatch.setenv("SA_AUDIT_BIN", str(binary))
    with pytest.raises(RuntimeError, match="SA_AUDIT_BIN.*找不到|找不到.*SA_AUDIT_BIN"):
        sa_runtime._binary_path()

    binary.touch()
    binary.chmod(0o644)
    with pytest.raises(RuntimeError, match="SA_AUDIT_BIN.*缺少执行权限"):
        sa_runtime._binary_path()

    binary.chmod(0o755)
    assert sa_runtime._binary_path() == str(binary)


def test_model_url_widget(pkg, model):
    """节点上填的地址优先于环境变量；地址一变就换一个子进程连新地址。"""
    from conftest import FakeModel
    from sa_audit import nodes, sa_runtime

    required = nodes.SAAudit.INPUT_TYPES()["required"]
    assert required["model_base_url"][1]["default"] == os.environ.get("AUDIT_MODEL_BASE_URL", "")
    assert required["model_name"][1]["default"] == "PanShi-Audit0.2-12B"
    other = FakeModel()
    _run(text="一", contact=True, model_base_url=other.url + "/")
    first = sa_runtime._process._proc
    assert len(other.requests) == 1 and model.requests == []
    assert other.requests[0]["model"] == "PanShi-Audit0.2-12B"

    _run(text="二", contact=True)  # 清空 → 回到环境变量里的地址
    assert len(model.requests) == 1 and len(other.requests) == 1
    assert sa_runtime._process._proc.pid != first.pid and first.poll() is not None
    other.httpd.shutdown()


def test_model_name_and_api_key(pkg, model, monkeypatch):
    """模型名：节点上填的优先，清空用环境变量 AUDIT_MODEL_NAME，再空用缺省 PanShi-Audit0.2-12B（换了就重启子进程）；
    API key 只从环境变量 AUDIT_MODEL_API_KEY 取，原服务带成 Bearer。"""
    monkeypatch.setenv("AUDIT_MODEL_NAME", "env-model")
    monkeypatch.setenv("AUDIT_MODEL_API_KEY", "k-test")
    _run(text="一", contact=True, model_name=" new-model ")
    assert model.requests[-1]["model"] == "new-model"
    assert model.headers[-1].get("Authorization") == "Bearer k-test"

    _run(text="二", contact=True)
    assert model.requests[-1]["model"] == "env-model"

    monkeypatch.delenv("AUDIT_MODEL_NAME")
    _run(text="三", contact=True)
    assert model.requests[-1]["model"] == "PanShi-Audit0.2-12B"


def test_restarts_after_crash(pkg, model):
    from sa_audit import sa_runtime

    _run(text="一", contact=True)
    old = sa_runtime._process._proc
    old.kill()
    old.wait()
    report = _report(_run(text="二", contact=True))

    assert sa_runtime._process._proc.pid != old.pid
    assert report["decision"] == "pass"
