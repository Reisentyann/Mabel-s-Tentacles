// 文件：describer-go/describer.go —— 描述引擎本体：Descriptor 接口 + 注册表 + Analyze 编排（basic 恒跑 + 路由 + 共享全量加载）
// 修改：2026-10-14（日期由 fresh-header.ps1 刷新）

// Package describer 是确定性文件描述引擎：字节进、事实出。
// 产出仅允许 cod- 前缀固定字段与 sp-cod- 自由字段，字段字典见仓库
// docs/元数据字段说明.md；模型轨（llm-*）在 llm 子包。
// 本包不做任何 IO（读文件由调用方完成），不做任何语义猜测。
package describer

import (
	"log/slog"
	"strings"
	"time"
)

func safeAnalyze(d Descriptor, in Input, data []byte) (attrs map[string]any, sp map[string]string, panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			attrs = nil
			sp = nil
			slog.Error("describer plugin panicked", "family", d.Family(), "path", in.Path, "panic", r)
		}
	}()
	attrs, sp = d.Analyze(in, data)
	return attrs, sp, false
}

func safeSupports(d Descriptor, path string, head []byte, b Basic) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			ok = false
			slog.Error("describer supports panicked", "family", d.Family(), "path", path, "panic", r)
		}
	}()
	return d.Supports(path, head, b)
}

// 分析预算（字段字典第 7 节）。截断由引擎在 Analyze 入口统一强制执行——
// 调用方传全量也安全，预算不再依赖调用方自觉（T1 写路径曾直传全量 content，
// 超大文件会让 text 插件全量解码切 rune，内存数倍膨胀）。
const (
	// MaxHeadBytes basic 嗅探预算：前 512B（http.DetectContentType 口径）。
	MaxHeadBytes = 512
	// MaxFullBytes 全量分析预算：text/image 全读上限 5MB。
	MaxFullBytes = 5 << 20
)

// Input 描述输入。Head 为前 512B（超长引擎截断）；Full 可为 nil，此时通过 Loader 惰性加载。
type Input struct {
	Path    string    // 文件相对路径（扩展名 / 文件名模式判定用）
	Head    []byte    // 前 512B（basic 嗅探用；超长由引擎截断）
	Full    []byte    // 全量内容；nil 时非 basic 插件经 Loader 获取（超 5MB 由引擎截断）
	Size    int64     // 文件字节数
	MTime   time.Time // 文件系统修改时间
	ExtMime string    // 扩展名推断的 MIME（调用方传入，用于 mime-match 对比）
}

// Loader 惰性全量读取（调用方实现；5MB 截断由引擎统一执行，调用方无需自截）。
// 出错时需要全量的插件被跳过。
type Loader func() ([]byte, error)

// Result 单个插件家族的产物。Attrs 键均已带完整前缀
// （cod-<family>-<字段> 与 sp-cod-<自由字段>）。Attrs 为 nil 表示该家族
// 本轮已跑但零产出（如图片损坏后解码失败）——仍入列，MergeResults 借此
// 整族清除旧键，防陈旧事实残留与 IsStale 反复重触发。
type Result struct {
	Family  string
	Ver     int // 家族算法版本（FamilyVersion()），合并时落 cod-<family>-ver
	Attrs   map[string]any
	SPPurge []string // 本家族负责的 sp-cod- 前缀（整族替换时一并清除旧键）
}

// Basic basic 插件产出的路由事实，供其余插件 Supports 判定。
type Basic struct {
	Mime    string // 魔数嗅探 MIME
	Textish bool   // 是否文本（无 NUL 字节且控制字符占比低）
}

// Descriptor 硬编码描述器。实现方只允许产出本家族封闭字段集
// （键为代码中的字面量，不存在任意键出口）与 SP 自由字段。
type Descriptor interface {
	Family() string
	// FamilyVersion 家族算法版本（字段字典第 10.1 节）：
	// 新增字段 / 改算法输出 / 删字段 → +1；纯重构不改输出 → 不动。
	FamilyVersion() int
	Supports(path string, head []byte, b Basic) bool
	SPNamespaces() []string
	Analyze(in Input, full []byte) (attrs map[string]any, sp map[string]string)
}

var registry []Descriptor

// Register 由各插件 init() 调用完成自注册（见 all/all.go 集中 blank import）。
// 只允许在 init() 中调用（注册表无锁）。以下情况直接 panic，让装配错误在启动时暴露：
//   - 家族名为空或重复（重复注册会让同一家族静默双跑或被吞）；
//   - FamilyVersion < 1（版本为 0 时 MergeResults 不写 -ver，IsStale 会永远判陈旧）。
func Register(d Descriptor) {
	f := d.Family()
	if f == "" {
		panic("describer: empty family name")
	}
	if d.FamilyVersion() < 1 {
		panic("describer: family " + f + " must have FamilyVersion >= 1")
	}
	for _, r := range registry {
		if r.Family() == f {
			panic("describer: duplicate family " + f)
		}
	}
	registry = append(registry, d)
}

// inNamespaces 判断完整键是否落在某个声明的前缀内。
func inNamespaces(key string, namespaces []string) bool {
	for _, ns := range namespaces {
		if strings.HasPrefix(key, ns) {
			return true
		}
	}
	return false
}

// CurrentVersions 返回全部已注册家族的当前算法版本表（family →
// FamilyVersion()），供存量回填方（manager updater 等）做 IsStale 的
// curVer 入参——调用方不再需要硬编码常量表（会随版本升级腐烂，
// 管理机开发交接文档缺口 1 的推荐解法）。
// basic 家族唯一：只认首个注册，与 Analyze 的路由口径一致。
func CurrentVersions() map[string]int {
	out := make(map[string]int, len(registry))
	for _, d := range registry {
		f := d.Family()
		if f == "basic" {
			if _, ok := out[f]; ok {
				continue
			}
		}
		out[f] = d.FamilyVersion()
	}
	return out
}

// Analyze 运行全部命中插件：basic 恒跑并产出路由事实；
// 其余插件共享一次全量加载。返回各家族结果（注册序，确定）。
// 已跑即入列——零产出的家族以空 Attrs 入列，供合并时清除旧键；
// 全量不可得（加载失败）的家族不入列，旧键保留，重跑时机由 IsStale 判定。
func Analyze(in Input, load Loader) []Result {
	// 预算截断（引擎强制，调用方不可绕过）
	if len(in.Head) > MaxHeadBytes {
		in.Head = in.Head[:MaxHeadBytes]
	}

	var results []Result

	// 1) basic 恒跑（路由事实的来源）。家族名唯一由 Register 保证。
	var b Basic
	basicOK := false
	for _, d := range registry {
		if d.Family() != "basic" {
			continue
		}
		attrs, _, panicked := safeAnalyze(d, in, nil)
		if !panicked && len(attrs) > 0 {
			basicOK = true
			results = append(results, Result{Family: "basic", Ver: d.FamilyVersion(), Attrs: attrs})
			if v, ok := attrs["cod-basic-mime"].(string); ok {
				b.Mime = v
			}
			if v, ok := attrs["cod-basic-textish"].(bool); ok {
				b.Textish = v
			}
		}
		break
	}
	// basic 缺失、崩溃或零产出：没有可信的路由事实，本轮整体不产出。
	// 返回空结果时 MergeResults 不动任何旧键，下次 IsStale 判陈旧时重试；
	// 不让其余插件拿零值路由事实去跑（以后不看路由事实的插件也不例外）。
	if !basicOK {
		return nil
	}

	// 2) 其余插件：Supports 路由 + 共享一次全量加载（5MB 截断在加载点统一执行）
	var full []byte
	loaded := false
	needFull := func() ([]byte, bool) {
		if loaded {
			return full, full != nil
		}
		loaded = true
		data := in.Full
		if data == nil && load != nil {
			if d, err := load(); err == nil {
				data = d
			}
		}
		if len(data) > MaxFullBytes {
			data = data[:MaxFullBytes]
		}
		full = data
		return full, full != nil
	}

	for _, d := range registry {
		if d.Family() == "basic" || !safeSupports(d, in.Path, in.Head, b) {
			continue
		}
		data, ok := needFull()
		if !ok {
			continue
		}
		attrs, sp, panicked := safeAnalyze(d, in, data)
		if panicked {
			continue
		}
		// SP 自由字段：引擎统一加 sp-cod- 前缀，插件只给原始键。
		// 只收落在 SPNamespaces 声明内的键：未声明的键合并时清不掉，会永久残留。
		namespaces := d.SPNamespaces()
		for k, v := range sp {
			key := "sp-cod-" + k
			if !inNamespaces(key, namespaces) {
				slog.Warn("describer dropped undeclared sp key", "family", d.Family(), "key", key, "path", in.Path)
				continue
			}
			if attrs == nil {
				attrs = map[string]any{}
			}
			attrs[key] = v
		}
		// 已跑即入列（含零产出）：MergeResults 对空 Attrs 仍整族清旧键，
		// 防"本轮无事实"时旧键残留（如图片损坏后解码失败）
		results = append(results, Result{Family: d.Family(), Ver: d.FamilyVersion(), Attrs: attrs, SPPurge: d.SPNamespaces()})
	}
	return results
}
