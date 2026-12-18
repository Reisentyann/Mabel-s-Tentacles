# Describer Contract（describer-go）

> 本文是描述机（describer-go）的**契约**：调用方可以依赖什么、必须遵守什么。
> 记录的是代码**当前实际行为**（基于 dev `c133a90`），不是设计愿景。
>
> - 字段含义、类型、取值范围 → 以 [`元数据字段说明.md`](../元数据字段说明.md) 为准，本文不重复。
> - 模块概览、扩展步骤 → 见 [`描述机.md`](../模块/描述机.md)。
> - **改契约的顺序：先改本文 → 再改代码 → 再改调用方。**

---

## 1. 职责

仅负责处理一个文件的字段描述：输入文件的字节，输出这个文件的事实字段（`cod-*` / `sp-cod-*`）。

事实字段在三个地方：

| 阶段 | 位置 | 形态 |
|---|---|---|
| 定义 | 各插件源码里的字面量键：`basic/basic.go`、`text/`（注册表在 `text/extractor.go`）、`code/code.go` + `code/gofacts.go`、`image/image.go` + `exif.go` / `png.go` | Go 代码 |
| 内存 | `Result.Attrs`（`describer.go`），经 `MergeResults` 合成一个 `map[string]any` | 扁平键值表，键带完整前缀 |
| 存储 | PostgreSQL `file_metadata.attributes` 列（`database/init.sql:112`，`JSONB NOT NULL DEFAULT '{}'`，GIN 索引 `idx_meta_attrs`） | 一个文件一行，全部字段放在同一个 JSON 对象里 |

描述机本身是纯的：跑一次只在内存里产出字段表，不写文件、不写库、不发网络请求。
写进数据库是调用方做的，而且和 LLM 字段（`llm-*`）、来源适配器字段（`sp-cod-jm-*`）**共用同一个 JSON 对象**。

**要清除描述机的全部产物**：删掉 `attributes` 里 `cod-` 和 `sp-cod-` 开头的键即可（注意 `sp-cod-jm-*` 不是描述机写的，看情况保留）。

**形态**：纯 Go 库，模块路径 `github.com/Reisentyann/Mabel-s-Tentacles/describer-go`。
不提供 HTTP / MCP 接口，不监听端口，不读环境变量。唯一的可执行入口是 `cmd/verify`（测试工具）。

---

## 2. 快速开始

使用以下代码可以处理一个文件（已在本机实测通过）：

```go
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/Reisentyann/Mabel-s-Tentacles/describer-go"
	_ "github.com/Reisentyann/Mabel-s-Tentacles/describer-go/all" // 必须：启用全部插件
)

func main() {
	path := os.Args[1]
	data, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		panic(err)
	}

	// 1. 分析：Head 传全量也行，引擎会自己截到 512B
	results := describer.Analyze(describer.Input{
		Path:  info.Name(),
		Head:  data,
		Full:  data,
		Size:  info.Size(),
		MTime: info.ModTime(),
	}, nil)

	// 2. 合并成一份字段表（这里没有旧数据，传 nil）
	attrs := describer.MergeResults(nil, results, time.Now())

	out, _ := json.MarshalIndent(attrs, "", "  ")
	fmt.Println(string(out))
}
```

`go.mod` 里加一行 `replace` 指向本地仓库，然后 `go mod tidy`：

```
require github.com/Reisentyann/Mabel-s-Tentacles/describer-go v0.0.0
replace github.com/Reisentyann/Mabel-s-Tentacles/describer-go => ../describer-go
```

运行 `go run . describer.go`，输出节选：

```json
{
  "cod-basic-mime": "text/plain; charset=utf-8",
  "cod-basic-textish": true,
  "cod-basic-ver": 4,
  "cod-code-comment-ratio": 0.23,
  "cod-code-declared-symbols": ["safeAnalyze", "Input", "Analyze", "..."],
  ...
}
```

---

## 3. 结构

```
describer-go/
├── describer.go   引擎：Input / Result、插件注册表、Analyze 调度
├── merge.go       MergeResults：把新结果合进旧字段
├── stale.go       IsStale：判断某个家族要不要重新分析
├── primitives.go  共享小工具（保留小数、CJK 判定等）
├── all/           一行 import 启用全部插件
├── basic/         所有文件都跑：mime、是否文本、熵、文件名模式
├── text/          文本文件：行数、语言、标题表格列表、行文指纹
├── code/          源码文件：语言、import、函数数、注释率
├── image/         图片：尺寸、调色板、亮度、EXIF
├── llm/           模型写字段的唯一入口（LLMStore），不参与 Analyze
└── cmd/verify/    测试工具：对一个目录跑分析，输出 JSON 报告
```

---

## 4. 数据流向

### 4.1 事实字段（cod 轨）

```
调用方读盘：前 512B + 文件信息（大小、修改时间）
        │
        ▼
Analyze ──► basic（恒跑：mime、是不是文本）
        │
        ├─ 是文本 ──────────────► text
        ├─ 是文本且是源码扩展名 ──► code      ← 需要全文时才调 Loader 读一次，
        └─ mime 是 image/* ──────► image        截到 5MB，三个插件共享
        │
        ▼
每个家族一个 Result
        │
        ▼
调用方从库里读旧 attributes ──► MergeResults ──► 调用方写回 attributes
```

**MergeResults 是整族替换**：本轮跑了的家族，先删掉它的全部旧键（`cod-<家族>-*`，image 还会删 `sp-cod-exif-*` / `sp-cod-png-*`），再写新键，并刷新 `cod-<家族>-ver`（算法版本）和 `cod-<家族>-at`（分析时间）。
本轮没跑的家族，以及 `llm-*`、`sp-cod-jm-*` 等其他键，原样保留。

**哪些情况家族不会出现在结果里**（旧键保留不动）：插件不适用、插件崩溃、需要全文但读取失败。
跑了但没产出字段的家族仍会出现，合并时把它的旧键清空。

**basic 缺失、崩溃或零产出时，`Analyze` 直接返回空结果**，其他插件一个都不跑，本轮不改任何字段。

**插件产出的 sp 键只收 `SPNamespaces` 声明范围内的**，其余丢弃并打 WARN。

**图片超过 3200 万像素时只读文件头**，只产尺寸类 5 个字段，不解码像素；GIF 帧数只扫描块结构，不解码帧。
这两条防的是“几 MB 的文件声明极大尺寸、解码时内存耗尽、整个服务进程崩溃”。

### 4.2 模型字段（llm 轨）

```
模型提交的字段 ──► LLMStore.Set / Delete（逐键检查，不合规的记入 Rejected）
        │
        ▼
LLMStore.Commit ──► 合进旧 attributes，盖 llm-source / llm-at ──► 调用方写回
```

- `cod-*` / `sp-cod-*` 对模型**只读**，`llm-source` / `llm-at` 只能由系统写。
- 模型能写的只有 6 个 `llm-*` 固定字段（受控词表）和 `sp-llm-*` 自由区。
- 被拒的操作不报错，原因（中文）回传给模型。

### 4.3 什么时候重新分析

描述机不主动重跑，由调用方用 `IsStale` 判断。任一条件成立就要重跑：

1. 没有 `cod-<家族>-ver`（老数据或新插件）；
2. 版本号落后于 `CurrentVersions` 里的当前版本；
3. 文件 checksum 变了；
4. 文件修改时间晚于 `cod-<家族>-at`。

---

## 5. 家族一览

| 家族 | 版本 | 什么文件会跑 | 主要字段 |
|---|---|---|---|
| basic | 4 | 所有文件 | mime、mime-match、textish、executable、entropy、name-pattern、mtime |
| text | 6 | 文本文件 | 62 个 extractor 字段 + partial（被 5MB 截断时为 true） |
| code | 3 | 文本且是 23 种源码扩展名之一 | lang、imports、func-count、comment-ratio、license 等；Go 文件另有 env-vars、declared-symbols |
| image | 5 | mime 以 `image/` 开头 | 30 个固定字段 + v5 视觉字段 8 个（elongation、bg-color、detail-fine/-mid/-coarse、text-ratio、color-field、color-zones）+ EXIF / PNG 文本块（`sp-cod-exif-*` / `sp-cod-png-*`）；超过 3200 万像素只给尺寸类字段（含 elongation） |

---

## 6. 调用方必须遵守

- **必须 import `describer-go/all`**，否则没有任何插件，`Analyze` 返回空结果且**不报错**。
- **`Size` 传真实文件大小**，否则 `cod-text-partial` 不准。
- **要写回数据库时用 `ParseAttrs` 读旧 attributes**，报错就不要写回；`AttrsFromJSON` 只用于只读场景。
- **新插件的 `FamilyVersion` 从 1 开始**，家族名不能和已有家族重复，否则启动时 panic。
- **插件产出的 sp 键必须落在自己的 `SPNamespaces` 里**，否则会被引擎丢弃。
- **“读旧 attributes → MergeResults → 写回”要放在同一把锁里**，描述机不提供锁。
- **模型写字段只能走 `LLMStore`**，不要直接改 `llm-*`。
- 5MB（`MaxFullBytes`）只限制分析，不限制文件大小。管理机缓存上限也引用这个常量，改它会一起变。

---

## 7. 谁在用描述机

| 调用方 | 用到 | 场景 |
|---|---|---|
| 编排机 `mcp-server-go/core/executor.go` | Analyze、MergeResults、ParseAttrs（写回） | 写入文件后立即分析入库 |
| 编排机 `mcp-server-go/core/describe.go` | LLMStore、ParseAttrs（写回） | 模型写 llm 字段 |
| 编排机 `search.go`、`maintenance.go`、`listindexfields` | AttrsFromJSON | 只读（喂索引 / 排序） |
| 管理机 `manager-go/updater.go` | Analyze、MergeResults、IsStale、CurrentVersions、AttrsFromJSON（只读）、ParseAttrs（:220 写回） | 巡检与回填 |
| 管理机 `manager-go/buffer.go` | MaxFullBytes | 缓存上限 |
| 夹具生成器 `test/tools/...domain-text` | Analyze、MergeResults | 测试夹具 |

---

## 8. 变更规则

- 家族加字段、改算法输出、删字段 → 该家族 `FamilyVersion +1`，更新字段字典；存量由管理机自动回填。
- 纯重构、输出不变 → 版本不动。
- 改共享小工具（`primitives.go`）的输出 → 用到它的家族都要 +1。
- 新增家族 → 建子包、`init()` 里注册、`all/all.go` 加一行 import，更新第 5 节。
- 改 `Input` / `Result` 或任何导出函数 → 先改本文，再改第 7 节的全部调用方。

---

## 9. 已知疑点

### 9.1 已在 feature-describer 修复

| 原疑点 | 现在的行为 |
|---|---|
| 图片解码没有像素上限：一张 5MB 的高压缩 PNG 能声明几万×几万像素，解码会分配几 GB 内存，Go 的内存耗尽不能被 recover，**整个服务进程崩溃** | 先 `DecodeConfig` 只读文件头；超过 3200 万像素只给尺寸类字段（width / height / aspect / orientation / megapixels），跳过像素分析 |
| GIF 帧数用 `gif.DecodeAll` 把每一帧都解码进内存，几千个高压缩大帧同样能撑爆内存 | 改为只扫描 GIF 块结构数帧，不解码像素；结构不完整时和以前一样不产出 animated / frames |
| `AttrsFromJSON` 吞掉解析错误；输入是 JSON `null` 时还会返回 nil map，违背“永不返回 nil” | 新增 `ParseAttrs`（返回 error）；`AttrsFromJSON` 保留兼容，解析失败时打 WARN，`null` 也返回空 map |
| 插件产出未在 `SPNamespaces` 声明的 `sp-cod-*` 键，合并时清不掉，永久残留 | 引擎丢弃未声明的 sp 键并打 WARN |
| 版本为 0 的家族永远陈旧 | `Register` 拒绝 `FamilyVersion < 1`，启动时 panic |
| 家族名为空或重复注册时静默双跑 / 被吞 | `Register` 直接 panic |
| `code/code.go` 注释写 `FamilyVersion=2` | 注释已改为当前 3 |

以上改动对正常文件的输出**没有变化**，所以没有升任何家族的 `FamilyVersion`（升版本会触发全库重分析）。
超限图片以前会让进程崩溃、从未成功入库，不存在需要回填的旧数据。

### 9.2 需要调用方配合（已于 2026-12-10 在 feature-describer 上处理）

- **写回路径改用 `ParseAttrs`。** 下面 3 处是“读旧 attributes → 合并 → 写回”，已改用 `ParseAttrs`，解析失败记 ERROR 并中止写回（库内原值不动；损坏行需人工修复，不会自愈）：

  | 位置 | 机器 |
  |---|---|
  | `manager-go/updater.go:220` | 管理机 |
  | `mcp-server-go/core/executor.go:96` | 编排机 |
  | `mcp-server-go/core/describe.go:55` | 编排机 |

  原问题：JSON 损坏时它们会拿空 map 合并写回，库里原有的 `llm-*` 等字段会被覆盖丢失。
  描述机这边只能打 WARN，拦不住调用方写回，所以由调用方在写回前中止。
  尚无专门构造损坏 JSON 走这 3 条路径的测试。
  其余调用点（`updater.go:121/144`、`maintenance.go:44`、`search.go`、`listindexfields`）只读，继续用 `AttrsFromJSON` 即可。

### 9.3 保留现状

1. **basic 缺失、崩溃或零产出时整个文件本轮不更新。** `Analyze` 显式返回空结果，其他插件一个都不跑
   （以前是靠各插件看到零值路由事实后自己跳过，新插件不看路由事实就会误跑）。
   `MergeResults` 不动旧键，所以**不会破坏已有数据**，只是这次没更新；下次 IsStale 判陈旧时会重试。
2. **注册表无锁。** `Register` 只能在 `init()` 里调用，已写进注释。

### 9.4 测试发现、尚未修复（2026-12-10）

补充测试时发现，均在 image 家族。对应测试已写好，**修复前会失败**：
`image/exif_cov_test.go`、`image/png_cov_test.go`。
修复会改变输出，需要 image `FamilyVersion` +1（触发存量图片重分析）。v5 已被 2026-12-18 的视觉字段占用，这批修复应为 5→6；若在 v5 推送部署前一起修，可并入 v5 省一次全库重分析。

| # | 严重度 | 位置 | 问题 | 证据（测试） | 建议改法 |
|---|---|---|---|---|---|
| 1 | 中 | `image/exif.go:26-36` | 拍摄时间口径不一致：有 `DateTimeOriginal` 时 `time.Parse` 按 UTC；回退到 goexif `x.DateTime()` 时按**本机时区**。同一张只有 `DateTime` 的图，在不同时区的机器上 `cod-image-taken-at` 不同，违背确定性 | `TestExifExtractFallbackDateTimeSameZoneAsPrimary`：UTC+8 机器上差 28800 秒 | 回退路径也直接读 `DateTime` 标签，用同一个 `time.Parse` |
| 2 | 中 | `image/png.go:47-48` | iTXt 的语言标签、翻译关键字为空时（这是常见写法）整块被丢弃：`splitNull` 把 `\0` 在第 0 位视为失败 | `TestPNGTextChunksAllKinds`：标准 iTXt `prompt=一只猫` 未产出 | iTXt 后两段允许空字段，只要求关键字非空 |
| 3 | 低 | `image/png.go:34` 等 | 关键字规范化后为空（如全中文“参数”）时键变成 `png-`，`putSP` 只拦 `key==""`，所有此类关键字抢同一个键 | `TestPNGTextChunksEdgeCases/empty_keyword_or_value_skipped`：产出 `png-: v` | 拼前缀前判断 `sanitizeKey` 结果为空就跳过 |
| 4 | 低 | `image/exif.go:58-61` | 长尾里混入 TIFF 内部偏移 `exif-exififdpointer`（如 `86`），无意义 | `TestExifExtractPrimary` 日志 | 把 `ExifIFDPointer`（及 GPS / Interop 指针）加入 skip |

已知限制（记录，暂不算 bug）：

- 压缩的 iTXt（压缩标志=1）不解析，测试按“跳过”断言。
- tEXt / zTXt 按规范当 latin-1 解码。实际有工具往 tEXt 写 UTF-8，这类中文会变乱码（**未实测**，按代码推断）。
- `code` 家族 `funcCount`（覆盖率 36.4%）尚未补测试。
