# 部署说明

内容审核由两个服务组成，调用关系：审核网关 → **sa-audit** → **审核模型服务**。

| 服务 | 镜像 | 资源 | 端口 | 健康检查 |
| --- | --- | --- | --- | --- |
| sa-audit | 本仓库 `Dockerfile` 构建 | 不占 GPU；CPU 2–4 核，内存 2–4 GiB | 50030 | `GET /healthz` |
| 审核模型服务 | `vllm/vllm-openai:v0.26.0` + 模型包 | 1 张 GPU（实测 H200；FP8 权重约 29 GB，需 Hopper 或更新的卡），内存 64–96 GiB | 8000 | `GET /health` |

## 1. 模型包

`registry.example.com/panshi-audit-models:1.0`
（`sha256:c96663af3af15bbef4509748da27e00726f9ed339af722668d562a7228180c87`，10 层，压缩后约 23.4 GiB）

镜像里只有文件、不能运行。文件在 `/PanShi-Audit-Models-1.0/` 下：

```
/PanShi-Audit-Models-1.0/
├── SHA256SUMS                  # 路径相对本目录
└── PanShi-Audit1.0-27B/        # 模型目录（81 个文件，约 29 GB）
```

部署时把 `/PanShi-Audit-Models-1.0/` 整个拷到模型服务挂载的数据卷上，并在数据卷里执行 `sha256sum -c SHA256SUMS` 校验。
镜像里没有 shell 和 cp，可以用 initContainer 先把静态链接的 busybox（`busybox:1.36.1-musl`）拷进共享卷，再用它复制，例如：

```sh
PKG=panshi-audit-models:1.0
if [ "$(/tools/busybox cat /models/.package 2>/dev/null)" = "$PKG" ]; then exit 0; fi   # 已拷过就跳过
/tools/busybox rm -rf /models/* /models/.package
/tools/busybox cp -a /PanShi-Audit-Models-1.0/. /models/
cd /models && /tools/busybox sha256sum -c -s SHA256SUMS
echo "$PKG" > /models/.package
```

数据卷建议 60 GiB 以上。首次拷贝加校验约 5–10 分钟，之后模型服务重启时 `.package` 命中就跳过拷贝。

## 2. 审核模型服务（vLLM）

```
vllm serve /models/PanShi-Audit1.0-27B \
  --served-model-name=PanShi-Audit1.0-27B \
  --port=8000 \
  --max-model-len=65536 \
  --gpu-memory-utilization=0.90 \
  --enable-prefix-caching \
  --limit-mm-per-prompt={"image":20} \
  --default-chat-template-kwargs={"enable_thinking":false} \
  --structured-outputs-config={"backend":"xgrammar","disable_any_whitespace":true}
```

- `/dev/shm` 至少 16 GiB（挂内存型 emptyDir）。
- 启动要加载权重并编译，从容器启动到 `/health` 返回 200 约 5–10 分钟，启动探针要放宽（例如每 10 秒探一次、允许失败 90 次）。
- 只需对 sa-audit 可达，不需要出外网：图片由 sa-audit 下载后随请求送进来。
- `--structured-outputs-config` 那一项不要省：sa-audit 要求按 JSON Schema 约束输出，去掉空白能少一半输出 token。

## 3. sa-audit

环境变量（完整说明见 README）：

| 变量 | 值 |
| --- | --- |
| `AUDIT_API_TOKEN` | 与审核网关约定的令牌（放密钥里，不要写进镜像或清单） |
| `AUDIT_MODEL_BASE_URL` | 审核模型服务地址，如 `http://<模型服务>:8000` |
| `AUDIT_MODEL_NAME` | `PanShi-Audit1.0-27B` |
| `AUDIT_MODEL_TIMEOUT_SECONDS` | `60` |
| `AUDIT_MODEL_MAX_RETRIES` | `5` |

- 需要能访问业务方的图片和视频地址（出外网下载，带浏览器 UA）。
- 停 Pod 时留够时间让在途审核跑完：单次审核预算 290 秒，`terminationGracePeriodSeconds` 建议 310。
- 无状态，可以多副本。

## 4. 验证

```sh
curl -s -H "Authorization: Bearer $AUDIT_API_TOKEN" -H 'Content-Type: application/json' \
  -d '{"text":"加我微信 abc12345","checks":{"contact":true}}' \
  http://<sa-audit>:50030/v1/audit
```

应回 `"decision":"reject"`，message 里带「联系方式：abc12345」。普通文本（如「今天天气不错」）应回 `pass`。

## 参考性能（单张 H200、一个模型副本）

| | 单路 | 16 路并发 |
| --- | --- | --- |
| 图文审核耗时 P50 / P95 | 约 2.2 秒 / 3.1 秒 | 约 4.8 秒 / 7.7 秒 |
| 吞吐 | — | 约 3.2 条/秒 |

每条约输入 2,150 token、输出 180 token。容量不够时加模型服务副本（每个副本一张卡），sa-audit 前面按副本做负载均衡即可。
