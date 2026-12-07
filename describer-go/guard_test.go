// 文件：describer-go/guard_test.go —— 防护测试：ParseAttrs/AttrsFromJSON 永不 nil / Register 装配 panic / SP 命名空间过滤 / 插件 panic 隔离
// 修改：2026-12-07

package describer

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// ---- 测试替身 ----

// guardFake 可配置的假描述器。
type guardFake struct {
	family   string
	version  int
	supports func(path string, head []byte, b Basic) bool
	analyze  func(in Input, full []byte) (map[string]any, map[string]string)
	ns       []string
}

func (f *guardFake) Family() string     { return f.family }
func (f *guardFake) FamilyVersion() int { return f.version }
func (f *guardFake) Supports(path string, head []byte, b Basic) bool {
	if f.supports == nil {
		return true
	}
	return f.supports(path, head, b)
}
func (f *guardFake) SPNamespaces() []string { return f.ns }
func (f *guardFake) Analyze(in Input, full []byte) (map[string]any, map[string]string) {
	if f.analyze == nil {
		return nil, nil
	}
	return f.analyze(in, full)
}

// guardBasic 返回固定路由事实的假 basic。
func guardBasic() *guardFake {
	return &guardFake{
		family:  "basic",
		version: 1,
		analyze: func(Input, []byte) (map[string]any, map[string]string) {
			return map[string]any{"cod-basic-mime": "text/plain", "cod-basic-textish": true}, nil
		},
	}
}

// withRegistry 替换注册表并在测试结束时恢复（不可与 t.Parallel 同用）。
func withRegistry(t *testing.T, ds ...Descriptor) {
	t.Helper()
	saved := registry
	registry = append([]Descriptor(nil), ds...)
	t.Cleanup(func() { registry = saved })
}

func guardFamilies(rs []Result) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Family)
	}
	return out
}

func guardFind(rs []Result, family string) (Result, bool) {
	for _, r := range rs {
		if r.Family == family {
			return r, true
		}
	}
	return Result{}, false
}

func guardInput() Input {
	return Input{Path: "a.txt", Head: []byte("hello"), Full: []byte("hello"), Size: 5}
}

// ---- ParseAttrs / AttrsFromJSON ----

func TestParseAttrs(t *testing.T) {
	cases := []struct {
		name    string
		raw     json.RawMessage
		wantErr bool
		wantLen int
	}{
		{"nil", nil, false, 0},
		{"empty", json.RawMessage(""), false, 0},
		{"null", json.RawMessage("null"), false, 0},
		{"empty object", json.RawMessage("{}"), false, 0},
		{"valid nested", json.RawMessage(`{"a":1,"b":{"c":[1,2]},"d":"x"}`), false, 3},
		{"corrupt", json.RawMessage(`{"a":`), true, 0},
		{"array", json.RawMessage(`[1]`), true, 0},
		{"string", json.RawMessage(`"x"`), true, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, err := ParseAttrs(c.raw)
			if m == nil {
				t.Fatal("ParseAttrs must never return nil map")
			}
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, c.wantErr)
			}
			if len(m) != c.wantLen {
				t.Fatalf("len = %d, want %d (%v)", len(m), c.wantLen, m)
			}
		})
	}

	m, _ := ParseAttrs(json.RawMessage(`{"a":1,"b":{"c":[1,2]},"d":"x"}`))
	if m["a"] != float64(1) || m["d"] != "x" {
		t.Fatalf("unexpected scalar content: %v", m)
	}
	b, ok := m["b"].(map[string]any)
	if !ok {
		t.Fatalf("nested object not decoded: %T", m["b"])
	}
	if arr, ok := b["c"].([]any); !ok || len(arr) != 2 {
		t.Fatalf("nested array not decoded: %v", b["c"])
	}
}

func TestAttrsFromJSONNeverNil(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage("null"), json.RawMessage(`{"a":`), json.RawMessage(`[1,2]`)} {
		m := AttrsFromJSON(raw)
		if m == nil {
			t.Fatalf("AttrsFromJSON(%q) returned nil", raw)
		}
		if len(m) != 0 {
			t.Fatalf("AttrsFromJSON(%q) = %v, want empty", raw, m)
		}
	}
	m := AttrsFromJSON(json.RawMessage(`{"cod-text-lines":3}`))
	if m["cod-text-lines"] != float64(3) {
		t.Fatalf("valid content lost: %v", m)
	}
	// nil 安全：写入不应 panic
	AttrsFromJSON(json.RawMessage("null"))["k"] = 1
}

// ---- Register ----

func expectPanic(t *testing.T, contains string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic, got none")
		}
		if contains != "" && !strings.Contains(fmt.Sprint(r), contains) {
			t.Fatalf("panic %q does not mention %q", r, contains)
		}
	}()
	fn()
}

func TestRegisterPanics(t *testing.T) {
	withRegistry(t)

	t.Run("empty family", func(t *testing.T) {
		expectPanic(t, "empty family", func() { Register(&guardFake{family: "", version: 1}) })
	})
	t.Run("version 0", func(t *testing.T) {
		expectPanic(t, "zero", func() { Register(&guardFake{family: "zero", version: 0}) })
	})
	t.Run("negative version", func(t *testing.T) {
		expectPanic(t, "neg", func() { Register(&guardFake{family: "neg", version: -1}) })
	})
	t.Run("duplicate family", func(t *testing.T) {
		Register(&guardFake{family: "dup", version: 1})
		expectPanic(t, "dup", func() { Register(&guardFake{family: "dup", version: 2}) })
	})
	if len(registry) != 1 || registry[0].Family() != "dup" {
		t.Fatalf("failed registrations must not be appended; registry = %v", registry)
	}
}

func TestRegisterValid(t *testing.T) {
	withRegistry(t)
	Register(&guardFake{family: "ok", version: 1})
	Register(&guardFake{family: "ok2", version: 3})
	if len(registry) != 2 {
		t.Fatalf("registry len = %d, want 2", len(registry))
	}
	if v := CurrentVersions(); v["ok"] != 1 || v["ok2"] != 3 {
		t.Fatalf("CurrentVersions = %v", v)
	}
}

// ---- SP 命名空间过滤 ----

func TestInNamespaces(t *testing.T) {
	cases := []struct {
		key  string
		ns   []string
		want bool
	}{
		{"sp-cod-demo-ok", []string{"sp-cod-demo-"}, true},
		{"sp-cod-other-bad", []string{"sp-cod-demo-"}, false},
		{"sp-cod-png-x", []string{"sp-cod-exif-", "sp-cod-png-"}, true},
		{"sp-cod-demo-ok", nil, false},
		{"sp-cod-demo-ok", []string{}, false},
		{"sp-cod-demo", []string{"sp-cod-demo-"}, false},
	}
	for _, c := range cases {
		if got := inNamespaces(c.key, c.ns); got != c.want {
			t.Errorf("inNamespaces(%q, %v) = %v, want %v", c.key, c.ns, got, c.want)
		}
	}
}

func TestAnalyzeSPNamespaceFilter(t *testing.T) {
	withRegistry(t, guardBasic(), &guardFake{
		family:  "demo",
		version: 1,
		ns:      []string{"sp-cod-demo-"},
		analyze: func(Input, []byte) (map[string]any, map[string]string) {
			return map[string]any{"cod-demo-n": 1}, map[string]string{"demo-ok": "1", "other-bad": "2"}
		},
	})
	rs := Analyze(guardInput(), nil)
	r, ok := guardFind(rs, "demo")
	if !ok {
		t.Fatalf("demo missing: %v", guardFamilies(rs))
	}
	if r.Attrs["sp-cod-demo-ok"] != "1" {
		t.Fatalf("declared sp key missing: %v", r.Attrs)
	}
	if _, ok := r.Attrs["sp-cod-other-bad"]; ok {
		t.Fatalf("undeclared sp key must be dropped: %v", r.Attrs)
	}
	if r.Attrs["cod-demo-n"] != 1 {
		t.Fatalf("cod attrs lost: %v", r.Attrs)
	}
}

func TestAnalyzeSPNamespaceNilDropsAll(t *testing.T) {
	withRegistry(t, guardBasic(), &guardFake{
		family:  "nons",
		version: 1,
		analyze: func(Input, []byte) (map[string]any, map[string]string) {
			return nil, map[string]string{"nons-a": "1", "x": "2"}
		},
	})
	rs := Analyze(guardInput(), nil)
	r, ok := guardFind(rs, "nons")
	if !ok {
		t.Fatalf("family that ran must still be listed: %v", guardFamilies(rs))
	}
	for k := range r.Attrs {
		if strings.HasPrefix(k, "sp-cod-") {
			t.Fatalf("sp key %q kept without declared namespace", k)
		}
	}
}

// 端到端：过滤后合并，声明命名空间内的陈旧 sp 键被清除，未声明键不进库。
func TestAnalyzeSPNamespaceMergePurgesStale(t *testing.T) {
	withRegistry(t, guardBasic(), &guardFake{
		family:  "demo",
		version: 2,
		ns:      []string{"sp-cod-demo-"},
		analyze: func(Input, []byte) (map[string]any, map[string]string) {
			return nil, map[string]string{"demo-fresh": "y", "other-bad": "z"}
		},
	})
	existing := map[string]any{
		"sp-cod-demo-stale": "old",
		"cod-demo-old":      1,
		"llm-tone":          "keep",
	}
	m := MergeResults(existing, Analyze(guardInput(), nil), time.Unix(1700000000, 0))
	if _, ok := m["sp-cod-demo-stale"]; ok {
		t.Fatal("stale key in declared namespace must be purged")
	}
	if _, ok := m["cod-demo-old"]; ok {
		t.Fatal("stale cod-demo-* key must be purged")
	}
	if m["sp-cod-demo-fresh"] != "y" {
		t.Fatalf("fresh sp key missing: %v", m)
	}
	if _, ok := m["sp-cod-other-bad"]; ok {
		t.Fatal("undeclared sp key must not reach merged attrs")
	}
	if m["llm-tone"] != "keep" {
		t.Fatal("llm-* must be untouched")
	}
	if m["cod-demo-ver"] != 2 {
		t.Fatalf("cod-demo-ver = %v, want 2", m["cod-demo-ver"])
	}
}

// ---- panic 隔离 ----

func okPlugin(family string) *guardFake {
	return &guardFake{
		family:  family,
		version: 1,
		analyze: func(Input, []byte) (map[string]any, map[string]string) {
			return map[string]any{"cod-" + family + "-x": 1}, nil
		},
	}
}

func TestPanicIsolationAnalyze(t *testing.T) {
	withRegistry(t, guardBasic(), &guardFake{
		family:  "boom",
		version: 1,
		analyze: func(Input, []byte) (map[string]any, map[string]string) { panic("analyze boom") },
	}, okPlugin("good"))
	rs := Analyze(guardInput(), nil)
	if _, ok := guardFind(rs, "boom"); ok {
		t.Fatalf("panicking plugin must not be listed: %v", guardFamilies(rs))
	}
	if _, ok := guardFind(rs, "basic"); !ok {
		t.Fatalf("basic missing: %v", guardFamilies(rs))
	}
	if r, ok := guardFind(rs, "good"); !ok || r.Attrs["cod-good-x"] != 1 {
		t.Fatalf("plugin after the panicking one must still run: %v", guardFamilies(rs))
	}
}

func TestPanicIsolationSupports(t *testing.T) {
	ran := false
	withRegistry(t, guardBasic(), &guardFake{
		family:   "badsup",
		version:  1,
		supports: func(string, []byte, Basic) bool { panic("supports boom") },
		analyze: func(Input, []byte) (map[string]any, map[string]string) {
			ran = true
			return nil, nil
		},
	}, okPlugin("good"))
	rs := Analyze(guardInput(), nil)
	if ran {
		t.Fatal("plugin whose Supports panicked must not be analyzed")
	}
	if _, ok := guardFind(rs, "badsup"); ok {
		t.Fatalf("badsup must not be listed: %v", guardFamilies(rs))
	}
	if _, ok := guardFind(rs, "good"); !ok {
		t.Fatalf("other plugins must still run: %v", guardFamilies(rs))
	}
}

// basic panic：当前行为（契约口径）——路由事实全零，basic 不入列；
// 本例其余插件按 Textish 路由，故全部不命中，结果为空。
// 无家族入列 → MergeResults 原样保留旧键。
func TestPanicIsolationBasic(t *testing.T) {
	withRegistry(t, &guardFake{
		family:  "basic",
		version: 1,
		analyze: func(Input, []byte) (map[string]any, map[string]string) { panic("basic boom") },
	}, &guardFake{
		family:   "textonly",
		version:  1,
		supports: func(_ string, _ []byte, b Basic) bool { return b.Textish },
		analyze: func(Input, []byte) (map[string]any, map[string]string) {
			return map[string]any{"cod-textonly-x": 1}, nil
		},
	})
	rs := Analyze(guardInput(), nil)
	if len(rs) != 0 {
		t.Fatalf("expected no results when basic panics, got %v", guardFamilies(rs))
	}
	existing := map[string]any{"cod-basic-mime": "old", "cod-textonly-x": 9}
	m := MergeResults(existing, rs, time.Unix(1700000000, 0))
	if m["cod-basic-mime"] != "old" || m["cod-textonly-x"] != 9 {
		t.Fatalf("old keys must stay untouched: %v", m)
	}
}
