// 文件：describer-go/image/colorfield_test.go —— 空间颜色描述（分色余弦场 + token）单元测试
// 修改：2026-12-18（日期由 fresh-header.ps1 刷新）

package image

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"math"
	"testing"
)

// field 取出 Analyze 产出的描述符并解码。
func field(t *testing.T, a map[string]any) *colorField {
	t.Helper()
	s, ok := a["cod-image-color-field"].(string)
	if !ok {
		t.Fatalf("missing color-field: %v", a)
	}
	raw, err := base64.RawStdEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	f, err := decodeColorField(raw)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func tokens(a map[string]any) map[string]bool {
	set := map[string]bool{}
	if ts, ok := a["cod-image-color-zones"].([]any); ok {
		for _, t := range ts {
			set[t.(string)] = true
		}
	}
	return set
}

func (f *colorField) bucket(id int) (cfBucket, bool) {
	for _, b := range f.buckets {
		if b.id == id {
			return b, true
		}
	}
	return cfBucket{}, false
}

const (
	bkBlack    = 1
	bkRedDull  = 3
	bkRedVivid = 4
)

func want(t *testing.T, set map[string]bool, has []string, hasNot []string) {
	t.Helper()
	for _, k := range has {
		if !set[k] {
			t.Errorf("missing token %q in %v", k, set)
		}
	}
	for _, k := range hasNot {
		if set[k] {
			t.Errorf("unexpected token %q in %v", k, set)
		}
	}
}

// 白底右上 1.8% 实心红章：只有 red 场有它，位置指向右上。
func TestColorFieldStampTopRight(t *testing.T) {
	a := analyze(t, fill(256, 256, func(x, y int) color.Color {
		if x >= 203 && x < 237 && y >= 16 && y < 50 {
			return red
		}
		return white
	}))
	want(t, tokens(a), []string{"red", "red-vivid", "red@tr", "white", "white@edge-top"}, []string{"red@bl"})
	b, ok := field(t, a).bucket(bkRedVivid)
	if !ok {
		t.Fatal("vivid red bucket missing")
	}
	tr := b.mass(0.5, 0, 1, 0.5)
	bl := b.mass(0, 0.5, 0.5, 1)
	t.Logf("stamp area=%.4f TR=%.4f BL=%.4f", b.area, tr, bl)
	if tr < 0.6*b.area || bl > 0.1*b.area {
		t.Fatalf("stamp mass TR=%v BL=%v area=%v: should concentrate top-right", tr, bl, b.area)
	}
}

// 镂空红章（外环 + 中心圆点，约占 1%）在 1200×900 原图缩到分析图后，环宽只剩约 4 像素，
// 仍应被认作右上的鲜红块，不能被聚块权重当碎点压掉。
func TestColorFieldHollowStamp(t *testing.T) {
	a := analyze(t, fill(1200, 900, func(x, y int) color.Color {
		if d := math.Hypot(float64(x-1030), float64(y-130)); d < 80 && d > 62 || d < 30 {
			return red
		}
		return white
	}))
	want(t, tokens(a), []string{"red", "red-vivid", "red@tr"}, []string{"red@bl"})
	b, ok := field(t, a).bucket(bkRedVivid)
	if !ok {
		t.Fatal("vivid red bucket missing")
	}
	t.Logf("hollow stamp area=%.4f TR=%.4f", b.area, b.mass(0.5, 0, 1, 0.5))
	if b.area < 0.005 {
		t.Fatalf("hollow stamp effective area %v too small (true ≈0.010)", b.area)
	}
}

// 同面积的 2×2 红点散在右上：聚块权重把它们压到存储阈值以下。
func TestColorFieldScatteredDotsSuppressed(t *testing.T) {
	img := fill(256, 256, func(x, y int) color.Color { return white })
	seed := uint32(2026)
	for n := 0; n < 295; n++ { // 295 × 4 ≈ 1.8%
		seed = seed*1664525 + 1013904223
		x := 128 + int(seed>>16)%126
		seed = seed*1664525 + 1013904223
		y := int(seed>>16) % 126
		for dy := 0; dy < 2; dy++ {
			for dx := 0; dx < 2; dx++ {
				img.Set(x+dx, y+dy, red)
			}
		}
	}
	a := analyze(t, img)
	f := field(t, a)
	if b, ok := f.bucket(bkRedVivid); ok {
		t.Fatalf("scattered dots should be suppressed, got vivid red area %v", b.area)
	}
	want(t, tokens(a), nil, []string{"red", "red@tr"})
}

// 左下大面积暗红墙 + 右上小鲜红章：两者分在 dull / vivid 两桶，互不稀释。
func TestColorFieldDullVividSeparated(t *testing.T) {
	dull := color.NRGBA{120, 80, 80, 255}
	a := analyze(t, fill(256, 256, func(x, y int) color.Color {
		switch {
		case x < 128 && y >= 128:
			return dull
		case x >= 203 && x < 237 && y >= 16 && y < 50:
			return red
		}
		return white
	}))
	f := field(t, a)
	d, ok := f.bucket(bkRedDull)
	if !ok || d.area < 0.15 {
		t.Fatalf("dull red bucket = %+v ok=%v, want large area", d, ok)
	}
	v, ok := f.bucket(bkRedVivid)
	if !ok {
		t.Fatal("vivid red bucket missing")
	}
	if tr, bl := v.mass(0.5, 0, 1, 0.5), v.mass(0, 0.5, 0.5, 1); tr < 0.6*v.area || bl > 0.2*v.area {
		t.Fatalf("vivid red TR=%v BL=%v area=%v: dull wall leaked into vivid bucket", tr, bl, v.area)
	}
	if v.area > 0.03 {
		t.Fatalf("vivid area %v: dull wall counted as vivid", v.area)
	}
}

// 顶部 12% 黑边 + 白底：边条 token 与上方质量集中。
func TestColorFieldTopBar(t *testing.T) {
	a := analyze(t, fill(256, 256, func(x, y int) color.Color {
		if y < 31 {
			return black
		}
		return white
	}))
	want(t, tokens(a), []string{"black@edge-top", "white@edge-bottom", "black@tl", "black@tr"}, []string{"black@bl", "black@br"})
	b, ok := field(t, a).bucket(bkBlack)
	if !ok {
		t.Fatal("black bucket missing")
	}
	if top := b.mass(0, 0, 1, 0.25); top < 0.7*b.area {
		t.Fatalf("black top-quarter mass %v of area %v", top, b.area)
	}
}

// 四周暗中间亮。
func TestColorFieldVignette(t *testing.T) {
	a := analyze(t, fill(256, 256, func(x, y int) color.Color {
		dx, dy := float64(x-128)/256, float64(y-128)/256
		v := uint8(20 + 220*math.Exp(-(dx*dx+dy*dy)/(2*0.15*0.15)))
		return color.NRGBA{v, v, v, 255}
	}))
	want(t, tokens(a), []string{"luma:center-bright"}, []string{"luma:center-dark", "luma:top-dark", "luma:bottom-dark"})
}

// 透明背景上的蓝色贴纸：边条为 transparent，不发明暗构图 token。
func TestColorFieldSticker(t *testing.T) {
	a := analyze(t, fill(256, 256, func(x, y int) color.Color {
		if x >= 64 && x < 192 && y >= 64 && y < 192 {
			return blue
		}
		return color.NRGBA{}
	}))
	set := tokens(a)
	want(t, set, []string{"blue", "blue@c", "transparent@edge-top"}, []string{"transparent"})
	for k := range set {
		if len(k) > 5 && k[:5] == "luma:" {
			t.Fatalf("sticker should have no luma token, got %q", k)
		}
	}
}

// 竖长图：外圈按短边取后，长漫画的白边能认出底色。
func TestBgColorLongImage(t *testing.T) {
	a := analyze(t, fill(100, 1000, func(x, y int) color.Color {
		if x >= 8 && x < 92 && y%200 >= 8 && y%200 < 192 {
			return color.NRGBA{90, 110, 160, 255}
		}
		return white
	}))
	if bg := a["cod-image-bg-color"]; bg != "white" {
		t.Fatalf("long comic bg = %v, want white", bg)
	}
}

// 确定性、载荷上限、编解码往返、全图质量守恒。
func TestColorFieldCodec(t *testing.T) {
	// 8px 彩色方块噪声：尽量多的桶都活跃
	seed := uint32(7)
	pal := []color.NRGBA{white, black, {128, 128, 128, 255}, red, {120, 80, 80, 255}, blue, {60, 70, 110, 255},
		{30, 180, 40, 255}, {80, 110, 80, 255}, {250, 220, 20, 255}, {250, 140, 20, 255}, {120, 70, 30, 255},
		{250, 170, 200, 255}, {130, 40, 170, 255}, {20, 200, 210, 255}}
	cells := make([]color.NRGBA, 32*32)
	for i := range cells {
		seed = seed*1664525 + 1013904223
		cells[i] = pal[int(seed>>16)%len(pal)]
	}
	img := fill(256, 256, func(x, y int) color.Color { return cells[(y/8)*32+x/8] })

	a1, a2 := analyze(t, img), analyze(t, img)
	s1, s2 := a1["cod-image-color-field"].(string), a2["cod-image-color-field"].(string)
	if s1 != s2 {
		t.Fatal("color-field not deterministic")
	}
	raw, _ := base64.RawStdEncoding.DecodeString(s1)
	if len(raw) > cfHeader+cfBucketBytes*nBuckets || len(raw) > 256 {
		t.Fatalf("payload %d bytes exceeds budget", len(raw))
	}
	f := field(t, a1)
	t.Logf("payload %d B (base64 %d chars), %d buckets", len(raw), len(s1), len(f.buckets))
	if !bytes.Equal(f.encode(), raw) {
		t.Fatal("decode→encode not byte-identical")
	}
	for _, b := range f.buckets {
		if got := b.mass(0, 0, 1, 1); math.Abs(got-b.area) > 1e-12 {
			t.Fatalf("bucket %d full-image mass %v != area %v", b.id, got, b.area)
		}
	}
	if _, err := decodeColorField(raw[:len(raw)-1]); err == nil {
		t.Fatal("truncated descriptor should fail to decode")
	}
}

var _ = image.Rect
