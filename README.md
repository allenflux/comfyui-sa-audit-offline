# comfyui-sa-audit-offline

ComfyUI 的 `SAAudit` 节点审核文本、图片和视频。首次执行时，节点启动包内的 `bin/sa-audit`，通过本机回环地址调用审核服务。这个 Go 程序负责输入解析、媒体处理和审核结果归并。ZIP 中的程序是为 Linux x86-64 构建的静态可执行文件，目标机解压即可运行，无需安装 Go。

## 运行配置

| 配置 | 何时需要 | 示例 |
| --- | --- | --- |
| 节点参数 `model_base_url` 或环境变量 `AUDIT_MODEL_BASE_URL` | 必填，优先使用节点参数。填写 OpenAI 兼容服务根地址 | `http://127.0.0.1:8009`。节点会自动追加 `/v1/chat/completions` |
| `AUDIT_MODEL_API_KEY` | 模型服务需要 Bearer 鉴权时设置。收到 HTTP 401 时，ComfyUI 日志会提示检查该变量 | 使用该模型服务签发的密钥 |
| 节点参数 `model_name` 或环境变量 `AUDIT_MODEL_NAME` | 使用配置的模型。清空节点参数后读取环境变量 | 默认 `PanShi-Audit0.2-12B` |
| `SA_AUDIT_BIN` | 替换包内程序或在其他平台运行 | `/opt/comfy-tools/sa-audit` |
| `PATH` 中的 `ffmpeg`、`ffprobe` | 视频抽帧需要两者，部分图片格式转码也会用到 `ffmpeg` | 在目标 ComfyUI 镜像中先运行 `ffmpeg -version` 和 `ffprobe -version` |

图片和视频输入仍需要节点可访问的 URL。在隔离环境中使用同一环境内的模型端点和媒体文件服务。模型权重需由模型服务预先部署，节点包包含审核程序和源码。

## 提前构建与核验

源码位于 `sa_vendor/sa-audit/`。构建包内程序需要 Go 1.26.0 和 `go.sum` 固定的 Go 模块。离线构建需提前缓存工具链和模块。核验当前包内程序可以运行以下命令。

```sh
(cd bin && sha256sum -c SHA256SUMS)
```

`./build_binary.sh` 构建 Linux x86-64 版本并更新校验文件。为其他 Unix 平台构建时，显式指定目标和输出路径，部署时设置 `SA_AUDIT_BIN`。

```sh
GOOS=linux GOARCH=arm64 ./build_binary.sh /tmp/sa-audit-linux-arm64
export SA_AUDIT_BIN=/opt/comfy-tools/sa-audit-linux-arm64
```
