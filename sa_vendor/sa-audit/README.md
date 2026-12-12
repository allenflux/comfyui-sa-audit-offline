# sa-audit

内容审核服务：文本 / 图片 / 视频进，审核结论出。

由审核网关调用（网关负责对外鉴权、外壳、异步任务与回调、留痕、对外版本号）；本服务负责判定本身：
输入解析、检查项归一、图片下载与还原（XOR / 格式嗅探 / ffmpeg 转码）、视频抽帧、拼请求、调审核模型、
按 v6 协议判定、图文与视频两路归并。

审核模型是单独部署的 OpenAI 兼容服务（vLLM + 模型包 PanShi-Audit-Models），地址由本服务的部署配置
（`AUDIT_MODEL_*`）决定。部署方法见 [DEPLOY.md](DEPLOY.md)。

## 接口

### `POST /v1/audit`

请求头 `Authorization: Bearer <AUDIT_API_TOKEN>`：

```json
{
  "text": "加微信 abc123",
  "images": ["https://example.com/a.jpg"],
  "video": "https://example.com/v.mp4",
  "checks": {"contact": true, "minor": true, "age_limit": 18}
}
```

`text` / `images` / `video` 至少一个。`checks` 要传对象，没传的项不查。可查的项：`minor`（未成年性化，配 `age_limit`）、`qrcode`、`ad`（导流水印）、`blood_violence`、`contact`、`external_link`（配 `link_policy`）。

成功回 200：

```json
{
  "run_id": "4245c80a8d76c35a4aabdca96f4d02fb",
  "decision": "reject",
  "message": "……",
  "labels": ["contact"],
  "branches": [
    {"branch": "image_text", "decision": "reject", "message": "……", "labels": ["contact"]}
  ],
  "checks": {"executed": ["contact", "minor"], "age_limit": 18},
  "stats": {"scene": "mixed", "image_count": 1, "frame_count": 6, "elapsed_ms": 2310, "prompt_tokens": 1830, "completion_tokens": 160},
  "trace": {"model": "PanShi-Audit1.0-27B", "prompt_role": "system", "check_policy": "explicit"}
}
```

- 网关在此基础上补 `task_id` / `request_id` / `status` / `model_version` / `callback` 后对外；`trace` 只给网关留痕，不对外。
- 某一路失败（图片全部拉取失败、抽帧失败、模型调不通）仍回 200，带 `error: {"code": "branch_failed", ...}`，对应分支也带 `error`。
- 接口级错误回非 2xx，体为 `{"error": {"code", "message"}}`：400 `bad_request`、401 `unauthorized`、413 `payload_too_large`、504 `timeout`、500 `internal_error`。
- 单次审核预算 290 秒（网关是 300 秒，留 10 秒保证某一路超时也能回结论）。

### `GET /healthz`

`{"status":"ok","model":"…"}`，不探模型。

## 配置（环境变量）

| 变量 | 缺省 | 说明 |
| --- | --- | --- |
| `AUDIT_API_TOKEN` | 必填 | 调用方带的 Bearer 令牌，与网关里配置的一致 |
| `AUDIT_MODEL_BASE_URL` | 必填 | 审核模型的 OpenAI 兼容端点，如 `http://<模型服务>:8000` |
| `AUDIT_MODEL_NAME` | `PanShi-Audit1.0-27B` | 请求体里的 model，与模型服务的 served-model-name 一致 |
| `AUDIT_MODEL_API_KEY` | 空 | 模型端点要鉴权时填 |
| `AUDIT_MODEL_TIMEOUT_SECONDS` | 60 | 单次模型调用超时（5–600） |
| `AUDIT_MODEL_MAX_RETRIES` | 5 | 模型调用重试次数（0–10，只重试 5xx、429 与网络错误） |
| `AUDIT_LEGACY_CHECK_DEFAULTS` | `false` | 打开后没传的检查项按旧版「四项默认开」处理，只给一致率对照用 |
| `AUDIT_LISTEN` | `:50030` | 监听地址 |

## 开发

```bash
go test ./...                     # 抽帧 / 转码用例要本机有 ffmpeg
go run ./cmd/sa-audit             # 先设好 AUDIT_API_TOKEN、AUDIT_MODEL_BASE_URL
docker build -t sa-audit .        # 构建期会跑 go test
```

## 目录

| 路径 | 内容 |
| --- | --- |
| `cmd/sa-audit` | 入口 |
| `internal/server` | HTTP、配置、响应形状（view.go） |
| `internal/audit` | 编排层：一次审核的两路并行与归并 |
| `internal/audit/plan` | 判定纯逻辑：v6 协议（`v6.go` + `prompts/v6/`）、检查项、文本年龄预筛、解析、归并、模型调用 |
| `internal/urlconvert`、`internal/imagebytes` | 图片下载与还原，产物编成 data URL 直接送模型（模型服务不需要出外网） |
| `internal/frames` | ffmpeg 场景切换抽帧 |
