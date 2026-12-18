// 文件：describer-go/fixtures_test.go —— L2 夹具断言自动化：test/测试规则.md §4 断言表逐行编码 + 全夹具确定性
// 修改：2026-12-07

// L2 夹具端到端：对 test/fixtures/ 真实文件跑完整 Analyze（与 cmd/verify 同口径构造 Input），
// 按 test/测试规则.md §4「断言表」与「内容定位批次附加断言」逐条断言。
// 断言表改动时须同步本文件（反之亦然）。
package describer_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Reisentyann/Mabel-s-Tentacles/common"
	"github.com/Reisentyann/Mabel-s-Tentacles/describer-go"
	_ "github.com/Reisentyann/Mabel-s-Tentacles/describer-go/all"
)

const fixtureRoot = "../test/fixtures"

// fixtureFacts 一个夹具的分析产物：扁平化后的全部键 + 本轮出现的家族集合。
type fixtureFacts struct {
	attrs    map[string]any
	families map[string]bool
}

// analyzeFixture 与 cmd/verify 同口径：ReadLimited(MaxFullBytes)、Head 截到 MaxHeadBytes、
// Path 为相对夹具根的斜杠路径、真实 Size/MTime、不传 ExtMime。
func analyzeFixture(t *testing.T, root, rel string) []describer.Result {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("%s: stat: %v", rel, err)
	}
	full, err := common.ReadLimited(path, describer.MaxFullBytes)
	if err != nil {
		t.Fatalf("%s: read: %v", rel, err)
	}
	head := full
	if len(head) > describer.MaxHeadBytes {
		head = head[:describer.MaxHeadBytes]
	}
	return describer.Analyze(describer.Input{
		Path:  rel,
		Head:  head,
		Full:  full,
		Size:  info.Size(),
		MTime: info.ModTime(),
	}, nil)
}

func flatten(results []describer.Result) fixtureFacts {
	f := fixtureFacts{attrs: map[string]any{}, families: map[string]bool{}}
	for _, r := range results {
		f.families[r.Family] = true
		for k, v := range r.Attrs {
			f.attrs[k] = v
		}
	}
	return f
}

func requireFixtureRoot(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(fixtureRoot); errors.Is(err, fs.ErrNotExist) {
		t.Skipf("夹具目录 %s 不存在，跳过 L2", fixtureRoot)
	}
}

// ---- 值归一化 ----

// toFloat 把任意整数/浮点值转 float64。
func toFloat(v any) (float64, bool) {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(rv.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(rv.Uint()), true
	case reflect.Float32, reflect.Float64:
		return rv.Float(), true
	}
	return 0, false
}

// toStrings 把单个字符串或任意字符串切片统一成 []string（单项时字段可能不是切片）。
func toStrings(v any) ([]string, bool) {
	if s, ok := v.(string); ok {
		return []string{s}, true
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil, false
	}
	out := make([]string, 0, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		s, ok := rv.Index(i).Interface().(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// itemCount 列表项数：切片取长度，单个对象/字符串算 1 项。
func itemCount(v any) int {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		return rv.Len()
	case reflect.Invalid:
		return 0
	}
	return 1
}

// ---- 断言构造器 ----

type check func(t *testing.T, fx string, f fixtureFacts)

func get(t *testing.T, fx string, f fixtureFacts, key string) (any, bool) {
	t.Helper()
	v, ok := f.attrs[key]
	if !ok {
		t.Errorf("%s: 必现键 %s 缺失", fx, key)
	}
	return v, ok
}

// eq 键存在且等于 want（数值按 float64 比较，其余 DeepEqual）。
func eq(key string, want any) check {
	return func(t *testing.T, fx string, f fixtureFacts) {
		t.Helper()
		got, ok := get(t, fx, f, key)
		if !ok {
			return
		}
		if wf, wok := toFloat(want); wok {
			if gf, gok := toFloat(got); gok && gf == wf {
				return
			}
		} else if reflect.DeepEqual(got, want) {
			return
		}
		t.Errorf("%s: %s = %#v (%T), want %#v", fx, key, got, got, want)
	}
}

func cmpNum(key, op string, bound float64, pass func(g float64) bool) check {
	return func(t *testing.T, fx string, f fixtureFacts) {
		t.Helper()
		got, ok := get(t, fx, f, key)
		if !ok {
			return
		}
		g, isNum := toFloat(got)
		if !isNum {
			t.Errorf("%s: %s = %#v (%T)，不是数值", fx, key, got, got)
			return
		}
		if !pass(g) {
			t.Errorf("%s: %s = %v, want %s %v", fx, key, g, op, bound)
		}
	}
}

func gt(key string, b float64) check {
	return cmpNum(key, ">", b, func(g float64) bool { return g > b })
}
func lt(key string, b float64) check {
	return cmpNum(key, "<", b, func(g float64) bool { return g < b })
}

// exists 键存在（值不限）。
func exists(key string) check {
	return func(t *testing.T, fx string, f fixtureFacts) {
		t.Helper()
		get(t, fx, f, key)
	}
}

// nonEmptyStr 键存在且为非空字符串。
func nonEmptyStr(key string) check {
	return func(t *testing.T, fx string, f fixtureFacts) {
		t.Helper()
		got, ok := get(t, fx, f, key)
		if !ok {
			return
		}
		if s, isStr := got.(string); !isStr || strings.TrimSpace(s) == "" {
			t.Errorf("%s: %s = %#v (%T), want 非空字符串", fx, key, got, got)
		}
	}
}

// hasPrefix 键为字符串且以 p 开头。
func hasPrefix(key, p string) check {
	return func(t *testing.T, fx string, f fixtureFacts) {
		t.Helper()
		got, ok := get(t, fx, f, key)
		if !ok {
			return
		}
		if s, isStr := got.(string); !isStr || !strings.HasPrefix(s, p) {
			t.Errorf("%s: %s = %#v, want 以 %q 开头", fx, key, got, p)
		}
	}
}

func listOf(t *testing.T, fx string, f fixtureFacts, key string) ([]string, bool) {
	t.Helper()
	got, ok := get(t, fx, f, key)
	if !ok {
		return nil, false
	}
	l, isList := toStrings(got)
	if !isList {
		t.Errorf("%s: %s = %#v (%T)，不是字符串或字符串列表", fx, key, got, got)
	}
	return l, isList
}

// contains 字符串列表（或单个字符串）含全部 items（精确匹配）。
func contains(key string, items ...string) check {
	return func(t *testing.T, fx string, f fixtureFacts) {
		t.Helper()
		l, ok := listOf(t, fx, f, key)
		if !ok {
			return
		}
		for _, it := range items {
			found := false
			for _, s := range l {
				if s == it {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("%s: %s = %q, want 含 %q", fx, key, l, it)
			}
		}
	}
}

// containsSubstr 列表中对每个 sub 都至少有一项包含它（标题全文如「第一章 深夜书架」）。
func containsSubstr(key string, subs ...string) check {
	return func(t *testing.T, fx string, f fixtureFacts) {
		t.Helper()
		l, ok := listOf(t, fx, f, key)
		if !ok {
			return
		}
		for _, sub := range subs {
			found := false
			for _, s := range l {
				if strings.Contains(s, sub) {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("%s: %s = %q, want 有一项包含 %q", fx, key, l, sub)
			}
		}
	}
}

// listEq 字符串列表与 want 逐项相等（有序）。
func listEq(key string, want ...string) check {
	return func(t *testing.T, fx string, f fixtureFacts) {
		t.Helper()
		l, ok := listOf(t, fx, f, key)
		if !ok {
			return
		}
		if !reflect.DeepEqual(l, want) {
			t.Errorf("%s: %s = %q, want %q", fx, key, l, want)
		}
	}
}

// maxItems 列表（或单个对象）项数 ≤ n 且 ≥1。
func maxItems(key string, n int) check {
	return func(t *testing.T, fx string, f fixtureFacts) {
		t.Helper()
		got, ok := get(t, fx, f, key)
		if !ok {
			return
		}
		if c := itemCount(got); c < 1 || c > n {
			t.Errorf("%s: %s 共 %d 项 (%#v), want 1..%d 项", fx, key, c, got, n)
		}
	}
}

// absent 键必须不存在。
func absent(key string) check {
	return func(t *testing.T, fx string, f fixtureFacts) {
		t.Helper()
		if v, ok := f.attrs[key]; ok {
			t.Errorf("%s: 必失键 %s 出现，值 %#v", fx, key, v)
		}
	}
}

// noFamily 家族不得出现：既无该家族 Result（含零产出），也无 cod-<family>- 前缀键。
func noFamily(family string) check {
	prefix := "cod-" + family + "-"
	return func(t *testing.T, fx string, f fixtureFacts) {
		t.Helper()
		if f.families[family] {
			t.Errorf("%s: 家族 %s 不应运行（路由串味）", fx, family)
		}
		for k, v := range f.attrs {
			if strings.HasPrefix(k, prefix) {
				t.Errorf("%s: 必失前缀 %s* 出现键 %s = %#v", fx, prefix, k, v)
			}
		}
	}
}

// ---- 断言表 ----

func TestFixtureAssertions(t *testing.T) {
	requireFixtureRoot(t)

	cases := []struct {
		fixture string
		checks  []check
	}{
		{"小说/深夜书架.txt", []check{
			eq("cod-text-language", "zh"),
			containsSubstr("cod-text-headings", "第一章", "第二章", "第三章"),
			contains("cod-text-structure", "headings"),
			gt("cod-text-cjk-ratio", 0.5),
			gt("cod-text-paragraphs", 0),
			gt("cod-text-dialog-ratio", 0),
			gt("cod-text-avg-para-len", 30),
			noFamily("image"),
			noFamily("code"),
		}},
		{"攻略/狼人杀新手攻略.md", []check{
			contains("cod-text-structure", "headings", "lists", "tables"),
			nonEmptyStr("cod-text-title-line"),
			gt("cod-text-table-rows", 0),
			gt("cod-text-list-items", 5),
			noFamily("image"),
			// 内容定位批次附加断言
			contains("cod-text-section-paths", "狼人杀新手攻略 / 常见角色对照"),
			listEq("cod-text-table-headers", "角色", "阵营", "核心能力"),
			eq("cod-text-partial", false),
		}},
		{"日志/server.log", []check{
			eq("cod-text-encoding", "utf-8"),
			lt("cod-text-blank-ratio", 0.1),
			absent("cod-text-headings"),
			gt("cod-text-timestamp-count", 0),
			gt("cod-text-repeat-line-ratio", 0.2),
			lt("cod-text-line-len-std", 15),
			gt("cod-text-digit-ratio", 0.1),
			// P2
			gt("cod-text-timestamp-line-ratio", 0.5),
			eq("cod-text-final-newline", true),
			eq("cod-text-indent-style", "none"),
		}},
		{"数据/players.csv", []check{
			eq("cod-basic-textish", true),
			// P1 跳过：cod-csv-cols=3、cod-csv-cols-consistent=true（csv 插件未实现）
		}},
		// 数据/players-broken.csv 仅有 P1 断言 cod-csv-cols-consistent=false（csv 插件未实现），整行跳过。
		{"数据/minified.json", []check{
			// P2
			eq("cod-text-minified", true),
			gt("cod-text-longest-line", 500),
			eq("cod-text-final-newline", false),
			eq("cod-text-bracket-balance", 1.0),
		}},
		{"配置/app.json", []check{
			eq("cod-text-encoding", "utf-8"),
			// P1 跳过：cod-json-top-keys>0（json 插件未实现）
		}},
		{"代码/sample.go", []check{
			eq("cod-code-lang", "go"),
			contains("cod-code-imports", "fmt", "os"),
			eq("cod-code-todo-count", 2),
			noFamily("image"),
			// P2
			gt("cod-code-func-count", 0),
			eq("cod-code-test-file", false),
			exists("cod-code-package"),
			exists("cod-code-comment-ratio"),
			eq("cod-code-generated", false),
			// 内容定位批次附加断言
			listEq("cod-code-declared-symbols", "Sample", "farewell"),
			absent("cod-code-env-vars"),
		}},
		{"聊天/群聊记录.txt", []check{
			gt("cod-text-cjk-ratio", 0.3),
			gt("cod-text-mention-count", 0),
			gt("cod-text-emoji-count", 0),
			lt("cod-text-avg-line-len", 40),
		}},
		{"编码/gbk-note.txt", []check{
			eq("cod-text-encoding", "gbk"),
			eq("cod-text-language", "zh"),
		}},
		{"编码/crlf-note.txt", []check{
			eq("cod-text-encoding", "utf-8"),
			eq("cod-text-eol", "crlf"),
			// P2
			exists("cod-text-final-newline"),
		}},
		{"编码/utf16-note.txt", []check{
			eq("cod-text-encoding", "utf-16le"),
			eq("cod-text-has-bom", true),
			eq("cod-text-language", "zh"),
			nonEmptyStr("cod-text-title-line"),
			// 🚫「无 BOM 的 UTF-16 仍判二进制」规则注明不设夹具，此处无从断言。
		}},
		{"图像/warm.png", []check{
			eq("cod-image-width", 64),
			eq("cod-image-height", 64),
			eq("cod-image-family", "orange"),
			maxItems("cod-image-palette", 5),
			hasPrefix("cod-image-dominant", "#"),
			// P2
			gt("cod-image-warm-ratio", 0.5),
			eq("cod-image-dark", false),
			gt("cod-image-color-count", 0),
			gt("cod-image-flat-ratio", 0.9),
			noFamily("text"),
		}},
		{"图像/ai-gen.png", []check{
			nonEmptyStr("sp-cod-png-prompt"),
			exists("sp-cod-png-parameters"),
		}},
	}

	for _, c := range cases {
		t.Run(c.fixture, func(t *testing.T) {
			f := flatten(analyzeFixture(t, fixtureRoot, c.fixture))
			for _, chk := range c.checks {
				chk(t, c.fixture, f)
			}
		})
	}
}

// TestFixtureDeterminism 夹具目录下每个文件分析两次，JSON 序列化逐字节相等。
func TestFixtureDeterminism(t *testing.T) {
	requireFixtureRoot(t)
	n := 0
	err := filepath.WalkDir(fixtureRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() == "清单.md" {
			return nil
		}
		rel, err := filepath.Rel(fixtureRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		n++
		a, errA := json.Marshal(analyzeFixture(t, fixtureRoot, rel))
		b, errB := json.Marshal(analyzeFixture(t, fixtureRoot, rel))
		if errA != nil || errB != nil {
			t.Errorf("%s: json.Marshal: %v / %v", rel, errA, errB)
			return nil
		}
		if !bytes.Equal(a, b) {
			t.Errorf("%s: 两次分析结果不一致\n第一次: %s\n第二次: %s", rel, a, b)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	if n == 0 {
		t.Fatalf("夹具目录 %s 下没有文件", fixtureRoot)
	}
	t.Logf("确定性检查 %d 个文件", n)
}
