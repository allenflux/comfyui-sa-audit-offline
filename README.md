# SA Audit

简体中文 · [English](README.en.md)

## 简介

把文本、图片链接或视频链接提交给配置的审核模型服务，按所选检查项返回报告、通过标记和说明。

**主要功能**

- 支持审核文本、图片链接和视频链接
- 可单独启用广告、联系方式、二维码和外链检查
- 分别输出审核报告、通过标记和说明

<a name="catalog"></a>

[查看参数与接线图](#ports)

## 示例

<details>
<summary>提交内容并查看审核报告</summary>

相关节点　[PanShi 内容审核](#node-1)

![提交内容并查看审核报告](docs-cn/art/workflow.svg)

![PanShi 内容审核 接线图](docs-cn/art/node-001.svg)

</details>

## ComfyUI 工作流

在画布上添加 [PanShi 内容审核](#node-1)。

先填写可访问的审核服务地址和模型名，再提交文本、图片链接或视频链接。根据所选检查项返回的报告和说明，核对通过标记。

<a name="install"></a>

## 安装

先安装 [ComfyUI](https://github.com/Comfy-Org/ComfyUI) 和 `comfy-cli`，将 CLI 指向提供此版本的 Registry。

```bash
comfy node install comfyui-sa-audit-offline@1.0.4 --mode local --no-deps --exit-on-fail
```

`--no-deps` 会跳过依赖安装，运行时使用镜像和包中已有的依赖。重启 ComfyUI 后，双击画布搜索 `PanShi 内容审核`。

参考环境为 Linux x86_64、Python 3.12 和 ComfyUI 0.48.1。

<a name="ports"></a>

## 参数与接线图

<a name="node-1"></a>

<details>
<summary>PanShi 内容审核</summary>

工作流标识 `SAAudit`　·　菜单 `内容审核`

![PanShi 内容审核 · 接线图](docs-cn/art/node-001.svg)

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

</details>

---

[打包说明](PACKAGING.md)

<a name="original"></a>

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
