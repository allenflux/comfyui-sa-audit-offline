# SA Audit

[简体中文](README.md) · English

## About

Submit text or media URLs to a configured moderation service. Return a pass flag, an explanation, and a report for the selected checks.

**Features**

- Review text, image URLs, and video URLs
- Toggle checks for ads, contact details, QR codes, and external links
- Read the report, pass flag, and message separately

<a name="catalog"></a>

[View parameters and wiring diagram](#ports)

## Examples

<details>
<summary>Submit content and review the moderation report</summary>

Nodes · [PanShi 内容审核](#node-1)

![Submit content and review the moderation report (Chinese diagram)](docs-cn/art/workflow.svg)

![PanShi 内容审核 wiring diagram](docs-cn/art/node-001.svg)

</details>

## ComfyUI workflow

Start with [PanShi 内容审核](#node-1).

1. Configure the service endpoint and model.
2. Submit text or a media URL.
3. Select and run the checks.
4. Review the pass flag and report.

<a name="install"></a>

## Installation

Install [ComfyUI](https://github.com/Comfy-Org/ComfyUI) and `comfy-cli`, then configure the CLI to use the registry that hosts this version.

```bash
comfy node install comfyui-sa-audit-offline@1.0.4 --mode local --no-deps --exit-on-fail
```

`--no-deps` skips dependency installation. The package uses the libraries in the image and the bundle. Restart ComfyUI, double-click the canvas and search for `PanShi 内容审核`.

Reference environment · Linux x86_64 · Python 3.12 · ComfyUI 0.48.1

<a name="ports"></a>

## Parameters and wiring

<a name="node-1"></a>

<details>
<summary>PanShi 内容审核</summary>

Workflow ID `SAAudit` · Menu `内容审核`

![PanShi 内容审核 · wiring diagram](docs-cn/art/node-001.svg)

| Direction | Port or parameter | Type | Values or description |
|:---|:---|:---|:---|
| Required | `ad` | `BOOLEAN` | Boolean |
| Required | `age_limit` | `INT` | 10 to 25 |
| Required | `blood_violence` | `BOOLEAN` | Boolean |
| Required | `contact` | `BOOLEAN` | Boolean |
| Required | `external_link` | `BOOLEAN` | Boolean |
| Required | `minor` | `BOOLEAN` | Boolean |
| Required | `model_base_url` | `STRING` | Text |
| Required | `model_name` | `STRING` | Text |
| Required | `qrcode` | `BOOLEAN` | Boolean |
| Required | `text` | `STRING` | Text |
| Optional | `checks_json` | `STRING` | Text |
| Optional | `image_urls` | `STRING` | Text |
| Optional | `request_json` | `STRING` | Text |
| Optional | `video_url` | `STRING` | Text |
| Output 1 | `report` | `STRING` | Text |
| Output 2 | `passed` | `BOOLEAN` | Boolean |
| Output 3 | `message` | `STRING` | Text |

This node can serve as a workflow output.

</details>

---

[Packaging](PACKAGING.md) · [Original documentation](README.md#original)
