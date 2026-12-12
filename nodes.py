"""内容审核节点（输出节点）。

审核结果是原服务 POST /v1/audit 的响应体，JSON 字符串放在
/history/{prompt_id} → outputs["<审核节点 id>"].text[0]，网关按原服务的字段解析即可。
"""
import json
import os
import tempfile

import folder_paths

from . import sa_runtime

CATEGORY = "内容审核"

# 云端审核模型服务的缺省值（星鉴部署的 PanShi-Audit0.2-12B，vLLM，OpenAI 兼容）；换服务时改节点的 model_base_url / model_name。
# sa-audit 自己在地址后面拼 /v1/chat/completions；模型名是请求里的 model（原服务缺省是 PanShi-Audit1.0-27B）
DEFAULT_MODEL_BASE_URL = os.environ.get("AUDIT_MODEL_BASE_URL", "")
DEFAULT_MODEL_NAME = "PanShi-Audit0.2-12B"

# 原服务可查的六项，顺序同原版 plan/checks.go 的 Enabled（响应里 checks.executed 也按这个顺序）
CHECK_ITEMS = (
    ("minor", "未成年：画面里的儿童本人被性化才算（按 age_limit 判年龄）"),
    ("qrcode", "二维码：图里看得到可扫的码"),
    ("ad", "广告：图片上给别的平台导流的水印/角标"),
    ("blood_violence", "血腥暴力：只认画面里的流血伤口、尸体、持械攻击"),
    ("contact", "联系方式：手机号、微信号、QQ、邮箱、社交账号等具体账号"),
    ("external_link", "外链：网址、域名、短链等导流地址；强度与黑白名单用 checks_json 的 link_policy"),
)


def _lines(s: str) -> list:
    return [line.strip() for line in s.splitlines() if line.strip()]


def _checks(toggles: dict, age_limit: int, checks_json: str) -> dict:
    if checks_json.strip():
        try:
            checks = json.loads(checks_json)
        except ValueError as exc:
            raise ValueError(f"checks_json 不是合法 JSON：{exc}") from None
        if not isinstance(checks, dict):
            raise ValueError("checks_json 要是 JSON 对象，如 {\"minor\": true, \"age_limit\": 18}")
        return checks
    # 同原服务：没开的项不传（不传即不查）；age_limit 只在开了 minor 时传，否则原服务会报 PARAM_IGNORED
    checks = {name: True for name, _ in CHECK_ITEMS if toggles[name]}
    if toggles["minor"]:
        checks["age_limit"] = age_limit
    return checks


class SAAudit:
    @classmethod
    def INPUT_TYPES(cls):
        required = {
            "text": ("STRING", {"default": "", "multiline": True, "tooltip": "要审的文本（原接口 text），可空"}),
        }
        for name, label in CHECK_ITEMS:
            required[name] = ("BOOLEAN", {"default": False, "tooltip": f"{label}；不开就不查（同原接口：没传的项不查）"})
        required["age_limit"] = ("INT", {
            "default": 18, "min": 10, "max": 25,
            "tooltip": "未成年判定的年龄阈值，只在开了 minor 时生效（原服务把范围夹在 10–25）",
        })
        required["model_base_url"] = ("STRING", {
            "default": DEFAULT_MODEL_BASE_URL,
            "tooltip": "审核模型服务地址（OpenAI 兼容端点，不带 /v1/chat/completions）；换服务时改这里，清空则用 ComfyUI 进程的环境变量 AUDIT_MODEL_BASE_URL",
        })
        required["model_name"] = ("STRING", {
            "default": DEFAULT_MODEL_NAME,
            "tooltip": "模型服务上的模型名（请求里的 model）；换模型时改这里，清空则用环境变量 AUDIT_MODEL_NAME，再空用缺省值。"
                       "服务的 API key 只从环境变量 AUDIT_MODEL_API_KEY 取，不放工作流",
        })
        return {
            "required": required,
            "optional": {
                "image_urls": ("STRING", {"default": "", "multiline": True, "tooltip": "图片网址，一行一个（同原接口 images）；原服务自己下载原图，与线上完全一致"}),
                "video_url": ("STRING", {"default": "", "tooltip": "视频网址（同原接口 video）；原服务自己拉流、按场景切换抽最多 6 帧，与线上完全一致"}),
                "checks_json": ("STRING", {
                    "default": "", "multiline": True,
                    "tooltip": "非空时整个替换上面的检查项开关，原样作为原接口的 checks 对象（如外链的 link_policy：mode、action、whitelist、blacklist）",
                }),
                "request_json": ("STRING", {
                    "default": "", "multiline": True,
                    "tooltip": "原版 POST /v1/audit 请求 JSON 对象；非空时原样透传，覆盖 text/图片/视频/检查项输入，不覆盖模型配置",
                }),
            },
        }

    RETURN_TYPES = ("STRING", "BOOLEAN", "STRING")
    RETURN_NAMES = ("report", "passed", "message")
    OUTPUT_NODE = True
    FUNCTION = "run"
    CATEGORY = CATEGORY
    DESCRIPTION = "文本 / 图片 / 视频内容审核，判定逻辑就是星鉴 sa-audit 服务本身（原版二进制）；审核模型请求云端模型服务（缺省星鉴部署的 PanShi-Audit0.2-12B），本地不跑模型、不占显卡。"

    def run(self, text, minor, qrcode, ad, blood_violence, contact, external_link, age_limit, model_base_url,
            model_name="", image_urls="", video_url="", checks_json="", request_json=""):
        if request_json.strip():
            try:
                body = json.loads(request_json)
            except ValueError as exc:
                raise ValueError(f"request_json 不是合法 JSON：{exc}") from None
            if not isinstance(body, dict):
                raise ValueError("request_json 要是原版 /v1/audit 的 JSON 对象")
        else:
            toggles = {"minor": minor, "qrcode": qrcode, "ad": ad, "blood_violence": blood_violence,
                       "contact": contact, "external_link": external_link}
            body = {"checks": _checks(toggles, age_limit, checks_json)}
            if text.strip():
                body["text"] = text
            if _lines(image_urls):
                body["images"] = _lines(image_urls)
            if video_url.strip():
                body["video"] = video_url.strip()

        model_name = model_name.strip() or os.environ.get("AUDIT_MODEL_NAME", "").strip() or DEFAULT_MODEL_NAME
        model_env = {"AUDIT_MODEL_NAME": model_name}
        result = sa_runtime.call(body, model_base_url or "", model_env)
        report = json.dumps(result, ensure_ascii=False)
        # Scheduler completes its file-processing stage only when an output
        # file exists. Keep the original text alongside an identical JSON file.
        output_dir = os.path.join(folder_paths.get_output_directory(), "sa_audit")
        os.makedirs(output_dir, exist_ok=True)
        with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", prefix="audit_", suffix=".json",
                                         dir=output_dir, delete=False) as output_file:
            output_file.write(report)
        file_info = {"filename": os.path.basename(output_file.name), "subfolder": "sa_audit", "type": "output"}
        return {"ui": {"text": [report], "files": [file_info]},
                "result": (report, result.get("decision") == "pass", result.get("message", ""))}


NODE_CLASS_MAPPINGS = {"SAAudit": SAAudit}
NODE_DISPLAY_NAME_MAPPINGS = {"SAAudit": "PanShi 内容审核"}
