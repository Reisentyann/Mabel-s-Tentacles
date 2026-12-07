// 文件：describer-go/basic/guard_test.go —— cod-basic 稳定性守护测试（Analyze 全字段 / 路由事实边界）
// 修改：2026-12-07

package basic

import (
	"bytes"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/Reisentyann/Mabel-s-Tentacles/describer-go"
)

// 描述符接口：basic 必须对一切文件 Supports，且不声明 sp 命名空间。
func TestDescriptorContract(t *testing.T) {
	d := descriptor{}
	if d.Family() != "basic" {
		t.Errorf("Family() = %q, want basic", d.Family())
	}
	if d.FamilyVersion() != 4 {
		t.Errorf("FamilyVersion() = %d, want 4", d.FamilyVersion())
	}
	for _, p := range []string{"", "a.bin", "x/y/z.png"} {
		if !d.Supports(p, nil, describer.Basic{}) {
			t.Errorf("Supports(%q) = false, basic must run on every file", p)
		}
	}
	if ns := d.SPNamespaces(); ns != nil {
		t.Errorf("SPNamespaces() = %v, want nil", ns)
	}
}

// Analyze 端到端：逐例比对完整产物（键集合 + 值），防止路由字段漏产/多产。
func TestAnalyzeFields(t *testing.T) {
	mt := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	png := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0, 0, 0, 0x0D, 'I', 'H', 'D', 'R'}
	elf := []byte{0x7F, 'E', 'L', 'F', 2, 1, 1, 0, 0, 0, 0, 0}

	cases := []struct {
		name string
		in   describer.Input
		want map[string]any
	}{
		{
			name: "plain utf-8 text with ext mime and mtime",
			in: describer.Input{
				Path: "notes/随便.txt", Head: []byte("aaaa"),
				MTime: mt, ExtMime: "text/plain; charset=utf-8",
			},
			want: map[string]any{
				"cod-basic-mime":         "text/plain; charset=utf-8",
				"cod-basic-mime-match":   true,
				"cod-basic-mtime":        mt.Unix(),
				"cod-basic-textish":      true,
				"cod-basic-executable":   false,
				"cod-basic-entropy":      0.0,
				"cod-basic-name-pattern": "plain",
			},
		},
		{
			name: "no ext mime and zero mtime omit mime-match and mtime",
			in:   describer.Input{Path: "a.txt", Head: []byte("ab")},
			want: map[string]any{
				"cod-basic-mime":         "text/plain; charset=utf-8",
				"cod-basic-textish":      true,
				"cod-basic-executable":   false,
				"cod-basic-entropy":      1.0,
				"cod-basic-name-pattern": "plain",
			},
		},
		{
			name: "png head with matching ext mime",
			in:   describer.Input{Path: "IMG_0001.png", Head: png, ExtMime: "image/png"},
			want: map[string]any{
				"cod-basic-mime":         "image/png",
				"cod-basic-mime-match":   true,
				"cod-basic-textish":      false,
				"cod-basic-executable":   false,
				"cod-basic-entropy":      describer.Round2(entropy(png)),
				"cod-basic-name-pattern": "camera",
			},
		},
		{
			name: "elf disguised as png: mime-match omitted because sniff is octet-stream",
			in:   describer.Input{Path: "photo.png", Head: elf, ExtMime: "image/png"},
			want: map[string]any{
				"cod-basic-mime":         "application/octet-stream",
				"cod-basic-textish":      false,
				"cod-basic-executable":   true,
				"cod-basic-entropy":      describer.Round2(entropy(elf)),
				"cod-basic-name-pattern": "plain",
			},
		},
		{
			name: "text disguised as jpeg reports mime-match false",
			in:   describer.Input{Path: "x.jpg", Head: []byte("hello"), ExtMime: "image/jpeg"},
			want: map[string]any{
				"cod-basic-mime":         "text/plain; charset=utf-8",
				"cod-basic-mime-match":   false,
				"cod-basic-textish":      true,
				"cod-basic-executable":   false,
				"cod-basic-entropy":      describer.Round2(entropy([]byte("hello"))),
				"cod-basic-name-pattern": "plain",
			},
		},
		{
			// v4：空文件没有内容可嗅探，不产 mime-match（以前会把空 .png 判成伪造）。空文件也不产 entropy 字段。
			name: "empty file: textish true, no entropy, no mime-match",
			in:   describer.Input{Path: "empty.png", Head: nil, ExtMime: "image/png"},
			want: map[string]any{
				"cod-basic-mime":         "text/plain; charset=utf-8",
				"cod-basic-textish":      true,
				"cod-basic-executable":   false,
				"cod-basic-name-pattern": "plain",
			},
		},
		{
			name: "empty path still yields name-pattern plain",
			in:   describer.Input{Path: "", Head: []byte("x")},
			want: map[string]any{
				"cod-basic-mime":         "text/plain; charset=utf-8",
				"cod-basic-textish":      true,
				"cod-basic-executable":   false,
				"cod-basic-entropy":      0.0,
				"cod-basic-name-pattern": "plain",
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, sp := descriptor{}.Analyze(c.in, nil)
			if sp != nil {
				t.Errorf("sp = %v, want nil", sp)
			}
			if len(got) != len(c.want) {
				t.Errorf("got %d keys %v, want %d keys %v", len(got), got, len(c.want), c.want)
			}
			for k, w := range c.want {
				g, ok := got[k]
				if !ok {
					t.Errorf("missing key %s", k)
					continue
				}
				if g != w {
					t.Errorf("%s = %#v, want %#v", k, g, w)
				}
			}
		})
	}
}

// mtime 必须为 unix 秒（int64），与时区无关。
func TestAnalyzeMTimeUnixSeconds(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	mt := time.Date(2026, 9, 1, 20, 0, 0, 999, loc)
	got, _ := descriptor{}.Analyze(describer.Input{Head: []byte("x"), MTime: mt}, nil)
	v, ok := got["cod-basic-mtime"].(int64)
	if !ok {
		t.Fatalf("cod-basic-mtime type %T, want int64", got["cod-basic-mtime"])
	}
	if want := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC).Unix(); v != want {
		t.Errorf("mtime = %d, want %d", v, want)
	}
}

func TestEntropyBounds(t *testing.T) {
	rnd := make([]byte, 1<<16)
	rand.New(rand.NewSource(1)).Read(rnd)
	all256 := make([]byte, 256)
	for i := range all256 {
		all256[i] = byte(i)
	}
	cases := []struct {
		name   string
		b      []byte
		lo, hi float64
	}{
		{"empty", nil, 0, 0},
		{"single byte", []byte{0x41}, 0, 0},
		{"uniform repeated byte", bytes.Repeat([]byte{0xAA}, 512), 0, 0},
		{"two symbols equal", []byte("abab"), 1, 1},
		{"four symbols equal", []byte("abcd"), 2, 2},
		{"each of 256 values once", all256, 8, 8},
		{"pseudo-random 64KiB", rnd, 7.99, 8},
		{"english text", []byte("the quick brown fox jumps over the lazy dog"), 3.5, 5},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := entropy(c.b)
			if h < c.lo-1e-9 || h > c.hi+1e-9 {
				t.Errorf("entropy = %v, want in [%v, %v]", h, c.lo, c.hi)
			}
			if math.IsNaN(h) || h < 0 || h > 8 {
				t.Errorf("entropy = %v out of [0,8]", h)
			}
		})
	}
}

// Analyze 对熵做两位小数取整。
func TestAnalyzeEntropyRounded(t *testing.T) {
	head := []byte("aab") // 0.9182958...
	got, _ := descriptor{}.Analyze(describer.Input{Head: head}, nil)
	if got["cod-basic-entropy"] != 0.92 {
		t.Errorf("entropy = %v, want 0.92", got["cod-basic-entropy"])
	}
}

func TestLooksTextyGuard(t *testing.T) {
	ctrlAt := func(n, ctrl int) []byte {
		b := bytes.Repeat([]byte{'a'}, n)
		for i := 0; i < ctrl; i++ {
			b[i] = 0x01
		}
		return b
	}
	cases := []struct {
		name string
		head []byte
		want bool
	}{
		{"empty", nil, true},
		{"empty non-nil", []byte{}, true},
		{"single ascii", []byte{'a'}, true},
		{"single NUL", []byte{0x00}, false},
		{"utf-8 chinese", []byte("中文内容，测试。"), true},
		{"utf-8 BOM", append([]byte{0xEF, 0xBB, 0xBF}, "hi"...), true},
		{"gbk bytes (你好)", []byte{0xC4, 0xE3, 0xBA, 0xC3, '\r', '\n'}, true},
		{"latin-1 high bytes", []byte{0xE9, 0xE8, 0xFC, ' ', 'a'}, true},
		{"whitespace controls tab/lf/vt/ff/cr allowed", []byte("\t\n\v\f\r"), true},
		{"ESC sequences counted as control", bytes.Repeat([]byte{0x1B}, 10), false},
		{"utf-16le BOM only", []byte{0xFF, 0xFE}, true},
		{"utf-16be BOM with text", []byte{0xFE, 0xFF, 0x00, 'A', 0x00, 'B'}, true},
		{"utf-16le no BOM stays binary", []byte{'h', 0x00, 'i', 0x00}, false},
		{"utf-32le BOM stays binary", []byte{0xFF, 0xFE, 0x00, 0x00, 'A', 0, 0, 0}, false},
		{"one byte of FF FE prefix is not BOM", []byte{0xFF}, true},
		{"NUL late in head is binary", append(bytes.Repeat([]byte{'a'}, 511), 0x00), false},
		{"control ratio exactly 15% is texty", ctrlAt(100, 15), true},
		{"control ratio 16% is binary", ctrlAt(100, 16), false},
		{"DEL 0x7F not counted as control", bytes.Repeat([]byte{0x7F}, 20), true},
		{"head longer than 512 scanned fully", append(bytes.Repeat([]byte{'a'}, 600), 0x00), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := looksTexty(c.head); got != c.want {
				t.Errorf("looksTexty(% X) = %v, want %v", c.head, got, c.want)
			}
		})
	}
}

func TestLooksExecutableGuard(t *testing.T) {
	cases := []struct {
		name string
		head []byte
		want bool
	}{
		{"nil", nil, false},
		{"3 bytes ELF prefix", []byte{0x7F, 'E', 'L'}, false},
		{"exactly 4 bytes ELF", []byte{0x7F, 'E', 'L', 'F'}, true},
		{"exactly 4 bytes MZ", []byte{'M', 'Z', 0, 0}, true},
		{"lowercase mz is not PE", []byte("mz\x00\x00"), false},
		{"ZM reversed is not PE", []byte("ZM\x00\x00"), false},
		{"ELF lowercase elf rejected", []byte{0x7F, 'e', 'l', 'f'}, false},
		{"Mach-O 32 LE", []byte{0xCE, 0xFA, 0xED, 0xFE}, true},
		{"Mach-O 64 BE", []byte{0xFE, 0xED, 0xFA, 0xCF}, true},
		{"Mach-O near miss", []byte{0xFE, 0xED, 0xFA, 0xCD}, false},
		// 只认魔数：shebang 脚本不算可执行（字段字典即如此定义）。
		{"shebang script", []byte("#!/bin/sh\necho hi\n"), false},
		{"zip", []byte{'P', 'K', 0x03, 0x04}, false},
		{"pdf", []byte("%PDF-1.7"), false},
		// v4：Java class 与 Mach-O fat 同魔数，按后 4 字节（class 的 major ≥ 45）区分。
		{"java class collides with mach-o fat", []byte{0xCA, 0xFE, 0xBA, 0xBE, 0x00, 0x00, 0x00, 0x34}, false},
		{"mach-o fat with 2 archs", []byte{0xCA, 0xFE, 0xBA, 0xBE, 0x00, 0x00, 0x00, 0x02}, true},
		{"cafebabe too short to tell", []byte{0xCA, 0xFE, 0xBA, 0xBE}, false},
		// v4：MZ 开头但内容是文本，不算可执行；真 PE 头含 NUL。
		{"text starting with MZ", []byte("MZ notes about Mozart"), false},
		{"real pe header", []byte{0x4D, 0x5A, 0x90, 0x00, 0x03, 0x00, 0x00, 0x00}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := looksExecutable(c.head); got != c.want {
				t.Errorf("looksExecutable(% X) = %v, want %v", c.head, got, c.want)
			}
		})
	}
}

func TestMimeMatchGuard(t *testing.T) {
	cases := []struct {
		name             string
		sniffed, extMime string
		match, ok        bool
	}{
		{"empty ext mime", "text/plain; charset=utf-8", "", false, false},
		{"empty sniffed", "", "text/plain", false, false},
		{"ext mime only params", "text/plain", "; charset=utf-8", false, false},
		{"octet-stream unknowable", "application/octet-stream", "application/zip", false, false},
		{"exact equal", "image/png", "image/png", true, true},
		{"params and spaces ignored", "text/html; charset=utf-8", " text/html ; charset=gbk", true, true},
		{"text/plain vs yaml", "text/plain; charset=utf-8", "application/x-yaml", true, true},
		{"text/plain vs toml", "text/plain; charset=utf-8", "application/toml", true, true},
		{"text/plain vs javascript", "text/plain; charset=utf-8", "application/javascript", true, true},
		{"text/plain vs text/markdown", "text/plain; charset=utf-8", "text/markdown", true, true},
		{"html sniffed vs .txt", "text/html; charset=utf-8", "text/plain", true, true},
		{"xml sniffed vs .txt", "text/xml; charset=utf-8", "text/plain", true, true},
		{"text/plain vs image", "text/plain; charset=utf-8", "image/png", false, true},
		{"image vs text/plain", "image/png", "text/plain", false, true},
		{"zip vs docx", "application/zip", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", false, true},
		// v4：两边都是文本类 MIME 即一致。
		{"text/xml vs application/xml", "text/xml; charset=utf-8", "application/xml", true, true},
		// v4：svg 算文本类。
		{"text/plain vs image/svg+xml", "text/plain; charset=utf-8", "image/svg+xml", true, true},
		{"text vs png still mismatch", "text/plain; charset=utf-8", "image/png", false, true},
		// v4：大小写无关（RFC 规定类型名不区分大小写）。
		{"case differs", "image/png", "Image/PNG", true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, ok := mimeMatch(c.sniffed, c.extMime)
			if m != c.match || ok != c.ok {
				t.Errorf("mimeMatch(%q, %q) = (%v, %v), want (%v, %v)", c.sniffed, c.extMime, m, ok, c.match, c.ok)
			}
		})
	}
}

// 用真实嗅探结果走一遍 Analyze，确认 http.DetectContentType 输出与 mimeMatch 的衔接。
func TestAnalyzeMimeMatchRealSniff(t *testing.T) {
	cases := []struct {
		name    string
		head    []byte
		extMime string
		want    any // nil 表示不产字段
	}{
		{"json file", []byte(`{"a":1}`), "application/json", true},
		{"markdown file", []byte("# title\n"), "text/markdown; charset=utf-8", true},
		{"html file", []byte("<!DOCTYPE html><html></html>"), "text/html; charset=utf-8", true},
		{"zip as docx", []byte{'P', 'K', 0x03, 0x04, 0x14, 0, 0, 0}, "application/vnd.openxmlformats-officedocument.wordprocessingml.document", false},
		{"pdf ok", []byte("%PDF-1.7\n"), "application/pdf", true},
		{"unknown binary omitted", []byte{0x00, 0x01, 0x02, 0x03}, "application/x-foo", nil},
		// v4：text/xml 与 application/xml 视为一致。
		{"xml with application/xml ext", []byte(`<?xml version="1.0"?><a/>`), "application/xml", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _ := descriptor{}.Analyze(describer.Input{Path: "f", Head: c.head, ExtMime: c.extMime}, nil)
			v, present := got["cod-basic-mime-match"]
			if c.want == nil {
				if present {
					t.Errorf("mime-match = %v (mime %v), want absent", v, got["cod-basic-mime"])
				}
				return
			}
			if !present || v != c.want {
				t.Errorf("mime-match = %v present=%v (mime %v), want %v", v, present, got["cod-basic-mime"], c.want)
			}
		})
	}
}

func TestNamePatternGuard(t *testing.T) {
	cases := []struct {
		path, want string
	}{
		// 目录部分不参与判定
		{"IMG_1234/readme.md", "plain"},
		{`photos\2026\DJI_0001.MP4`, "camera"},
		{"a/b/PXL_20260901_123456.jpg", "camera"},
		{"MVI_0042.mov", "camera"},
		{"img-77.jpg", "camera"},
		{"GOPR1234.MP4", "camera"},
		// 优先级：camera 先于 timestamped
		{"IMG_20260901_235301.jpg", "camera"},
		// 优先级：screenshot 先于 timestamped
		{"Screenshot 2026-09-01 at 10.00.00.png", "screenshot"},
		{"屏幕截图 2026-09-01.png", "screenshot"},
		{"screen_capture.png", "screenshot"},
		{"截屏.png", "screenshot"},
		{"log.2026.9.1.txt", "timestamped"},
		{"550E8400-E29B-41D4-A716-446655440000", "uuid-like"},
		{"550e8400-e29b-41d4-a716-44665544000.md", "plain"}, // 末段 11 位
		{"lib-2.10.3.tar", "versioned"},
		{"app_V2.0.zip", "versioned"},
		{"0123456789abcdef0123.bin", "hashlike"},
		{"0123456789abcde.bin", "plain"}, // 15 位
		{"", "plain"},
		{".gitignore", "plain"},
		// v4：hashlike 大小写无关。
		{"DEADBEEFDEADBEEF.bin", "hashlike"},
		// v4：无扩展名的版本号也认，"report_v1.2" 的 ".2" 不当扩展名。
		{"report_v1.2", "versioned"},
		// v4：camera 只认 GoPro 真实命名，普通文件名不误中。
		{"good2025_plan.md", "plain"},
		{"GOPR0042.MP4", "camera"},
		{"GX010123.MP4", "camera"},
	}
	for _, c := range cases {
		t.Run(c.path, func(t *testing.T) {
			if got := namePattern(c.path); got != c.want {
				t.Errorf("namePattern(%q) = %q, want %q", c.path, got, c.want)
			}
		})
	}
}

// v4：http.DetectContentType 对 GBK 等非 UTF-8 文本也报 charset=utf-8，sniffMime 去掉它；
// 512B 截断在多字节字符中间时仍算 UTF-8。
func TestSniffMimeCharset(t *testing.T) {
	cut := []byte(strings.Repeat("中", 170)) // 510 字节
	cut = append(cut, "文"[:2]...)            // 末尾半个字符，共 512
	cases := []struct {
		name string
		head []byte
		want string
	}{
		{"ascii", []byte("hello world"), "text/plain; charset=utf-8"},
		{"utf-8 cjk", []byte("你好，世界"), "text/plain; charset=utf-8"},
		{"utf-8 cut mid-rune", cut, "text/plain; charset=utf-8"},
		{"gbk", []byte{0xC4, 0xE3, 0xBA, 0xC3, 0xCA, 0xC0, 0xBD, 0xE7}, "text/plain"},
		{"latin-1", []byte("caf\xe9 cr\xe8me br\xfbl\xe9e"), "text/plain"},
		{"png untouched", []byte("\x89PNG\r\n\x1a\n"), "image/png"},
		{"empty", nil, "text/plain; charset=utf-8"},
	}
	for _, c := range cases {
		if got := sniffMime(c.head); got != c.want {
			t.Errorf("%s: sniffMime = %q, want %q", c.name, got, c.want)
		}
	}
}
