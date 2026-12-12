# 内容审核 API 对接说明

工作流：`内容审核_api.json`（只有一个审核节点，id 为 `2`）。

**接口与原服务 `POST /v1/audit`（星鉴 sa-audit）一致**：原来发给 sa-audit 的请求体原样填进 `2.request_json`，
成功时结果原样是 sa-audit 的响应体；原服务回错误时工作流失败（对应原服务的非 2xx）。
判定由 sa-audit 原版程序做，归一化、校验、报错文案都是原服务自己的。

## 请求

把请求体 JSON 对象（序列化成字符串）填进 `2.request_json`，其余输入保持示例里的值（`request_json` 非空时节点忽略它们）。
节点不改写请求体：不补默认检查项，`images` / `video` / `checks` 的各种写法与嵌套 `query` 原样交给原服务。

```json
{
  "text": "加微信 abc123",
  "images": ["https://example.com/a.jpg"],
  "video": "https://example.com/v.mp4",
  "checks": {"contact": true, "minor": true, "age_limit": 18}
}
```

| 字段 | 说明 |
| --- | --- |
| `text` | 待审文本 |
| `images` | 图片网址数组（也收 `[{"url": "..."}]`）；原服务自己下载原图 |
| `video` | 视频网址；原服务自己拉流，按场景切换抽最多 6 帧 |
| `checks` | 要查的项，**没传的项不查**：`minor`（未成年性化，配 `age_limit`，10–25，缺省 18）、`qrcode`、`ad`（导流水印）、`blood_violence`、`contact`、`external_link`（配 `link_policy`：`mode` strict/standard/loose、`action`、`whitelist`、`blacklist`） |

`text` / `images` / `video` 至少一个。图片、视频只收网址，网址要能从 ComfyUI 所在 pod 访问到。

不需要的：`Authorization` 令牌（原服务的鉴权由节点内部处理）；对外外壳、异步任务、回调、留痕、对外版本号——
原来在 sa-biz，由网关侧负责。

`2.model_base_url` / `2.model_name` 保持示例里的值：审核模型请求星鉴部署的云端服务 PanShi-Audit0.2-12B（`http://127.0.0.1:8009`），
本地不跑模型、不占显卡。以后换模型服务时改这两项即可。模型服务的 API key 配在 ComfyUI 进程的环境变量 `AUDIT_MODEL_API_KEY` 里，不放进请求。

## 结果

`/history/{prompt_id}` 里 `status.status_str` 为 `success` 时，`outputs["2"].text[0]` 是 JSON 字符串，
即原服务 `POST /v1/audit` 的响应体（原服务回 200）。

同一份报告还写成文件 `output/sa_audit/audit_*.json`，登记在 `outputs["2"].files`：调度器要看到输出文件才会把任务标为完成，
上传后把 `text` 和文件信息一起回调。审核结果仍以 `text[0]` 为准。

响应示例：

```json
{
  "run_id": "4245c80a8d76c35a4aabdca96f4d02fb",
  "decision": "reject",
  "message": "审核不通过（图片问题）：联系方式：WeChat: abc12345 Tel: 13800138000（执行审核项：qrcode、ad、contact；age_limit不生效（minor=false））",
  "labels": ["contact"],
  "branches": [
    {"branch": "image_text", "decision": "reject", "message": "审核不通过（图片问题）：联系方式：WeChat: abc12345 Tel: 13800138000", "labels": ["contact"]}
  ],
  "checks": {"executed": ["qrcode", "ad", "contact"], "age_limit": 0},
  "stats": {"scene": "image", "image_count": 1, "frame_count": 0, "elapsed_ms": 4310, "prompt_tokens": 1830, "completion_tokens": 160},
  "trace": {"model": "PanShi-Audit1.0-27B", "prompt_role": "system", "check_policy": "explicit", "reasons": ["…"], "upstream_messages": ["…"]}
}
```

- `decision`：`pass` / `reject`；`labels`：命中的检查项；`branches`：图文路（`image_text`）、视频路（`video`）各自的结论。
- 某一路失败（图片全部下载失败、抽帧失败、模型调不通）仍是成功响应：`decision` 为 `reject`，带
  `"error": {"code": "branch_failed", "message": "…"}`，对应分支也带 `error`。
- `trace` 是原服务给网关留痕用的，不对外；对外时网关照原来补 `task_id` / `request_id` / `status` / `model_version` / `callback`。

## 错误

出错时**工作流失败**、不写输出文件：`/history/{prompt_id}` 里 `status.status_str` 为 `error`，
`status.messages` 中 `execution_error` 的 `exception_message` 写明原因。

| 情况 | `exception_message` | 对应原服务 |
| --- | --- | --- |
| `request_json` 不是合法 JSON | `request_json 不是合法 JSON：…` | 400 `bad_request` |
| `request_json` 是 JSON 但不是对象（数组、字符串、`null`） | `request_json 要是原版 /v1/audit 的 JSON 对象` | 400 `bad_request` |
| 原服务回非 2xx | `sa-audit 返回 <HTTP 状态>：<原服务的 message>`，如 `sa-audit 返回 400：text / images / video 至少传一个` | 同一 HTTP 状态 |
| 部署问题（没配模型地址、审核进程起不来） | 如 `没有审核模型地址：…` | — |

原服务的非 2xx 有：400 `bad_request`（`text` / `images` / `video` 都没有等）、413 `payload_too_large`（请求体超过 4 MiB）、
504 `timeout`（单次审核超过 290 秒、一个结论都没出来）、500 `internal_error`。
前两行在节点里就拦下，不调原服务。

某一路失败（图片下载失败、抽帧失败、模型调不通）不算错误：原服务仍回 200 的结论，见上文 `branch_failed`。

## 耗时

审核本身的耗时取决于模型服务（ComfyUI 这边只起原版判定程序，不跑模型）。
同一个 ComfyUI 实例一次审一条，图文路与视频路也是先后跑。
