// 文件：describer-go/image/visual.go —— cod-image v5 视觉字段：分析图预处理 + 底色 / 多尺度细节 / 文字密度
// 修改：2026-12-18（日期由 fresh-header.ps1 刷新）

package image

// 设计见 docs/图片检索设计.md。与 image.go 的 128×128 步长采样相互独立：
// 旧 30 个字段口径不变，新字段统一走这里的“分析图”。
//
// 分析图：
//  1. 面积超采样缩放到像素预算（约 6.5 万像素，保持宽高比，不放大）。
//     每个目标像素在其覆盖的源矩形内取 ≤3×3 个分层采样点平均，
//     小红章、细线不会像步长采样那样被整块跳过。
//  2. 平均在线性光下进行（sRGB → 线性查表），alpha 加权。
//  3. 转 OKLab（Ottosson 2020，感知均匀），颜色命名与亮度都在 OKLab 上做。
//  4. JPEG 按 EXIF Orientation 校正方向（标准库解码不处理方向）。
//
// 全部计算确定性：无随机数、无 map 迭代顺序依赖。

import (
	"bytes"
	"image"
	"math"

	"github.com/rwcarlsen/goexif/exif"

	"github.com/Reisentyann/Mabel-s-Tentacles/describer-go"
)

const (
	analysisBudget   = 65536 // 分析图像素预算
	analysisMinShort = 32    // 极端长图的短边下限（不超过原图短边）
	analysisMaxLong  = 4096  // 长边上限，防极端长图把分析图撑大
	analysisTaps     = 3     // 每轴超采样点数上限

	bgRingFrac  = 0.04 // 底色取样外圈宽度（占各边比例）
	bgMinShare  = 0.6  // 外圈众数色名占比门槛，不足视为无明确底色
	textTile    = 16   // 文字密度分块边长（分析图像素）
	detailLevel = 3    // 金字塔层数：fine / mid / coarse
)

// plane 分析图：OKLab 颜色 + alpha（0-1）。全透明像素的 lab 为零值。
type plane struct {
	w, h  int
	lab   [][3]float64
	alpha []float64
}

var srgbLUT = func() (t [256]float64) {
	for i := range t {
		c := float64(i) / 255
		if c <= 0.04045 {
			t[i] = c / 12.92
		} else {
			t[i] = math.Pow((c+0.055)/1.055, 2.4)
		}
	}
	return
}()

// visualFacts 产出 v5 视觉字段（底色 / 多尺度细节 / 文字密度）。
func visualFacts(a map[string]any, img image.Image, format string, full []byte) {
	p := buildPlane(img)
	if p == nil {
		return
	}
	if format == "jpeg" {
		p = p.oriented(exifOrientation(full))
	}
	if bg, ok := bgColor(p); ok {
		a["cod-image-bg-color"] = bg
	}
	colorFieldFacts(a, p) // 空间颜色描述（colorfield.go）
	lum := p.lightness()
	fine := detailFacts(a, lum, p.w, p.h)
	if fine != nil {
		if r, ok := textRatio(lum, fine, p.w, p.h); ok {
			a["cod-image-text-ratio"] = describer.Round2(r)
		}
	}
}

// analysisDims 分析图尺寸：按面积预算等比缩小，不放大。
func analysisDims(w, h int) (int, int) {
	s := math.Sqrt(float64(analysisBudget) / (float64(w) * float64(h)))
	if s >= 1 {
		return w, h
	}
	tw := int(math.Round(float64(w) * s))
	th := int(math.Round(float64(h) * s))
	// 极端长图：保证短边至少 analysisMinShort（不超过原图），长边按比例。
	if tw < analysisMinShort && w > tw {
		tw = minInt(w, analysisMinShort)
		th = int(math.Round(float64(h) * float64(tw) / float64(w)))
	}
	if th < analysisMinShort && h > th {
		th = minInt(h, analysisMinShort)
		tw = int(math.Round(float64(w) * float64(th) / float64(h)))
	}
	return clampInt(tw, 1, analysisMaxLong), clampInt(th, 1, analysisMaxLong)
}

// buildPlane 线性光 + alpha 加权的面积超采样缩放，结果转 OKLab。
func buildPlane(img image.Image) *plane {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	tw, th := analysisDims(w, h)
	fx := float64(w) / float64(tw)
	fy := float64(h) / float64(th)
	nx := clampInt(int(math.Ceil(fx)), 1, analysisTaps)
	ny := clampInt(int(math.Ceil(fy)), 1, analysisTaps)
	cnt := float64(nx * ny)

	p := &plane{w: tw, h: th, lab: make([][3]float64, tw*th), alpha: make([]float64, tw*th)}
	for ty := 0; ty < th; ty++ {
		for tx := 0; tx < tw; tx++ {
			var sr, sg, sb, sa float64
			for j := 0; j < ny; j++ {
				sy := b.Min.Y + clampInt(int((float64(ty)+(float64(j)+0.5)/float64(ny))*fy), 0, h-1)
				for i := 0; i < nx; i++ {
					sx := b.Min.X + clampInt(int((float64(tx)+(float64(i)+0.5)/float64(nx))*fx), 0, w-1)
					r, g, bb, al := img.At(sx, sy).RGBA()
					if al == 0 {
						continue
					}
					af := float64(al) / 0xffff
					// RGBA() 返回预乘值：除以 alpha 还原直通色再查线性表
					sr += srgbLUT[unpremul(r, al)] * af
					sg += srgbLUT[unpremul(g, al)] * af
					sb += srgbLUT[unpremul(bb, al)] * af
					sa += af
				}
			}
			k := ty*tw + tx
			p.alpha[k] = sa / cnt
			if sa > 0 {
				p.lab[k] = oklab(sr/sa, sg/sa, sb/sa)
			}
		}
	}
	return p
}

func unpremul(c, a uint32) int {
	return clampInt(int(float64(c)*255/float64(a)+0.5), 0, 255)
}

// oklab 线性 sRGB → OKLab（Björn Ottosson, 2020）。L 0-1。
func oklab(r, g, b float64) [3]float64 {
	l := math.Cbrt(0.4122214708*r + 0.5363325363*g + 0.0514459929*b)
	m := math.Cbrt(0.2119034982*r + 0.6806995451*g + 0.1073969566*b)
	s := math.Cbrt(0.0883024619*r + 0.2817188376*g + 0.6299787005*b)
	return [3]float64{
		0.2104542553*l + 0.7936177850*m - 0.0040720468*s,
		1.9779984951*l - 2.4285922050*m + 0.4505937099*s,
		0.0259040371*l + 0.7827717662*m - 0.8086757660*s,
	}
}

// exifOrientation 读 EXIF Orientation（1-8），缺失或非法按 1。
func exifOrientation(full []byte) int {
	x, err := exif.Decode(bytes.NewReader(full))
	if err != nil {
		return 1
	}
	tag, err := x.Get(exif.Orientation)
	if err != nil {
		return 1
	}
	v, err := tag.Int(0)
	if err != nil || v < 1 || v > 8 {
		return 1
	}
	return v
}

// oriented 按 EXIF Orientation 把分析图变换到显示方向。
// 2 水平翻转 / 3 旋转 180 / 4 垂直翻转 / 5 主对角转置 / 6 顺时针 90 / 7 副对角转置 / 8 逆时针 90。
func (p *plane) oriented(o int) *plane {
	if o <= 1 || o > 8 {
		return p
	}
	w, h := p.w, p.h
	nw, nh := w, h
	if o >= 5 {
		nw, nh = h, w
	}
	q := &plane{w: nw, h: nh, lab: make([][3]float64, nw*nh), alpha: make([]float64, nw*nh)}
	for y := 0; y < nh; y++ {
		for x := 0; x < nw; x++ {
			var sx, sy int
			switch o {
			case 2:
				sx, sy = w-1-x, y
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sx, sy = x, h-1-y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			q.lab[y*nw+x] = p.lab[sy*w+sx]
			q.alpha[y*nw+x] = p.alpha[sy*w+sx]
		}
	}
	return q
}

// lightness OKLab L 合成到白底（透明区按白纸看待），供细节与文字分析。
func (p *plane) lightness() []float64 {
	out := make([]float64, len(p.alpha))
	for i, c := range p.lab {
		al := p.alpha[i]
		out[i] = c[0]*al + (1 - al)
	}
	return out
}

// colorNames 色名全集，同时是众数并列时的确定性优先序。
var colorNames = []string{
	"white", "black", "gray", "red", "orange", "yellow", "green",
	"cyan", "blue", "purple", "pink", "brown", "transparent",
}

// colorName OKLCH 基本色名（Berlin–Kay 11 色 + transparent）。
// 色相边界按 OKLCH 下 sRGB 原色位置划分：红≈29°、橙≈70°、黄≈110°、绿≈142°、青≈195°、蓝≈264°、紫≈328°。
func colorName(c [3]float64, alpha float64) string {
	if alpha < 0.5 {
		return "transparent"
	}
	L := c[0]
	C := math.Hypot(c[1], c[2])
	if C < 0.04 {
		switch {
		case L >= 0.92:
			return "white"
		case L <= 0.25:
			return "black"
		default:
			return "gray"
		}
	}
	h := math.Atan2(c[2], c[1]) * 180 / math.Pi
	if h < 0 {
		h += 360
	}
	switch {
	case h < 45 || h >= 345:
		if L > 0.7 {
			return "pink"
		}
		return "red"
	case h < 85:
		if L < 0.6 {
			return "brown"
		}
		return "orange"
	case h < 120:
		if L < 0.55 {
			return "brown"
		}
		return "yellow"
	case h < 180:
		return "green"
	case h < 230:
		return "cyan"
	case h < 300:
		return "blue"
	default:
		if L > 0.75 {
			return "pink"
		}
		return "purple"
	}
}

// bgColor 底色：外圈像素色名的众数，占比 ≥60% 才认定。
// 外圈厚度统一取短边的 4%：按各边比例取时，竖长图的上下边带会厚到伸进画面内容（长漫画因此不产出底色）。
func bgColor(p *plane) (string, bool) {
	rw := maxInt(1, int(math.Round(float64(minInt(p.w, p.h))*bgRingFrac)))
	rh := rw
	counts := make(map[string]int, len(colorNames))
	n := 0
	for y := 0; y < p.h; y++ {
		for x := 0; x < p.w; x++ {
			if x >= rw && x < p.w-rw && y >= rh && y < p.h-rh {
				continue
			}
			k := y*p.w + x
			counts[colorName(p.lab[k], p.alpha[k])]++
			n++
		}
	}
	best, bestN := "", 0
	for _, name := range colorNames { // 固定顺序遍历，并列取先者
		if counts[name] > bestN {
			best, bestN = name, counts[name]
		}
	}
	if n == 0 || float64(bestN) < bgMinShare*float64(n) {
		return "", false
	}
	return best, true
}

// detailFacts 拉普拉斯金字塔（Burt & Adelson 1983）各层带通能量。
// 第 k 层带通 = G_k − blur(G_k)，G_{k+1} = 下采样(blur(G_k))。
// 输出各层带通 RMS × 100（L 为 0-1 尺度）。返回最细层带通，供文字密度复用；
// 分析图过小（<5 像素）时停止，之后的层不产出。
func detailFacts(a map[string]any, lum []float64, w, h int) []float64 {
	names := [detailLevel]string{"fine", "mid", "coarse"}
	g := lum
	var fine []float64
	for lvl := 0; lvl < detailLevel; lvl++ {
		if w < 5 || h < 5 {
			break
		}
		bl := blur5(g, w, h)
		band := make([]float64, len(g))
		var e float64
		for i := range g {
			d := g[i] - bl[i]
			band[i] = d
			e += d * d
		}
		a["cod-image-detail-"+names[lvl]] = describer.Round2(math.Sqrt(e/float64(len(g))) * 100)
		if lvl == 0 {
			fine = band
		}
		g, w, h = decimate(bl, w, h)
	}
	return fine
}

// blur5 可分离二项核 [1 4 6 4 1]/16，边界钳位。
func blur5(src []float64, w, h int) []float64 {
	k := [5]float64{1, 4, 6, 4, 1}
	tmp := make([]float64, w*h)
	out := make([]float64, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var s float64
			for i := -2; i <= 2; i++ {
				s += k[i+2] * src[y*w+clampInt(x+i, 0, w-1)]
			}
			tmp[y*w+x] = s / 16
		}
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var s float64
			for i := -2; i <= 2; i++ {
				s += k[i+2] * tmp[clampInt(y+i, 0, h-1)*w+x]
			}
			out[y*w+x] = s / 16
		}
	}
	return out
}

// decimate 隔点下采样（输入应已低通）。
func decimate(src []float64, w, h int) ([]float64, int, int) {
	nw, nh := (w+1)/2, (h+1)/2
	out := make([]float64, nw*nh)
	for y := 0; y < nh; y++ {
		for x := 0; x < nw; x++ {
			out[y*nw+x] = src[(2*y)*w+2*x]
		}
	}
	return out, nw, nh
}

// textRatio 文字密度（实验字段）：16×16 分块中“像文字”的块占比。
// 只统计完整分块；一个完整分块都没有时不产出。
func textRatio(lum, fine []float64, w, h int) (float64, bool) {
	tiles, hits := 0, 0
	for y0 := 0; y0+textTile <= h; y0 += textTile {
		for x0 := 0; x0+textTile <= w; x0 += textTile {
			tiles++
			if textLikeTile(lum, fine, w, x0, y0) {
				hits++
			}
		}
	}
	if tiles == 0 {
		return 0, false
	}
	return float64(hits) / float64(tiles), true
}

// textLikeTile 文字块判定：Otsu 二分后
//   - 两类亮度差 ≥0.3（字与底分得开）
//   - 少数类占 4%-45%（墨迹稀疏，排除对半分的噪声/大色块边界）
//   - 多数类标准差 ≤0.06（底子平，排除照片纹理）
//   - 细尺度带通 RMS ≥0.03（有笔画级细节，排除大块平滑过渡）
//
// 线稿、表格线也会命中；字段只区分“像文档/截图”与“像照片”，不做 OCR。
func textLikeTile(lum, fine []float64, w, x0, y0 int) bool {
	const bins = 64
	var hist [bins]float64
	binOf := func(v float64) int { return clampInt(int(v*(bins-1)+0.5), 0, bins-1) }
	var sumAll float64
	for y := y0; y < y0+textTile; y++ {
		for x := x0; x < x0+textTile; x++ {
			b := binOf(lum[y*w+x])
			hist[b]++
			sumAll += float64(b)
		}
	}
	n := float64(textTile * textTile)
	// Otsu：最大化类间方差
	best, bestT := 0.0, -1
	var w0, s0 float64
	for t := 0; t < bins-1; t++ {
		w0 += hist[t]
		s0 += float64(t) * hist[t]
		w1 := n - w0
		if w0 == 0 || w1 == 0 {
			continue
		}
		d := s0/w0 - (sumAll-s0)/w1
		if between := w0 * w1 * d * d; between > best {
			best, bestT = between, t
		}
	}
	if bestT < 0 {
		return false // 单一亮度，平块
	}
	var n0, n1, m0, m1, q0, q1, fe float64
	for y := y0; y < y0+textTile; y++ {
		for x := x0; x < x0+textTile; x++ {
			v := lum[y*w+x]
			if binOf(v) <= bestT {
				n0++
				m0 += v
				q0 += v * v
			} else {
				n1++
				m1 += v
				q1 += v * v
			}
			f := fine[y*w+x]
			fe += f * f
		}
	}
	m0, m1 = m0/n0, m1/n1
	std0 := math.Sqrt(math.Max(0, q0/n0-m0*m0))
	std1 := math.Sqrt(math.Max(0, q1/n1-m1*m1))
	minority, majStd := n0/n, std1
	if n0 > n1 {
		minority, majStd = n1/n, std0
	}
	return math.Abs(m1-m0) >= 0.3 &&
		minority >= 0.04 && minority <= 0.45 &&
		majStd <= 0.06 &&
		math.Sqrt(fe/n) >= 0.03
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
