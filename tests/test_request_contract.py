"""Transport contract only; no ComfyUI imports or platform binary required."""
import ast
import json
import sys
import types
from pathlib import Path

import pytest


@pytest.fixture
def node(tmp_path, monkeypatch):
    path = Path(__file__).resolve().parents[1] / "nodes.py"
    tree = ast.parse(path.read_text())
    tree.body = [n for n in tree.body if not isinstance(n, ast.ImportFrom)]
    calls = []
    report = {"run_id": "r1", "decision": "reject", "message": "审核结果",
              "checks": {"executed": []}, "stats": {}, "trace": {},
              "error": {"code": "branch_failed", "message": "模型失败"}}

    def call(body, model_url, model_env):
        calls.append(body)
        return report

    monkeypatch.setitem(sys.modules, "folder_paths", types.SimpleNamespace(get_output_directory=lambda: str(tmp_path)))
    namespace = {"sa_runtime": types.SimpleNamespace(call=call)}
    exec(compile(tree, str(path), "exec"), namespace)
    return namespace["SAAudit"](), calls, report


@pytest.mark.parametrize("body", [
    {"text": "hello", "images": [{"url": "https://example/a.jpg"}], "checks": {}},
    {"query": {"query": {"images": '["https://example/a.jpg"]', "video": ["https://example/v.mp4"],
                          "checks": {"minor": "yes", "age_limit": 30, "future": [1, 2]}}}},
    {"text": "hello"}, {"text": "hello", "checks": None},
])
def test_raw_request_and_response_are_not_rewritten(node, body):
    audit, calls, report = node
    out = audit.run("ignored", True, True, True, True, True, True, 18, "http://model",
                    image_urls="ignored", video_url="ignored", checks_json="invalid legacy field",
                    request_json=json.dumps(body, ensure_ascii=False))
    assert calls == [body]
    assert json.loads(out["ui"]["text"][0]) == report
    assert out["result"] == (out["ui"]["text"][0], False, report["message"])


@pytest.mark.parametrize("request_json", ["[]", "null", '"text"', "{"])
def test_invalid_raw_body_does_not_call_service(node, request_json):
    audit, calls, _ = node
    with pytest.raises(ValueError, match="request_json"):
        audit.run("", False, False, False, False, False, False, 18, "http://model", request_json=request_json)
    assert calls == []


def test_legacy_inputs_keep_working(node):
    audit, calls, _ = node
    audit.run("hello", False, False, False, False, True, False, 18, "http://model",
              image_urls="https://example/a.jpg", checks_json="")
    assert calls == [{"text": "hello", "images": ["https://example/a.jpg"], "checks": {"contact": True}}]


def test_report_has_uploadable_file_for_scheduler_completion(node, tmp_path):
    audit, _, report = node
    paths = []
    for _ in range(2):
        out = audit.run("hello", False, False, False, False, False, False, 18, "http://model")
        # Scheduler discovers output files in every UI array and retains text
        # only after at least one file has been uploaded.
        files = [item for items in out["ui"].values() for item in items
                 if isinstance(item, dict) and item.get("type") == "output"]
        assert len(files) == 1
        item = files[0]
        path = tmp_path / item["subfolder"] / item["filename"]
        assert path.is_relative_to(tmp_path)
        assert json.loads(path.read_text()) == report
        assert path.read_text() == out["ui"]["text"][0]
        paths.append(path)
    assert paths[0] != paths[1]
