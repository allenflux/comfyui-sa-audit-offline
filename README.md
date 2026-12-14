# sa audit

把文本、图片链接或视频链接提交给配置的审核模型服务，按所选检查项返回报告、通过标记和说明。运行前需要配置可访问的服务地址和模型名。

[节点索引](#catalog)　·　[打包说明](PACKAGING.md)　·　[原版说明](#original)

## 使用示例

```mermaid
flowchart LR
    A["配置模型服务地址与名称"] --> B["提交文本或媒体链接"] --> C["选择审核项并执行"] --> D["检查通过标记与报告"]
    style A fill:#e0f2fe,stroke:#0284c7,color:#0c4a6e
    style B fill:#ede9fe,stroke:#8b5cf6,color:#4c1d95
    style C fill:#ede9fe,stroke:#8b5cf6,color:#4c1d95
    style D fill:#ccfbf1,stroke:#0d9488,color:#134e4a
```

## 安装与定位

接口参考版本 **1.0.4**　·　**1** 个节点　·　部署基线 **Linux x86_64 / Python 3.12 / ComfyUI 0.48.1**

在已配置对应 Registry 的 ComfyUI 环境中，使用以下命令安装指定版本。`--no-deps` 会跳过依赖安装，运行时使用镜像和包内提供的依赖。

```bash
comfy node install comfyui-sa-audit-offline@1.0.4 --mode local --no-deps --exit-on-fail
```

重启 ComfyUI 后，在画布上双击并搜索 **PanShi 内容审核**。导入 API 工作流时，用下表中的 `class_type` 核对节点标识。

<a name="catalog"></a>

## 节点索引

点击节点名查看接线图。蓝色表示必填项，橙色表示可选项，绿色表示输出。`COMBO` 表示下拉选择。端口较多时，图中每组展示前四项，完整顺序见图下方的表格。

| 节点接线图 | 工作流 class_type | 必填 / 可选 | 输出类型 |
|:---|:---|---:|:---|
| [PanShi 内容审核](#node-1) | `SAAudit` | 10 / 4 | `STRING` · `BOOLEAN` |

<a name="node-1"></a>

### PanShi 内容审核

工作流标识 `SAAudit`　·　菜单 `内容审核`

```mermaid
flowchart LR
    N["PanShi 内容审核"]
    A["ad · BOOLEAN<br/>age_limit · INT<br/>blood_violence · BOOLEAN<br/>contact · BOOLEAN<br/>另有 6 项"] -->|必填| N
    B["checks_json · STRING<br/>image_urls · STRING<br/>request_json · STRING<br/>video_url · STRING"] -->|可选| N
    N -->|输出| Z["report · STRING<br/>passed · BOOLEAN<br/>message · STRING"]
    style N fill:#ede9fe,stroke:#8b5cf6,color:#4c1d95
    style A fill:#e0f2fe,stroke:#0284c7,color:#0c4a6e
    style B fill:#fef3c7,stroke:#d97706,color:#78350f
    style Z fill:#ccfbf1,stroke:#0d9488,color:#134e4a
```

| 方向 | 端口或参数 | 数据类型 | 说明或取值 |
|:---|:---|:---|:---|
| 必填 | `ad` | `BOOLEAN` | 布尔值 |
| 必填 | `age_limit` | `INT` | 10 ～ 25 |
| 必填 | `blood_violence` | `BOOLEAN` | 布尔值 |
| 必填 | `contact` | `BOOLEAN` | 布尔值 |
| 必填 | `external_link` | `BOOLEAN` | 布尔值 |
| 必填 | `minor` | `BOOLEAN` | 布尔值 |
| 必填 | `model_base_url` | `STRING` | 文本 |
| 必填 | `model_name` | `STRING` | 文本 |
| 必填 | `qrcode` | `BOOLEAN` | 布尔值 |
| 必填 | `text` | `STRING` | 文本 |
| 可选 | `checks_json` | `STRING` | 文本 |
| 可选 | `image_urls` | `STRING` | 文本 |
| 可选 | `request_json` | `STRING` | 文本 |
| 可选 | `video_url` | `STRING` | 文本 |
| 输出 1 | `report` | `STRING` | 文本 |
| 输出 2 | `passed` | `BOOLEAN` | 布尔值 |
| 输出 3 | `message` | `STRING` | 文本 |

可作为工作流执行终点。

<a name="original"></a>

## 原版说明

<details>
<summary>展开查看原有文档、来源与版本说明</summary>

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


</details>
