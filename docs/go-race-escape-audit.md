# Go 竞态与逃逸分析记录

2026-12-13，在 Windows amd64、Go 1.26.5 上检查 `feature-manager` 的 `29be14b`，保留工作区已有的未跟踪测试。仓库的《管理机优化任务》已记录过管理机竞态测试通过。

| 模块 | `go test -race ./... -count=1` | `go build -gcflags=-m=2 ./...` |
| --- | --- | --- |
| `describer-go` | 图片包有三处断言失败，输出无竞态报告 | 编译成功 |
| `indexer-go` | 通过 | 编译成功 |
| `manager-go` | 通过 | 编译成功 |
| `mcp-server-go` | 通过 | 编译成功 |

## 描述机测试失败

三处失败均来自本地未跟踪测试，使用普通 `go test` 可复现。

- `TestExifExtractFallbackDateTimeSameZoneAsPrimary` 发现 EXIF 回退路径使用本地时区，与主路径的 UTC 相差 8 小时。
- `TestPNGTextChunksAllKinds` 预期的中文 `png-prompt` 字段缺失。
- `TestPNGTextChunksEdgeCases/empty_keyword_or_value_skipped` 发现空关键字被保存成了 `png-`。

## 逃逸分析

编译输出中可见索引机 `keyOf` 的数值转字符串结果、管理机 Windows API 初始化对象、描述机异常日志的参数，以及后端配置对象等逃逸。编译器输出可以定位候选分配点。分配成本需通过 `-benchmem` 或堆分配采样测量，本轮未采集运行数据。

## 复现

在表中的每个 Go 模块目录分别执行。

```powershell
go test -race ./... -count=1
go build -gcflags=-m=2 ./... 2> escape.log
```

在 `describer-go` 目录复现本地图片测试。

```powershell
go test ./image -run 'TestExifExtractFallbackDateTimeSameZoneAsPrimary|TestPNGTextChunksAllKinds|TestPNGTextChunksEdgeCases' -count=1
```

竞态检查覆盖本次测试实际执行的并发路径。仓库中的 PostgreSQL 集成用例另需配置 `MABEL_TEST_DATABASE_URL`，本轮未单独连接测试数据库。
