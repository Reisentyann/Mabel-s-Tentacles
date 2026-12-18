// 文件：describer-go/image/visual_test.go —— cod-image v5 视觉字段单元测试
// 修改：2026-12-18（日期由 fresh-header.ps1 刷新）

package image

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"testing"

	"github.com/Reisentyann/Mabel-s-Tentacles/describer-go"
)

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func fill(w, h int, f func(x, y int) color.Color) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, f(x, y))
		}
	}
	return img
}

var (
	white = color.NRGBA{255, 255, 255, 255}
	black = color.NRGBA{0, 0, 0, 255}
	red   = color.NRGBA{230, 20, 30, 255}
	blue  = color.NRGBA{30, 60, 220, 255}
)

func analyze(t *testing.T, img image.Image) map[string]any {
	t.Helper()
	a, _ := descriptor{}.Analyze(describer.Input{Path: "v.png"}, encodePNG(t, img))
	if a == nil {
		t.Fatal("analyze returned nil")
	}
	return a
}

func TestElongation(t *testing.T) {
	cases := []struct {
		w, h int
		want float64
	}{
		{64, 64, 1}, {100, 2000, 20}, {2000, 100, 20}, {1920, 1080, 1.78},
	}
	for _, c := range cases {
		a := map[string]any{}
		sizeFacts(a, c.w, c.h)
		if got := a["cod-image-elongation"]; got != c.want {
			t.Fatalf("%dx%d elongation = %v, want %v", c.w, c.h, got, c.want)
		}
	}
}

func TestBgColor(t *testing.T) {
	// 白底右上红章：底色 white
	stamp := fill(200, 200, func(x, y int) color.Color {
		if x >= 150 && x < 185 && y >= 15 && y < 50 {
			return red
		}
		return white
	})
	if got := analyze(t, stamp)["cod-image-bg-color"]; got != "white" {
		t.Fatalf("white page bg = %v, want white", got)
	}
	// 黑底
	dark := fill(120, 80, func(x, y int) color.Color {
		if x > 40 && x < 80 && y > 20 && y < 60 {
			return white
		}
		return black
	})
	if got := analyze(t, dark)["cod-image-bg-color"]; got != "black" {
		t.Fatalf("dark bg = %v, want black", got)
	}
	// 左红右蓝对半：外圈没有占 60% 的颜色，不产出
	split := fill(100, 100, func(x, y int) color.Color {
		if x < 50 {
			return red
		}
		return blue
	})
	if got, ok := analyze(t, split)["cod-image-bg-color"]; ok {
		t.Fatalf("split image should have no bg-color, got %v", got)
	}
	// 全透明素材
	clear := fill(64, 64, func(x, y int) color.Color { return color.NRGBA{} })
	if got := analyze(t, clear)["cod-image-bg-color"]; got != "transparent" {
		t.Fatalf("transparent bg = %v, want transparent", got)
	}
}

func TestColorNames(t *testing.T) {
	cases := []struct {
		c    color.NRGBA
		want string
	}{
		{white, "white"}, {black, "black"}, {color.NRGBA{128, 128, 128, 255}, "gray"},
		{red, "red"}, {blue, "blue"}, {color.NRGBA{30, 180, 40, 255}, "green"},
		{color.NRGBA{250, 220, 20, 255}, "yellow"}, {color.NRGBA{250, 140, 20, 255}, "orange"},
		{color.NRGBA{120, 70, 30, 255}, "brown"}, {color.NRGBA{250, 170, 200, 255}, "pink"},
		{color.NRGBA{130, 40, 170, 255}, "purple"}, {color.NRGBA{20, 200, 210, 255}, "cyan"},
	}
	for _, c := range cases {
		lab := oklab(srgbLUT[c.c.R], srgbLUT[c.c.G], srgbLUT[c.c.B])
		if got := colorName(lab, 1); got != c.want {
			t.Errorf("colorName(%v) = %s, want %s", c.c, got, c.want)
		}
	}
}

func TestDetailBands(t *testing.T) {
	// 纯色：所有层能量 0
	flat := analyze(t, fill(128, 128, func(x, y int) color.Color { return white }))
	for _, k := range []string{"cod-image-detail-fine", "cod-image-detail-mid", "cod-image-detail-coarse"} {
		if v, ok := flat[k].(float64); !ok || v != 0 {
			t.Fatalf("flat %s = %v, want 0", k, flat[k])
		}
	}
	// 1px 棋盘：能量集中在最细层
	checker := analyze(t, fill(128, 128, func(x, y int) color.Color {
		if (x+y)%2 == 0 {
			return black
		}
		return white
	}))
	fine := checker["cod-image-detail-fine"].(float64)
	coarse := checker["cod-image-detail-coarse"].(float64)
	if fine < 20 || fine <= coarse*3 {
		t.Fatalf("checker fine=%v coarse=%v: fine band should dominate", fine, coarse)
	}
	// 8px 大方块：硬边在各尺度都有能量，粗层与细层同量级（棋盘的粗层几乎为 0）
	blocks := analyze(t, fill(128, 128, func(x, y int) color.Color {
		if (x/8+y/8)%2 == 0 {
			return black
		}
		return white
	}))
	bf := blocks["cod-image-detail-fine"].(float64)
	bc := blocks["cod-image-detail-coarse"].(float64)
	if bc < bf*0.5 || bc <= coarse*3 {
		t.Fatalf("8px blocks fine=%v coarse=%v (checker coarse=%v): coarse should be comparable to fine", bf, bc, coarse)
	}
	// 平滑正弦（周期 16px，无硬边）：能量落在粗层，细层很小
	sine := analyze(t, fill(128, 128, func(x, y int) color.Color {
		v := uint8(127.5 + 127.5*math.Sin(2*math.Pi*float64(x)/16))
		return color.NRGBA{v, v, v, 255}
	}))
	sf := sine["cod-image-detail-fine"].(float64)
	sc := sine["cod-image-detail-coarse"].(float64)
	if sc <= sf*2 {
		t.Fatalf("smooth sine fine=%v coarse=%v: coarse should dominate", sf, sc)
	}
}

// textPage 白底黑字近似：每 8 行一条文字行，行内 3 像素高、每 4 列一笔。
func textPage(w, h int) *image.NRGBA {
	return fill(w, h, func(x, y int) color.Color {
		if r := y % 8; r >= 2 && r <= 4 && x%4 == 1 {
			return black
		}
		return white
	})
}

func TestTextRatio(t *testing.T) {
	page := analyze(t, textPage(256, 256))
	if r := page["cod-image-text-ratio"].(float64); r < 0.9 {
		t.Fatalf("text page ratio = %v, want ≥0.9", r)
	}
	// 确定性伪随机噪声（照片纹理代理）：底子不平，不算文字
	seed := uint32(12345)
	noise := analyze(t, fill(256, 256, func(x, y int) color.Color {
		seed = seed*1664525 + 1013904223
		v := uint8(seed >> 24)
		return color.NRGBA{v, v, v, 255}
	}))
	if r := noise["cod-image-text-ratio"].(float64); r > 0.1 {
		t.Fatalf("noise ratio = %v, want ≤0.1", r)
	}
	// 纯白页
	blank := analyze(t, fill(256, 256, func(x, y int) color.Color { return white }))
	if r := blank["cod-image-text-ratio"].(float64); r != 0 {
		t.Fatalf("blank ratio = %v, want 0", r)
	}
	// 对半大色块：一刀切的边界不算文字
	half := analyze(t, fill(256, 256, func(x, y int) color.Color {
		if x < 128 {
			return black
		}
		return white
	}))
	if r := half["cod-image-text-ratio"].(float64); r > 0.1 {
		t.Fatalf("half split ratio = %v, want ≤0.1", r)
	}
}

func TestAnalysisDims(t *testing.T) {
	cases := []struct{ w, h, tw, th int }{
		{100, 100, 100, 100},   // 预算内不放大
		{1024, 1024, 256, 256}, // 等比缩到 6.5 万像素
		{1000, 20000, 57, 1145},
		{100, 100000, 32, 4096}, // 短边下限 32，长边上限 4096
	}
	for _, c := range cases {
		tw, th := analysisDims(c.w, c.h)
		if tw != c.tw || th != c.th {
			t.Errorf("analysisDims(%d,%d) = %d×%d, want %d×%d", c.w, c.h, tw, th, c.tw, c.th)
		}
	}
}

// BenchmarkVisual 1200 万像素照片尺寸的 v5 视觉分析耗时（不含解码）。
func BenchmarkVisual(b *testing.B) {
	img := textPage(4000, 3000)
	for b.Loop() {
		visualFacts(map[string]any{}, img, "png", nil)
	}
}

// 2×3 平面（宽 2 高 3），值按存储位置编号，验证 EXIF 方向变换。
func TestOriented(t *testing.T) {
	p := &plane{w: 2, h: 3, lab: make([][3]float64, 6), alpha: make([]float64, 6)}
	for i := range p.lab {
		p.lab[i][0] = float64(i) // 存储：0 1 / 2 3 / 4 5
	}
	vals := func(q *plane) []int {
		out := make([]int, len(q.lab))
		for i, c := range q.lab {
			out[i] = int(c[0])
		}
		return out
	}
	cases := []struct {
		o    int
		w, h int
		want []int
	}{
		{1, 2, 3, []int{0, 1, 2, 3, 4, 5}},
		{2, 2, 3, []int{1, 0, 3, 2, 5, 4}},
		{3, 2, 3, []int{5, 4, 3, 2, 1, 0}},
		{4, 2, 3, []int{4, 5, 2, 3, 0, 1}},
		{5, 3, 2, []int{0, 2, 4, 1, 3, 5}},
		{6, 3, 2, []int{4, 2, 0, 5, 3, 1}}, // 顺时针 90：显示左上 = 存储左下
		{7, 3, 2, []int{5, 3, 1, 4, 2, 0}},
		{8, 3, 2, []int{1, 3, 5, 0, 2, 4}}, // 逆时针 90：显示左上 = 存储右上
	}
	for _, c := range cases {
		q := p.oriented(c.o)
		if q.w != c.w || q.h != c.h {
			t.Fatalf("o=%d dims %d×%d, want %d×%d", c.o, q.w, q.h, c.w, c.h)
		}
		got := vals(q)
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("o=%d got %v, want %v", c.o, got, c.want)
			}
		}
	}
}
