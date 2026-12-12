# 星鉴 sa-audit 源码来源

`sa-audit/` 源自内部交付的 sa-audit 1.0.0，来源版本为提交 `27c14dabea2638fa4e3c7a718af51cc06af6457d`（2026-10-20）。
离线交付版本调整了 Go 模块路径，移除了内部模型默认地址，并重新编译了 `bin/sa-audit`。`SHA256SUMS` 记录当前交付源码的逐文件校验值，由 `tests/test_vendor.py` 核验。

上游以 main 分支（对方的交付版）为准。

节点包怎么用它：

- `build_binary.sh` 使用 Go 1.26.0 构建 `bin/sa-audit`（linux/amd64 静态二进制）。`-buildvcs=false` 让提交元数据与编译结果无关。节点将程序启动为只监听 127.0.0.1 的子进程，
  照原服务的请求体调 `POST /v1/audit`，响应原样交回；
- 图片、视频使用调用方原始网址，由原服务自己下载、还原或抽帧；不接收 IMAGE/VIDEO 像素或本地路径；
- 可选 `request_json` 将原版请求 JSON 对象完整透传，保留嵌套 `query`、图片兼容形态和检查项；
  留空时沿用节点的分字段输入；
- `AUDIT_MODEL_*` 为子进程配置部署好的 OpenAI 兼容模型服务。节点侧的默认模型名为 `PanShi-Audit0.2-12B`，可用 `model_name` 或 `AUDIT_MODEL_NAME` 覆盖。

没用到的：`Dockerfile`（原服务的镜像构建件，留着只为保持原样）；`DEPLOY.md` 只作审核模型服务的部署参考。

## 更新方式

1. 拉取上游新提交，在临时目录导出源码。核对交付授权和本节点已有的 Go 模块路径、缺省配置改动，再更新 `sa_vendor/sa-audit`；
2. 重新生成清单：
   `cd sa_vendor && find sa-audit -type f | LC_ALL=C sort | while IFS= read -r f; do printf '%s  %s\n' "$(shasum -a 256 "$f" | cut -d' ' -f1)" "$f"; done > SHA256SUMS`；
3. 更新来源提交和 `build_binary.sh` 中使用的 Go 版本；
4. `./build_binary.sh` 重编 `bin/sa-audit`（同时刷新 `bin/SHA256SUMS`）；
5. 看对方 `internal/server/config.go`（环境变量）、`server.go`（接口与鉴权）、`view.go`（响应形状）有没有变，`sa_runtime.py` / `nodes.py` 按它们调；
6. 跑 `tests/`。
