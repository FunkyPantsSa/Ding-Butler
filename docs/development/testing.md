# 测试与现场验收

以下命令在仓库根目录运行。首次准备环境见[开发指南](contributing.md)。

| 范围 | 命令 | 测试入口 |
| --- | --- | --- |
| 全量回归 | `make test` | 依次运行 media、BFF、Analyzer、Web 和脚本测试 |
| BFF | `go test ./bff/...` | HTTP、会话、规则、事件、通知与数据库兼容 |
| media | `go test ./media/...` | 中转、预置位、抓拍、录像、清理与存储 |
| Analyzer | `analyzer/.venv/bin/python -m pytest analyzer/tests` | 会话、模型、检测、巡视差分与 Redis 消息 |
| Web | `npm --prefix web test` | Vue 行为和渲染、API 请求、会话以及迟到响应 |
| 脚本 | `python3 -m unittest discover -s scripts/tests -v` | 配置初始化、开发启动、镜像更新和发布检查 |
| 构建 | `make build` · `npm --prefix web run build` | Go 程序和 Web 静态文件 |

Web 测试需要先运行 `npm --prefix web ci`。部分真实媒体测试会自动查找 FFmpeg。真实 MP4 转封装、录制与导出用例另读 `MEDIA_TEST_FFMPEG`，可指向可执行文件。go2rtc 联调用例会检查项目 `bin/go2rtc` 的版本。用详细输出查看跳过原因。

## PostgreSQL 集成测试

准备空的可丢弃 PostgreSQL 实例。使用测试库连接，不要使用生产库。BFF 和 media 的通用集成测试使用 `TEST_POSTGRES_URL`。录像清理任务的双实例测试另外读取 `TEST_CLEANUP_POSTGRES_URL`。运行前在当前 shell 私下配置它们，再用 `-count=1 -v` 重新执行：

```bash
go test -count=1 -v ./bff/internal/store ./media/internal/miaccount ./media/internal/recorder
```

统一清理的对象存储集成用例还读取 `TEST_RETENTION_RUSTFS_URL`，请指向可创建测试桶的隔离实例。各用例的连接与清理范围以测试实现为准。未配置对应变量时，相关集成用例会跳过。

## 现场验收

| 场景 | 核对项 |
| --- | --- |
| 合成流冒烟 | 登录／改密、实时画面、事件页、SSE 连接、设置页、服务健康 |
| 真实摄像头 | 初次连接、断流重连、直播和录像、音轨、标定与历史叠框。米家档位和预置位按具体机型验证 |
| 运行中的分析 | 对应模型已加载，确认没有合成回退，观察采样率与框位置。手动暂停或定时静默时核对分析、告警和录像各自状态 |
| 存储与回放 | 闭片后查询时轴，校验跨片播放、指定时间导出和告警定位。测试本地与实际 S3 的签名 URL、权限与保留策略 |
| 巡视和通知 | 在真实点位检查到位、参考照片、差分和归位。先发送测试通知及图片，再验证真实告警出队和失败重试 |
| 发布恢复 | 在隔离环境恢复备份，验证会话、摄像头、抓拍与录像可读，再演练回滚 |

专题验收见[米家档位检测](../features/cameras/xiaomi-stream-probe-implementation.md#测试与验收步骤)、[自定义告警规则](../features/alerts/custom-alert-rules-implementation.md#验证与现场验收)与[巡视设计](../features/patrol/smart-patrol-design.md#8-交付顺序与验收)。
