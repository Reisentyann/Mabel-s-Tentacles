// 文件：describer-go/image/colorfield.go —— cod-image v5 空间颜色描述：分色余弦场 + 粗召回 token
// 修改：2026-12-18（日期由 fresh-header.ps1 刷新）

package image

// 回答“右上角有一块鲜艳的红色”“左边一大片蓝”“上面一条黑边”“四周暗中间亮”这类找图需求。
//
// 思路：把分析图按色名拆成若干“颜色密度场”，每个场投影到低阶二维余弦基上存下来。
// 查询“区域 q 里有多少颜色 c”就是场与 q 的内积；q 是矩形时余弦投影有闭式解，
// 所以任意位置、任意大小的查询框都能算，不依赖入库时的格子划分（见 cfBucket.mass）。
//
//   - 颜色之间互不干扰：白纸只在 white 场里，1% 的红章在 red 场里独占全部质量。
//   - 聚块权重：每个像素按周围方窗内的同色占比加权（smoothstep 过渡），零散碎点权重为 0，
//     “一整块红”与“同面积的一片红点”得以区分。方窗而非横纵十字窗：镂空印章的环形笔画
//     在十字窗里占比只有 0.3 左右，会被误当碎点压掉；方窗里约 0.4，能保住。
//   - 彩色按相对彩度平滑拆成 dull / vivid 两桶，暗红墙不会稀释鲜红印章。
//     两桶之和恒等于该颜色的总场，查“红色”时把两桶相加即可。相对彩度 = 彩度 ÷ 该色相在
//     sRGB 色域里能达到的最大彩度：青色最大只有约 0.15、蓝紫可到约 0.3，用绝对彩度会把
//     大面积暗蓝、暗绿的一部分漏进 vivid 桶，也会让纯青显得不够鲜艳。
//   - 余弦基只保留 1 ≤ u+v ≤ 3 的 9 个低阶项，空间分辨力约为画面的 1/3，
//     适合“大致位置”的模糊查询，不适合定位细节。
//
// 四条边的主色与明暗构图直接按像素统计后输出 token，不从余弦场反推（9 项基分不出 10% 的边条）。
// 全部计算确定性；阈值集中在 cfCfg。

import (
	"encoding/base64"
	"errors"
	"math"
)

// colorFieldConfig 空间颜色描述的全部阈值。当前值经已知真值的合成场景图评测调定
// （见 docs/change/开发交接-图片视觉字段.md），尚未在真实图片上标定。
type colorFieldConfig struct {
	MinArea            float64 // 单桶有效面积（聚块加权后）低于此值不存
	VividLo, VividHi   float64 // 相对彩度（÷ 该色相 sRGB 最大彩度）在 [Lo, Hi] 间从 dull smoothstep 过渡到 vivid
	WindowFrac         float64 // 聚块方窗半径 = 短边 × WindowFrac
	ClumpLo, ClumpHi   float64 // 方窗同色占比 ≤Lo 权重 0、≥Hi 权重 1，之间 smoothstep
	WindowMin          int     // 窗口半径下限（像素）
	WindowMax          int     // 窗口半径上限（像素）
	MinZoneMass        float64 // 粗分区内颜色质量达到此值才发区域 token
	MinZoneShare       float64 // 且需占该颜色总质量的此比例（滤掉低通重建漏到远处的质量）
	EdgeFrac           float64 // 边条厚度 = 短边 × EdgeFrac
	EdgeMinShare       float64 // 边条主色占比门槛
	LumaCenterDiff     float64 // 中心与外围 OKLab L 均值差门槛
	LumaTopBottomDiff  float64 // 上 1/4 与下 1/4 的 L 均值差门槛
	LumaMaxTransparent float64 // 透明像素占比超过此值不发明暗 token
}

var cfCfg = colorFieldConfig{
	MinArea:            0.002,
	VividLo:            0.45,
	VividHi:            0.70,
	WindowFrac:         0.025,
	ClumpLo:            0.15,
	ClumpHi:            0.35,
	WindowMin:          3,
	WindowMax:          7,
	MinZoneMass:        0.002,
	MinZoneShare:       0.15,
	EdgeFrac:           0.10,
	EdgeMinShare:       0.5,
	LumaCenterDiff:     0.11,
	LumaTopBottomDiff:  0.14,
	LumaMaxTransparent: 0.3,
}

const (
	colorFieldFormat = 1  // 描述符格式版本（首字节）
	nBuckets         = 21 // white/black/gray + 9 彩色 × {dull, vivid}
	cfHeader         = 13 // 格式 1 + 不透明占比 1 + 桶数 1 + 平均亮度 1 + 亮度场 9
	cfBucketBytes    = 11 // 桶号 1 + 面积平方根 1 + 余弦矩 9
)

// cfTerms 保留的 9 个余弦基项 (u, v)：1 ≤ u+v ≤ 3。
var cfTerms = [9][2]int{{1, 0}, {0, 1}, {2, 0}, {1, 1}, {0, 2}, {3, 0}, {2, 1}, {1, 2}, {0, 3}}

// cmaxByHue sRGB 色域在各色相（1° 一档）能达到的最大 OKLab 彩度。启动时扫 40³ 个 sRGB
// 网格点求得，再取 ±4° 邻域最大值补齐网格间隙。确定性，无手填常数。
var cmaxByHue = func() (t [360]float64) {
	const n = 40
	var raw [360]float64
	for r := 0; r < n; r++ {
		for g := 0; g < n; g++ {
			for b := 0; b < n; b++ {
				c := oklab(srgbLUT[r*255/(n-1)], srgbLUT[g*255/(n-1)], srgbLUT[b*255/(n-1)])
				C := math.Hypot(c[1], c[2])
				if C < 0.02 {
					continue
				}
				h := hueDeg(c)
				if C > raw[h] {
					raw[h] = C
				}
			}
		}
	}
	for h := range t {
		for d := -4; d <= 4; d++ {
			t[h] = math.Max(t[h], raw[(h+d+360)%360])
		}
	}
	return
}()

// hueDeg OKLab 色相角取整到 0-359。
func hueDeg(c [3]float64) int {
	h := math.Atan2(c[2], c[1]) * 180 / math.Pi
	if h < 0 {
		h += 360
	}
	return int(h) % 360
}

// relChroma 相对彩度：彩度 ÷ 该色相 sRGB 最大彩度，0-1。
func relChroma(c [3]float64) float64 {
	C := math.Hypot(c[1], c[2])
	m := cmaxByHue[hueDeg(c)]
	if m <= 0 {
		return 0
	}
	return math.Min(1, C/m)
}

// 色名在 colorNames 中的下标即像素标签；0-2 无彩色，3-11 彩色，12 透明。
var colorIndex = func() map[string]uint8 {
	m := make(map[string]uint8, len(colorNames))
	for i, n := range colorNames {
		m[n] = uint8(i)
	}
	return m
}()

const (
	labelTransparent = 12
	nLabels          = 13 // = len(colorNames)，数组长度需常量；init 校验
)

func init() {
	if len(colorNames) != nLabels || colorNames[labelTransparent] != "transparent" {
		panic("image: colorNames 与 nLabels / labelTransparent 不一致")
	}
}

// 标签 → 基础桶号；彩色返回 dull 桶号，vivid = dull + 1。
func baseBucket(lb uint8) (int, bool) {
	if lb < 3 {
		return int(lb), false
	}
	return 3 + 2*(int(lb)-3), true
}

// bucketLabel 桶号 → 色名标签；bucketVivid 是否 vivid 桶。
func bucketLabel(id int) int {
	if id < 3 {
		return id
	}
	return 3 + (id-3)/2
}

func bucketVivid(id int) bool { return id >= 3 && (id-3)%2 == 1 }

// cfBucket 一个颜色桶：有效面积占画布比例 + 9 个归一化余弦矩（∈[-1,1]）。
type cfBucket struct {
	id   int
	area float64
	m    [9]float64
}

// colorField 一张图的空间颜色描述。
type colorField struct {
	opaque   float64    // 不透明像素占比
	lumaMean float64    // 不透明区 alpha 加权 OKLab L 均值
	luma     [9]float64 // alpha·(L − 均值) 的 9 个余弦系数
	buckets  []cfBucket // 按桶号升序
}

// colorFieldFacts 产出 cod-image-color-field（描述符）与 cod-image-color-zones（粗召回 token）。
func colorFieldFacts(a map[string]any, p *plane) {
	f, labels := extractColorField(p)
	enc := f.encode()
	a["cod-image-color-field"] = base64.RawStdEncoding.EncodeToString(enc)
	// token 从解码后的量化值算，保证与存下的描述符一致
	dec, err := decodeColorField(enc)
	if err != nil {
		return
	}
	tokens := colorTokens(dec)
	tokens = append(tokens, edgeTokens(labels, p.w, p.h)...)
	tokens = append(tokens, lumaTokens(p, labels, dec.opaque)...)
	if len(tokens) > 0 {
		out := make([]any, len(tokens))
		for i, t := range tokens {
			out[i] = t
		}
		a["cod-image-color-zones"] = out
	}
}

// extractColorField 一趟扫描累加各桶与亮度的余弦投影。返回像素标签供边条统计复用。
func extractColorField(p *plane) (*colorField, []uint8) {
	w, h := p.w, p.h
	n := w * h
	labels := make([]uint8, n)
	chroma := make([]float64, n)
	opaqueN := 0
	for i := range labels {
		labels[i] = colorIndex[colorName(p.lab[i], p.alpha[i])]
		chroma[i] = relChroma(p.lab[i])
		if labels[i] != labelTransparent {
			opaqueN++
		}
	}

	r := clampInt(int(math.Round(cfCfg.WindowFrac*float64(minInt(w, h)))), cfCfg.WindowMin, cfCfg.WindowMax)
	share := boxShare(labels, w, h, r)
	clumpSpan := cfCfg.ClumpHi - cfCfg.ClumpLo

	cosX, cosY := cosTable(w), cosTable(h)
	var acc [nBuckets][4][4]float64 // [桶][v][u]
	var accL, accA [4][4]float64    // Σ α·L·φ、Σ α·φ
	var sumAL, sumA float64
	lo, span := cfCfg.VividLo, cfCfg.VividHi-cfCfg.VividLo

	for y := 0; y < h; y++ {
		var row [nBuckets][4]float64
		var rowL, rowA [4]float64
		for x := 0; x < w; x++ {
			i := y*w + x
			cx := &cosX[x]
			if al := p.alpha[i]; al > 0 {
				L := p.lab[i][0]
				sumAL += al * L
				sumA += al
				for u := 0; u < 4; u++ {
					rowL[u] += al * L * cx[u]
					rowA[u] += al * cx[u]
				}
			}
			lb := labels[i]
			if lb == labelTransparent {
				continue
			}
			// 聚块权重：实心块、细边条、镂空笔画≈1，零散碎点 0。
			s := math.Max(0, math.Min(1, (share[i]-cfCfg.ClumpLo)/clumpSpan))
			wt := s * s * (3 - 2*s)
			if wt == 0 {
				continue
			}
			b, chromatic := baseBucket(lb)
			if !chromatic {
				for u := 0; u < 4; u++ {
					row[b][u] += wt * cx[u]
				}
				continue
			}
			vf := math.Max(0, math.Min(1, (chroma[i]-lo)/span))
			vf = vf * vf * (3 - 2*vf)
			for u := 0; u < 4; u++ {
				row[b][u] += wt * (1 - vf) * cx[u]
				row[b+1][u] += wt * vf * cx[u]
			}
		}
		cy := &cosY[y]
		for v := 0; v < 4; v++ {
			for u := 0; u < 4; u++ {
				for b := 0; b < nBuckets; b++ {
					acc[b][v][u] += row[b][u] * cy[v]
				}
				accL[v][u] += rowL[u] * cy[v]
				accA[v][u] += rowA[u] * cy[v]
			}
		}
	}

	f := &colorField{opaque: float64(opaqueN) / float64(n)}
	if sumA > 0 {
		f.lumaMean = sumAL / sumA
	}
	for k, t := range cfTerms {
		u, v := t[0], t[1]
		f.luma[k] = (accL[v][u] - f.lumaMean*accA[v][u]) / float64(n)
	}
	for b := 0; b < nBuckets; b++ {
		dc := acc[b][0][0]
		area := dc / float64(n)
		if area < cfCfg.MinArea {
			continue
		}
		bk := cfBucket{id: b, area: area}
		for k, t := range cfTerms {
			bk.m[k] = acc[b][t[1]][t[0]] / dc
		}
		f.buckets = append(f.buckets, bk)
	}
	return f, labels
}

// boxShare 每个像素在 (2r+1)² 方窗内的同标签占比（画边按实际窗口面积）。
// 每个出现过的不透明标签建一张积分图，O(N × 标签数)。
func boxShare(labels []uint8, w, h, r int) []float64 {
	out := make([]float64, len(labels))
	stride := w + 1
	ii := make([]int32, stride*(h+1)) // 第 0 行、第 0 列恒为 0，各标签复用
	var present [nLabels]bool
	for _, l := range labels {
		present[l] = true
	}
	for c := uint8(0); c < nLabels; c++ {
		if !present[c] || c == labelTransparent {
			continue
		}
		for y := 0; y < h; y++ {
			var run int32
			for x := 0; x < w; x++ {
				if labels[y*w+x] == c {
					run++
				}
				ii[(y+1)*stride+x+1] = ii[y*stride+x+1] + run
			}
		}
		for y := 0; y < h; y++ {
			y0, y1 := maxInt(0, y-r), minInt(h, y+r+1)
			for x := 0; x < w; x++ {
				i := y*w + x
				if labels[i] != c {
					continue
				}
				x0, x1 := maxInt(0, x-r), minInt(w, x+r+1)
				sum := ii[y1*stride+x1] - ii[y0*stride+x1] - ii[y1*stride+x0] + ii[y0*stride+x0]
				out[i] = float64(sum) / float64((x1-x0)*(y1-y0))
			}
		}
	}
	return out
}

// cosTable 像素中心归一化坐标 (i+0.5)/n 上的 cos(uπx)，u = 0..3。
func cosTable(n int) [][4]float64 {
	t := make([][4]float64, n)
	for i := range t {
		x := (float64(i) + 0.5) / float64(n)
		for u := 0; u < 4; u++ {
			t[i][u] = math.Cos(float64(u) * math.Pi * x)
		}
	}
	return t
}

// encode 紧凑二进制：头 13 B + 每桶 11 B，最多 21 桶共 244 B。
func (f *colorField) encode() []byte {
	out := make([]byte, 0, cfHeader+cfBucketBytes*len(f.buckets))
	out = append(out, colorFieldFormat, q8(f.opaque), byte(len(f.buckets)), q8(f.lumaMean))
	for _, c := range f.luma {
		out = append(out, byte(qi8(c)))
	}
	for _, b := range f.buckets {
		out = append(out, byte(b.id), q8(math.Sqrt(b.area)))
		for _, m := range b.m {
			out = append(out, byte(qi8(m)))
		}
	}
	return out
}

var errBadColorField = errors.New("image: malformed color field")

func decodeColorField(b []byte) (*colorField, error) {
	if len(b) < cfHeader || b[0] != colorFieldFormat {
		return nil, errBadColorField
	}
	k := int(b[2])
	if k > nBuckets || len(b) != cfHeader+cfBucketBytes*k {
		return nil, errBadColorField
	}
	f := &colorField{opaque: float64(b[1]) / 255, lumaMean: float64(b[3]) / 255}
	for i := range f.luma {
		f.luma[i] = float64(int8(b[4+i])) / 127
	}
	for j := 0; j < k; j++ {
		o := cfHeader + cfBucketBytes*j
		id := int(b[o])
		if id >= nBuckets {
			return nil, errBadColorField
		}
		s := float64(b[o+1]) / 255
		bk := cfBucket{id: id, area: s * s}
		for i := range bk.m {
			bk.m[i] = float64(int8(b[o+2+i])) / 127
		}
		f.buckets = append(f.buckets, bk)
	}
	return f, nil
}

func q8(v float64) byte  { return byte(clampInt(int(math.Round(v*255)), 0, 255)) }
func qi8(v float64) int8 { return int8(clampInt(int(math.Round(v*127)), -127, 127)) }

// mass 估算本桶颜色落在归一化矩形 [x1,x2]×[y1,y2] 内的有效面积（占画布比例）。
// 低通重建 f ≈ Σ c_uv φ_uv / ‖φ_uv‖²，与矩形指示函数做内积；‖cos(uπx)‖² 在 u=0 时为 1，
// 否则为 1/2。乘 Fejér 窗 (1−u/4)(1−v/4) 抑制振铃。全图查询严格等于 area。
func (b cfBucket) mass(x1, y1, x2, y2 float64) float64 {
	sum := (x2 - x1) * (y2 - y1)
	for k, t := range cfTerms {
		u, v := t[0], t[1]
		w := cosIntegral(u, x1, x2) * cosIntegral(v, y1, y2) * basisNorm(u) * basisNorm(v) *
			(1 - float64(u)/4) * (1 - float64(v)/4)
		sum += b.m[k] * w
	}
	return math.Max(0, math.Min(b.area, b.area*sum))
}

// cosIntegral ∫[a,b] cos(uπx) dx。
func cosIntegral(u int, a, b float64) float64 {
	if u == 0 {
		return b - a
	}
	k := float64(u) * math.Pi
	return (math.Sin(k*b) - math.Sin(k*a)) / k
}

func basisNorm(u int) float64 {
	if u == 0 {
		return 1
	}
	return 2
}

// cfZones 粗召回分区（彼此重叠 20%，用户说的位置偏一点也能召回）。
var cfZones = []struct {
	name           string
	x1, y1, x2, y2 float64
}{
	{"tl", 0, 0, 0.6, 0.6},
	{"tr", 0.4, 0, 1, 0.6},
	{"bl", 0, 0.4, 0.6, 1},
	{"br", 0.4, 0.4, 1, 1},
	{"c", 0.2, 0.2, 0.8, 0.8},
}

// colorTokens 颜色 token："red"（有这个颜色）、"red-vivid"（有鲜艳的）、"red@tr"（右上有）。
func colorTokens(f *colorField) []string {
	var out []string
	for lb := 0; lb < labelTransparent; lb++ {
		var bs []cfBucket
		vivid := false
		for _, b := range f.buckets {
			if bucketLabel(b.id) == lb {
				bs = append(bs, b)
				vivid = vivid || bucketVivid(b.id)
			}
		}
		if len(bs) == 0 {
			continue
		}
		name := colorNames[lb]
		out = append(out, name)
		if vivid {
			out = append(out, name+"-vivid")
		}
		var total float64
		for _, b := range bs {
			total += b.area
		}
		for _, z := range cfZones {
			var m float64
			for _, b := range bs {
				m += b.mass(z.x1, z.y1, z.x2, z.y2)
			}
			if m >= cfCfg.MinZoneMass && m >= cfCfg.MinZoneShare*total {
				out = append(out, name+"@"+z.name)
			}
		}
	}
	return out
}

// edgeTokens 四条边条（厚度按短边）的主色："black@edge-top"。允许 transparent。
func edgeTokens(labels []uint8, w, h int) []string {
	t := maxInt(1, int(math.Round(cfCfg.EdgeFrac*float64(minInt(w, h)))))
	sides := []struct {
		name           string
		x0, y0, x1, y1 int
	}{
		{"top", 0, 0, w, t},
		{"bottom", 0, h - t, w, h},
		{"left", 0, 0, t, h},
		{"right", w - t, 0, w, h},
	}
	var out []string
	for _, s := range sides {
		var cnt [nLabels]int
		n := 0
		for y := maxInt(0, s.y0); y < s.y1; y++ {
			for x := maxInt(0, s.x0); x < s.x1; x++ {
				cnt[labels[y*w+x]]++
				n++
			}
		}
		best, bestN := 0, -1
		for i, c := range cnt { // colorNames 顺序，并列取先者
			if c > bestN {
				best, bestN = i, c
			}
		}
		if n > 0 && float64(bestN) >= cfCfg.EdgeMinShare*float64(n) {
			out = append(out, colorNames[best]+"@edge-"+s.name)
		}
	}
	return out
}

// lumaTokens 明暗构图："luma:center-bright" / "-center-dark" / "-top-dark" / "-bottom-dark"。
// 只统计不透明像素；透明占比过高（贴纸、抠图素材）不发。
func lumaTokens(p *plane, labels []uint8, opaque float64) []string {
	if 1-opaque > cfCfg.LumaMaxTransparent {
		return nil
	}
	w, h := p.w, p.h
	qh, qw := maxInt(1, h/4), maxInt(1, w/4)
	var cS, rS, tS, bS float64
	var cN, rN, tN, bN int
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*w + x
			if labels[i] == labelTransparent {
				continue
			}
			L := p.lab[i][0]
			if x >= qw && x < w-qw && y >= qh && y < h-qh {
				cS += L
				cN++
			} else {
				rS += L
				rN++
			}
			if y < qh {
				tS += L
				tN++
			}
			if y >= h-qh {
				bS += L
				bN++
			}
		}
	}
	var out []string
	if cN > 0 && rN > 0 {
		d := cS/float64(cN) - rS/float64(rN)
		if d >= cfCfg.LumaCenterDiff {
			out = append(out, "luma:center-bright")
		} else if -d >= cfCfg.LumaCenterDiff {
			out = append(out, "luma:center-dark")
		}
	}
	if tN > 0 && bN > 0 {
		d := bS/float64(bN) - tS/float64(tN)
		if d >= cfCfg.LumaTopBottomDiff {
			out = append(out, "luma:top-dark")
		} else if -d >= cfCfg.LumaTopBottomDiff {
			out = append(out, "luma:bottom-dark")
		}
	}
	return out
}
