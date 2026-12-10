# Indexer Contract（indexer-go）

> 本文是索引机（indexer-go）的**契约**：调用方可以依赖什么、必须遵守什么。
> 记录的是代码**当前实际行为**（基于 dev `c133a90`），不是设计愿景。
>
> - 查询语法（agent 怎么写 conditions）→ 见 [`检索契约.md`](../检索契约.md)。
> - 模块概览、演进方向 → 见 [`索引机.md`](../索引机.md)。
> - **改契约的顺序：先改本文 → 再改代码 → 再改调用方。**

---

## 1. 职责

仅负责一件事：**字段条件 → 文件 uuid 集合**。它不认识文件内容（问描述机），也不认识文件位置（问管理机）。

索引数据在两个地方：

| 阶段 | 位置 | 形态 |
|---|---|---|
| 事实源 | PostgreSQL `file_metadata.attributes` 列（`database/init.sql:112`） | 索引的全部数据都来自这里 |
| 内存 | 编排机进程里的一个 `memIndexer` 实例（`mem.go`），由 `mcp-server-go/cmd/server/main.go` 用 `New` 创建 | 每个字段一个桶 + 一份 uuid → attributes 镜像 |

索引**不落盘**，进程退出就没了。启动时从数据库全量重建（`RebuildIndex`），所以它是“可丢可重建的缓存”，数据库才是事实。

**索引哪些字段**：`attributes` 里的所有键（`cod-*`、`llm-*`、`sp-*` 一视同仁），
值为 null、对象、或只含对象的数组（例如 `cod-image-palette`）的不进桶。

**形态**：纯 Go 库，模块路径 `github.com/Reisentyann/Mabel-s-Tentacles/indexer-go`，**零依赖**（连 `common` 都不用）。
它是 sink：谁都能调它，它不调任何人——不读库、不调管理机、不发通知。

---

## 2. 快速开始

使用以下代码可以建索引、查询、删除（已在本机实测通过）：

```go
package main

import (
	"fmt"

	"github.com/Reisentyann/Mabel-s-Tentacles/indexer-go"
)

func main() {
	idx := indexer.New()

	// 1. 喂食：uuid → 这个文件的 attributes 快照
	idx.Update("uuid-a", nil, map[string]any{"cod-text-language": "zh", "cod-text-lines": 120})
	idx.Update("uuid-b", nil, map[string]any{"cod-text-language": "en", "cod-text-lines": 30})
	idx.Update("uuid-c", nil, map[string]any{"cod-text-language": "zh", "cod-text-lines": 8})

	// 2. 查询：中文 且 行数 > 50
	uuids, err := idx.Query(indexer.And(
		indexer.Leaf("cod-text-language", indexer.OpEq, "zh"),
		indexer.Leaf("cod-text-lines", indexer.OpGt, 50),
	))
	fmt.Println(uuids, err) // [uuid-a] <nil>

	// 3. 删除：传 nil 快照 = 整体移除
	idx.Update("uuid-a", nil, nil)
	uuids, _ = idx.Query(indexer.Leaf("cod-text-language", indexer.OpEq, "zh"))
	fmt.Println(uuids) // [uuid-c]
}
```

`go.mod` 只需 `replace` indexer-go 一个模块：

```
require github.com/Reisentyann/Mabel-s-Tentacles/indexer-go v0.0.0
replace github.com/Reisentyann/Mabel-s-Tentacles/indexer-go => ../indexer-go
```

---

## 3. 结构

```
indexer-go/
├── indexer.go   接口 Indexer、Op（8 种比较）、Stats、字段目录 FieldInfo
├── expr.go      查询表达式：Leaf / And / Or / Not，可任意嵌套
├── mem.go       内存实现：Update、Rebuild、Query 求值、读写锁
└── bucket.go    三种桶：enum（等值）、multi（数组）、num（数值有序）
```

---

## 4. 数据流向

### 4.1 写入（喂食）

```
编排机 / 管理机把 attributes 写进数据库
        │
        ▼
Sink.Update(uuid, 新快照) ──► 和索引里该 uuid 的旧快照对比
        │                      ├─ 值变了或键消失 → 从旧桶摘掉
        │                      └─ 新键或值变了 → 挂进新桶
        ▼
镜像整表覆写；新快照为空 = 整体移除
```

**传的必须是完整快照**，不是增量。索引自己和上一次的快照做对比，调用方传的 `old` 参数**被忽略**。

喂食入口一共几条，全部在编排机里收口：

- 写文件、复制文件（`core/executor.go`）
- 模型写 llm 字段（`core/describe.go`）
- 管理机巡检回填（`manager-go/updater.go`，经编排机的 `ManagerIndexSinkBound` 转发）
- 文件删除（`core/maintenance.go`，传 nil）

### 4.2 启动重建

```
服务启动 ──► RebuildIndex：分页读 file_metadata 全表（不含软删）
        │
        ▼
Rebuild ──► 清空全部桶，按全量重新挂载
```

重建失败只打告警，服务照常起，检索降级走 SQL。

### 4.3 查询

```
agent 的 conditions（JSON）
        │  internal/search/conditions.go：ParseConditions
        ▼
Expr 表达式树 ──► Query ──► uuid 列表（升序）
        │
        ▼
编排机凭 uuid 批量取件 → 过滤软删 → 排序分页 → 返回给 agent
```

- `eq` / `in` / `gt` / `lt` / `range` 走桶，很快；`ne` / `exists` / `contains` 和 `Not` 扫镜像。
- **`ne` = 有这个键、但 `eq` 没命中**，值的归一规则和 `eq` 完全相同：数组字段即“不含该元素”，`"3"` 与 `3` 视为相等；值不能当 `eq` 比较值时和 `eq` 一样报错。
- **空表达式返回空集**，不是全集。递归判定：`And` / `Or` 的子项全空、`Not(空)` 都算空。非空组合里的空子项直接跳过，和 SQL 降级（`Leaves()`）口径一致。从没出现过的字段也返回空集，不报错。
- 桶型和 Op 不匹配（比如对文本字段用 `range`）会**报错**，上层降级 SQL。
- SQL 降级只能处理“全是 And 的 eq / in”；含 Or / Not / 范围的查询，索引不可用时直接报错。
- **空集是合法答案**，不会因为没结果就去走 SQL。

### 4.4 字段目录

`Catalog` 返回每个字段的桶型、取值列表（最多 50 个，超出标 `truncated`）或数值范围，
供 `list_index_fields` 工具给 agent 看“能查什么”。

---

## 5. 桶型一览

| 桶型 | 什么值会进 | 支持的 Op |
|---|---|---|
| enum | 字符串、布尔 | eq、in、ne、contains、exists |
| num | 数字（int / float 统一按 float64） | eq、in、gt、lt、range、ne、exists |
| multi | 数组，任一元素命中即整文件命中；后来的标量值当单元素数组 | eq、in、ne、contains、exists |

**桶型由这个字段第一次出现的值决定**，之后不会变，除非重建。`Rebuild` 按 uuid 升序装载，所以同一份数据每次重建建出的桶型相同。

NaN 不进任何桶（会破坏数值桶的有序前提）。数值桶按 (值, uuid) 排序，增删二分定位；`Rebuild` 批量追加后统一排序，复杂度 O(n log n)（4 万文件约 0.06s）。

---

## 6. 调用方必须遵守

- **每次写库之后都要 `Update`**，并且传完整快照；漏掉一条写路径，索引就和数据库不一致，直到下次重启。
- **删除文件要 `Update(uuid, nil, nil)`**，否则已删文件还能被搜到。
- **同一个字段保持同一种类型**，否则会出现第 9 节第 1 条的问题。
- 全局只有一个实例（`main.go` 里的 `idx`），编排机和管理机共用，不要各建各的。
- 所有方法都加了读写锁，可以并发调用；`Rebuild` 期间查询会等待。

---

## 7. 谁在用索引机

| 调用方 | 用到 | 场景 |
|---|---|---|
| `mcp-server-go/cmd/server/main.go` | New | 创建唯一实例，注入编排机和管理机 |
| 编排机 `core/executor.go`、`describe.go`、`maintenance.go` | Update | 喂食 |
| 编排机 `core/search.go` | Query、Rebuild、Catalog | 检索门面、启动重建、字段目录 |
| 编排机 `internal/search/conditions.go` | Leaf、And、Or、Not | 把 agent 的 JSON 条件转成表达式 |
| 管理机 `manager-go/updater.go` | Update（经编排机转发） | 巡检回填后喂食 |
| 夹具生成器 `test/tools/...domain-text` | New、Update、Query | 测试 |

---

## 8. 变更规则

- 加新 Op → 改 `indexer.go`、对应桶、`conditions.go` 的解析，以及 `检索契约.md`。
- 加新桶型 → 改 `bucket.go` 和 `mem.go` 的建桶逻辑，更新第 5 节。
- 改 `Indexer` 接口 → 先改本文，再同步改编排机的 `Sink` / `IndexSource` 两个小接口（`core/orchestrator.go`）和第 7 节全部调用方。
- 换实现（比如外部化）→ 只要接口不变，调用方不用动。

---

## 9. 已知疑点

### 9.1 已在 feature-indexer 修复（2026-12-10）

回归测试见 `indexer-go/mem_regress_test.go`。

| 原疑点 | 现在的行为 |
|---|---|
| `Rebuild` 耗时随文件数按平方增长：数值桶逐条插入挪位，且去重时线性扫同值段（如全库 `cod-basic-ver=4`）。4 万文件 8.5s | 条目按 (值, uuid) 排序、二分定位；`Rebuild` 追加后统一排序。4 万文件约 0.06s |
| 桶型可能不确定：`Rebuild` 按 map 随机序装载，字段类型混杂时每次重启桶型可能不同 | 按 uuid 升序装载，桶型确定。**字段类型混杂本身仍不推荐**（见第 6 节） |
| 数组字段 `ne` 拿整个数组比较，`tags ne cat` 会圈到含 cat 的文件 | `ne` = 有键且 `eq` 未命中，数组字段即“不含该元素” |
| 数值字段 `ne` 不认数字字符串：同一文件同时满足 `eq "3"` 与 `ne "3"` | 同上，与 `eq` 同一套归一 |
| multi 桶收到标量值静默丢弃 | 当单元素数组挂入 |
| `And(条件, 空)` 走索引得空集、走 SQL 降级得结果 | `IsEmpty` 递归判定，组合里的空子项跳过 |
| NaN 进数值桶会破坏二分、且删不掉；float32 能建数值桶但 enum 桶不认 | NaN 不进桶；float32 可作枚举键 |

**行为变化**：数组字段的 `ne` 结果变了（旧结果是错的）；`ne` 的值不能当 `eq` 比较值时现在报错，以前静默出结果。

### 9.2 仍未处理

1. （原第 1 条“桶型不确定”已修复，见 9.1。）
2. **`Update` 的 `old` 参数是摆设。** 接口要求传 `old`，实现却直接忽略。调用方容易以为“传错 old 会出问题”或者“可以传增量”，建议从接口里去掉或在注释里写明。
3. **漏喂食只能靠重启修复。** 索引没有和数据库对账的机制；`execute_command` 这类绕过写路径的改动要等管理机巡检发现后才补喂，其他漏喂只能等下次重启重建。
4. **内存翻倍。** 桶之外还存了一份完整 attributes 镜像（为了 `ne` / `exists` / `contains` / `Not`）。个人库没问题，库大了要注意。
5. **`Not` 的全集不含空文件。** 补集是在镜像上取的，attributes 为空的文件不在镜像里，所以 `Not(...)` 永远圈不到它们。目前几乎不会有空 attributes 的文件，影响很小。
6. **管理机的 `IndexSink` 只是兼容保留。** `manager-go/manager.go` 注释写着 “retained for source compatibility; indexing is coordinated by core”，实际喂食经编排机转发。管理机契约里需要说清楚这一层。
