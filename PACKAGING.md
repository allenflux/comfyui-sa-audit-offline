# Packaging & Hardening Summary — `comfyui-sa-audit-offline`

| Field | Value |
| --- | --- |
| Package Name | `comfyui-sa-audit-offline` |
| Version | `1.0.2` |
| PublisherId | `thirdparty` |
| Python Files Modified | `0` / `7` |
| OOM Preflight Call Sites Guarded | `0` |
| HuggingFace Calls Hardened (`local_files_only=True`) | `0` |
| Runtime `pip` Calls Neutralized | `0` |
| `torch.cuda.empty_cache()` Guarded | `0` |
| Repository visibility | Private candidate. Vendored implementation came from an internal delivery. |
| Native runtime | `bin/sa-audit` is a CGO-disabled Linux x86-64 Go 1.26.0 executable. The package uses it on first execution. |
| Native artifact verification | `bin/SHA256SUMS` matches the packaged binary and a rebuild using the pinned toolchain. All 99 vendored source hashes match `sa_vendor/SHA256SUMS`. |
| Runtime dependencies | Configured OpenAI-compatible model endpoint, reachable media URLs for image/video inputs, and `ffmpeg`/`ffprobe` on `PATH` for video. |
| Non-Runtime Bloat / Venv Files Stripped | `2` |
| Syntax Check (`compile` all `.py`) | **PASS** (`0` compiled) |
| Registry metadata | License and target-generated `comfy-nodes.json` still need verification. |

## 本轮复核（2026-12-12）

- 记录内置 Go 可执行文件的来源、架构和 SHA-256，执行时报出 SA_AUDIT_BIN、接口和 FFmpeg 配置。
- ZIP 候选版本为 `1.0.2`。包内有目标镜像生成的节点清单。完整工作流、GPU 和 OOM 验收等待实测。
