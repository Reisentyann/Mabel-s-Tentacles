// 文件：describer-go/basic/basic.go —— cod-basic 插件：MIME 嗅探 / textish / 熵 / 文件名模式（一切文件必跑）
// 修改：2026-09-08（日期由 fresh-header.ps1 刷新）

// Package basic cod-basic 插件：一切文件必跑的确定性基础事实。
// 字段字典见 docs/元数据字段说明.md 第 4.1 节，键在此处字面量封闭。
package basic

import (
	"encoding/binary"
	"math"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Reisentyann/Mabel-s-Tentacles/describer-go"
)

func init() { describer.Register(descriptor{}) }

type descriptor struct{}

func (descriptor) Family() string { return "basic" }

// FamilyVersion=3：v1 首发；v2 textish 认定带 BOM 的 UTF-16 为文本
// （此前其高低位交替 NUL 被误判二进制，text 家族整体不跑）；
// v3 新增 cod-basic-executable（PE/ELF/Mach-O 魔数）与 name-pattern 增补 uuid-like；
// v4 修误判：mime 对非 UTF-8 文本不再标 charset=utf-8；mime-match 空文件不判、
// 大小写无关、文本类 MIME 互相宽容（含 svg）；executable 中 MZ 开头的文本、
// Java class（CAFEBABE）不再算可执行；name-pattern 相机规则收紧到 GoPro 真实命名、
// hashlike 大小写无关、无扩展名的版本号（report_v1.2）识别为 versioned。
func (descriptor) FamilyVersion() int                            { return 4 }
func (descriptor) Supports(string, []byte, describer.Basic) bool { return true }
func (descriptor) SPNamespaces() []string                        { return nil }
func (descriptor) Analyze(in describer.Input, _ []byte) (map[string]any, map[string]string) {
	a := map[string]any{}

	sniffed := sniffMime(in.Head)
	a["cod-basic-mime"] = sniffed
	if in.ExtMime != "" && len(in.Head) > 0 {
		if m, ok := mimeMatch(sniffed, in.ExtMime); ok {
			a["cod-basic-mime-match"] = m
		}
	}
	if !in.MTime.IsZero() {
		a["cod-basic-mtime"] = in.MTime.Unix()
	}
	a["cod-basic-textish"] = looksTexty(in.Head)
	a["cod-basic-executable"] = looksExecutable(in.Head)
	if len(in.Head) > 0 {
		a["cod-basic-entropy"] = describer.Round2(entropy(in.Head))
	}
	if p := namePattern(in.Path); p != "" {
		a["cod-basic-name-pattern"] = p
	}
	return a, nil
}

// mimeMatch 嗅探 MIME 与扩展名推断 MIME 的一致性。
// 嗅探失败（octet-stream）时无法判定，返回 ok=false 不落字段。
// 文本族宽容：json/yaml/xml/markdown 嗅探均为 text/plain，一方为
// text/plain 且另一方是文本类 MIME 即视为一致。
// 两边都是文本类 MIME 即视为一致（text/xml 与 application/xml 等），大小写无关。
func mimeMatch(sniffed, extMime string) (bool, bool) {
	s := strings.ToLower(strings.TrimSpace(strings.SplitN(sniffed, ";", 2)[0]))
	e := strings.ToLower(strings.TrimSpace(strings.SplitN(extMime, ";", 2)[0]))
	if s == "" || e == "" || s == "application/octet-stream" {
		return false, false
	}
	if s == e {
		return true, true
	}
	if isTextyMime(s) && isTextyMime(e) {
		return true, true
	}
	return false, true
}

func isTextyMime(m string) bool {
	return strings.HasPrefix(m, "text/") ||
		m == "application/json" || m == "application/xml" ||
		m == "application/yaml" || m == "application/x-yaml" ||
		m == "application/toml" || m == "application/javascript" ||
		m == "image/svg+xml"
}

// sniffMime 在 http.DetectContentType 基础上修正：它对一切无二进制特征的内容都报
// "text/plain; charset=utf-8"，GBK / latin-1 文本也不例外。头部不是合法 UTF-8 时
// 去掉 charset，编码交 text 插件判定（cod-text-encoding）。
func sniffMime(head []byte) string {
	m := http.DetectContentType(head)
	if m == "text/plain; charset=utf-8" && !validUTF8Prefix(head) {
		return "text/plain"
	}
	return m
}

// validUTF8Prefix 头部是否为合法 UTF-8；容忍末尾被 512B 截断的半个字符。
func validUTF8Prefix(b []byte) bool {
	// 找最后一个字符起始字节；若从它开始的字节不成完整字符，就是截断，去掉再判。
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				b = b[:i]
			}
			break
		}
	}
	return utf8.Valid(b)
}

// looksTexty 文本判定：无 NUL 字节且控制字符占比低（GBK 等非 UTF-8 文本也算文本，
// 编码细节由 text 插件处理）。带 BOM 的 UTF-16 例外——高低位交替 NUL 是其
// 正常形态，属文本，交 text 插件解码；无 BOM 的 UTF-16 无从确证，维持二进制判定。
func looksTexty(head []byte) bool {
	if len(head) == 0 {
		return true
	}
	if _, ok := describer.UTF16BOM(head); ok {
		return true
	}
	ctrl := 0
	for _, b := range head {
		if b == 0 {
			return false
		}
		if b < 0x09 || (b > 0x0D && b < 0x20) {
			ctrl++
		}
	}
	return float64(ctrl)/float64(len(head)) <= 0.15
}

// looksExecutable 可执行文件魔数：PE（MZ）/ ELF / Mach-O（含通用二进制）。
// 纯魔数判定，恒产 bool——"找出误存成数据目录的程序"与"伪装的exe"检索用。
func looksExecutable(head []byte) bool {
	if len(head) < 4 {
		return false
	}
	// PE / DOS 可执行：真实 PE 头里有大量 NUL，"MZ" 开头的纯文本不算。
	if head[0] == 'M' && head[1] == 'Z' {
		return !looksTexty(head)
	}
	if head[0] == 0x7F && head[1] == 'E' && head[2] == 'L' && head[3] == 'F' {
		return true
	}
	// CAFEBABE 同时是 Mach-O 通用二进制和 Java class 的魔数。后 4 字节在 fat 里是
	// 架构数（很小），在 class 里是 minor<<16|major（major ≥ 45），按此区分。
	if head[0] == 0xCA && head[1] == 0xFE && head[2] == 0xBA && head[3] == 0xBE {
		if len(head) < 8 {
			return false
		}
		n := binary.BigEndian.Uint32(head[4:8])
		return n > 0 && n < 45
	}
	macho := [][4]byte{
		{0xFE, 0xED, 0xFA, 0xCE}, {0xCE, 0xFA, 0xED, 0xFE}, // 32 位（BE/LE）
		{0xFE, 0xED, 0xFA, 0xCF}, {0xCF, 0xFA, 0xED, 0xFE}, // 64 位（BE/LE）
	}
	for _, m := range macho {
		if head[0] == m[0] && head[1] == m[1] && head[2] == m[2] && head[3] == m[3] {
			return true
		}
	}
	return false
}

// entropy 香农熵（bits/byte，0-8）。
func entropy(b []byte) float64 {
	if len(b) == 0 {
		return 0
	}
	var freq [256]int
	for _, x := range b {
		freq[x]++
	}
	h := 0.0
	n := float64(len(b))
	for _, c := range freq {
		if c == 0 {
			continue
		}
		p := float64(c) / n
		h -= p * math.Log2(p)
	}
	return h
}

var (
	// GoPro 真实命名：GOPR0001、GP010001、GH010001、GX010001。
	reCamera      = regexp.MustCompile(`(?i)^(img[_-]?\d+|dsc[_-]?\d+|dji_?\d+|pxl_?~?\d+|gopr\d{4}|g[phx]\d{6}|mvi_?\d+)`)
	reScreenshot  = regexp.MustCompile(`(?i)(screenshot|screen[_ -]?shot|screen[_ -]?capture|截屏|截图|屏幕截图)`)
	reTimestamped = regexp.MustCompile(`\d{4}[-_.]\d{1,2}[-_.]\d{1,2}|\d{8}[_-]\d{6}`)
	reHashlike    = regexp.MustCompile(`(?i)^[0-9a-f]{16,}$`)
	reUUIDlike    = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	reVersioned   = regexp.MustCompile(`(?i)[._-]v?\d+\.\d+(\.\d+)*$`)
)

// namePattern 文件名模式（纯正则，可复现）。判定顺序即优先级。
func namePattern(path string) string {
	name := filepath.Base(path)
	base := strings.TrimSuffix(name, filepath.Ext(path))
	switch {
	case reCamera.MatchString(base):
		return "camera"
	case reScreenshot.MatchString(base):
		return "screenshot"
	case reTimestamped.MatchString(base):
		return "timestamped"
	case reUUIDlike.MatchString(base):
		return "uuid-like"
	case reVersioned.MatchString(base), reVersioned.MatchString(name): // report_v1.2 的 ".2" 不是扩展名
		return "versioned"
	case reHashlike.MatchString(base):
		return "hashlike"
	default:
		return "plain"
	}
}
