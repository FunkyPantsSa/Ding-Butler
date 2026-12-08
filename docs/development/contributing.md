# 本地开发与贡献指南

## 启动开发环境

使用 Go 1.26、Python 3.11、Node.js 22 和 Make，在仓库根目录执行。首次启动可以使用 SQLite、嵌入式 Redis 和合成流。真实摄像头链路需要 go2rtc 和 ffmpeg，真实分析还需要模型权重。

```bash
python3 -m venv analyzer/.venv
analyzer/.venv/bin/python -m pip install -e './analyzer[dev]'
make init-env
make web-build
make dev-check
make dev
```

已有私有 `.env` 时跳过 `make init-env`。启动后访问 `http://127.0.0.1:8080`。开发 Vue 页面时可以同时执行 `npm --prefix web run dev`，Vite 会把 `/api` 请求转发到 BFF。进程启动、端口和摄像头接入见[运行手册](../operations/runbook.md)。

## 修改入口与共享实现

| 要改的内容 | 先看这里 |
| --- | --- |
| 浏览器 API、鉴权、事件或媒体代理 | [BFF 路由](../../bff/internal/httpapi/router.go)、[内部 HTTP 地址构造](../../bff/internal/httpapi/upstream_http.go)、[请求诊断](../../bff/internal/httpapi/request_log.go) |
| 检测数据查询、模式或迁移 | [共享检测记录读取](../../bff/internal/store/detection_events.go)、[数据库适配](../../bff/internal/store/database.go)、[共享迁移](../../bff/migrations/001_init.sql) |
| 媒体接入、闭片或存储 | [media HTTP](../../media/internal/httpserver/)、[go2rtc 管理](../../media/internal/go2rtc/)、[录像](../../media/internal/recorder/)、[存储](../../media/internal/storage/) |
| 分析会话、模型或输出格式 | [会话](../../analyzer/analyzer/session.py)、[检测管线](../../analyzer/analyzer/detectors/pipeline.py)、[模型管理](../../analyzer/analyzer/model_manager.py) |
| Web 页面、格式化和 API 封装 | [路由](../../web/src/router/index.ts)、[组件](../../web/src/components/)、[API 客户端](../../web/src/api/)、[显示工具](../../web/src/utils/) |

同一业务链路先查已有实现。直播检测预览、持久化检测和业务告警各有独立语义，修改时用[接口契约](../reference/contracts.md)核对时间、置信度、标定版本和清理约束。

BFF 与 media 共享数据库，但各自维护进程和连接。改表时验证新库初始化、已有 SQLite 升级和 PostgreSQL 路径，并核对两端的读写与清理查询。保留旧字段、空值及任务重试语义。

## 修改契约与生成代码

- HTTP 接口同时核对路由、[OpenAPI](../../api/openapi/bff.yaml)、Web API 类型与现有调用。
- gRPC 优先改 [Protobuf 源文件](../../api/proto/)，随后运行 `make proto`。命令需要 Analyzer 的 `dev` 依赖，以及安装到 `$(go env GOPATH)/bin` 的 `protoc-gen-go` 和 `protoc-gen-go-grpc`。工具版本可对照[生成代码头](../../api/gen/go/media/v1/media.pb.go)。提交时包含相应 Go 和 Python 生成文件。
- 事件负载变更核对 [JSON Schema](../../api/schema/)、Redis 发布者、BFF 消费者和已有客户端。逐服务发布时确认旧数据仍可读取。

## 提交前

运行[测试清单](testing.md)中的相关测试与构建。可用 `make install-hooks` 安装仓库 Git hooks，运行 `make release-check` 扫描工作区可提交文件，运行 `python3 scripts/check_release.py --staged` 扫描暂存内容。保留公开模板和脱敏样例，私有配置、数据、模型和日志保存在仓库外或被忽略的目录。
