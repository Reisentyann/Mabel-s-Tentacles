// 文件：describer-go/image/guard_test.go —— cod-image 内存防护测试（超限尺寸早退 / GIF 帧数块扫描）

package image

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"testing"

	"github.com/Reisentyann/Mabel-s-Tentacles/describer-go"
)

// pngChunk 组装一个 PNG 块（长度 + 类型 + 数据 + CRC）。
func pngChunk(typ string, data []byte) []byte {
	out := make([]byte, 0, 12+len(data))
	var lenb [4]byte
	binary.BigEndian.PutUint32(lenb[:], uint32(len(data)))
	out = append(out, lenb[:]...)
	out = append(out, typ...)
	out = append(out, data...)
	var crcb [4]byte
	binary.BigEndian.PutUint32(crcb[:], crc32.ChecksumIEEE(out[4:8+len(data)]))
	return append(out, crcb[:]...)
}

// headerOnlyPNG 手工构造只有合法 IHDR、IDAT 为垃圾数据的 PNG。
// DecodeConfig 只读 IHDR 就能拿到声明尺寸；全量 Decode 会在 zlib 头处失败（不分配像素缓冲）。
func headerOnlyPNG(w, h uint32) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // truecolor RGB
	out := []byte("\x89PNG\r\n\x1a\n")
	out = append(out, pngChunk("IHDR", ihdr)...)
	out = append(out, pngChunk("IDAT", []byte{0xde, 0xad, 0xbe, 0xef})...)
	out = append(out, pngChunk("IEND", nil)...)
	return out
}

var sizeKeys = []string{
	"cod-image-width", "cod-image-height", "cod-image-aspect",
	"cod-image-orientation", "cod-image-megapixels", "cod-image-elongation",
}

func TestOversizeImageSizeFactsOnly(t *testing.T) {
	cases := []struct {
		name    string
		w, h    uint32
		aspect  string
		orient  string
		megapix float64
	}{
		{"square 40000x40000", 40000, 40000, "1:1", "square", 1600},
		{"landscape 9000x4000", 9000, 4000, "9:4", "landscape", 36},
		{"portrait 3000x12345", 3000, 12345, "200:823", "portrait", 37.035},
		{"just over limit", 32_000_001, 1, "32000001:1", "landscape", 32.000001},
	}
	d := descriptor{}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw := headerOnlyPNG(c.w, c.h)
			if len(raw) > 100 {
				t.Fatalf("fixture unexpectedly large: %d bytes", len(raw))
			}
			attrs, sp := d.Analyze(describer.Input{Path: "big.png", ExtMime: "image/png"}, raw)
			if attrs == nil {
				t.Fatal("oversize image should still yield size facts, got nil")
			}
			if len(attrs) != len(sizeKeys) {
				t.Fatalf("want exactly %d size keys, got %d: %v", len(sizeKeys), len(attrs), attrs)
			}
			for _, k := range sizeKeys {
				if _, ok := attrs[k]; !ok {
					t.Fatalf("missing %s in %v", k, attrs)
				}
			}
			if attrs["cod-image-width"] != int(c.w) || attrs["cod-image-height"] != int(c.h) {
				t.Fatalf("dims = %v x %v", attrs["cod-image-width"], attrs["cod-image-height"])
			}
			if attrs["cod-image-aspect"] != c.aspect {
				t.Fatalf("aspect = %v, want %s", attrs["cod-image-aspect"], c.aspect)
			}
			if attrs["cod-image-orientation"] != c.orient {
				t.Fatalf("orientation = %v, want %s", attrs["cod-image-orientation"], c.orient)
			}
			if mp := attrs["cod-image-megapixels"].(float64); mp != c.megapix {
				t.Fatalf("megapixels = %v, want %v", mp, c.megapix)
			}
			for _, k := range []string{"cod-image-dominant", "cod-image-brightness", "cod-image-palette", "cod-image-entropy"} {
				if _, ok := attrs[k]; ok {
					t.Fatalf("pixel key %s must be absent for oversize image", k)
				}
			}
			if len(sp) != 0 {
				t.Fatalf("sp should be empty, got %v", sp)
			}
		})
	}
}

// 恰好等于上限（不 > 上限）应走全量解码路径；垃圾 IDAT 使解码失败 → (nil, nil)，
// 证明没有误走尺寸早退分支。zlib 头校验先于像素缓冲分配，不会真分配 128MB。
func TestAtLimitTakesDecodePath(t *testing.T) {
	raw := headerOnlyPNG(8000, 4000) // 32_000_000 == maxDecodePixels
	if 8000*4000 != maxDecodePixels {
		t.Fatal("fixture no longer at limit")
	}
	attrs, sp := descriptor{}.Analyze(describer.Input{Path: "edge.png"}, raw)
	if attrs != nil || sp != nil {
		t.Fatalf("at-limit broken PNG should fail full decode, got attrs=%v sp=%v", attrs, sp)
	}
}

func TestUndecodableReturnsNil(t *testing.T) {
	attrs, sp := descriptor{}.Analyze(describer.Input{Path: "x.png"}, []byte("not an image"))
	if attrs != nil || sp != nil {
		t.Fatalf("want nil,nil got %v %v", attrs, sp)
	}
}

func TestSmallImageStillFullyAnalyzed(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 16), uint8(y * 16), 128, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	attrs, _ := descriptor{}.Analyze(describer.Input{Path: "s.png"}, buf.Bytes())
	for _, k := range append([]string{"cod-image-brightness", "cod-image-contrast", "cod-image-dominant",
		"cod-image-palette", "cod-image-entropy", "cod-image-symmetry", "cod-image-sharpness"}, sizeKeys...) {
		if _, ok := attrs[k]; !ok {
			t.Fatalf("small image missing %s: %v", k, attrs)
		}
	}
	if attrs["cod-image-width"] != 16 || attrs["cod-image-megapixels"].(float64) != 0.000256 {
		t.Fatalf("size facts wrong: %v", attrs)
	}
}

// 小图的 megapixels 不能被取整成 0（旧口径 Round1 下 ≤223×223 全是 0）。
func TestMegapixelsSmallImagesExact(t *testing.T) {
	cases := []struct {
		w, h int
		want float64
	}{
		{32, 32, 0.001024},
		{64, 64, 0.004096},
		{1920, 1080, 2.0736},
		{1, 1, 0.000001},
	}
	for _, c := range cases {
		a := map[string]any{}
		sizeFacts(a, c.w, c.h)
		if got := a["cod-image-megapixels"].(float64); got != c.want || got == 0 {
			t.Fatalf("%dx%d megapixels = %v, want %v", c.w, c.h, got, c.want)
		}
	}
}

// --- GIF fixtures ---

func gifFrame(c color.Color, bg color.Color) *image.Paletted {
	p := image.NewPaletted(image.Rect(0, 0, 8, 8), color.Palette{bg, c})
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			if (x+y)%2 == 0 {
				p.SetColorIndex(x, y, 1)
			}
		}
	}
	return p
}

func singleGIF(t testing.TB) []byte {
	var buf bytes.Buffer
	if err := gif.Encode(&buf, gifFrame(color.RGBA{255, 0, 0, 255}, color.Black), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// multiGIF 3 帧、每帧调色板不同（第 2、3 帧写局部色表），带 Delay/LoopCount
// （产出图形控制扩展 + NETSCAPE 应用扩展）。
func multiGIF(t testing.TB) []byte {
	g := &gif.GIF{
		Image: []*image.Paletted{
			gifFrame(color.RGBA{255, 0, 0, 255}, color.Black),
			gifFrame(color.RGBA{0, 255, 0, 255}, color.White),
			gifFrame(color.RGBA{0, 0, 255, 255}, color.RGBA{9, 9, 9, 255}),
		},
		Delay:     []int{10, 20, 30},
		LoopCount: 0,
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// hasLocalColorTable 粗查：是否存在带局部色表标志的图像描述符（确认夹具覆盖该路径）。
func hasLocalColorTable(b []byte) bool {
	for i := 13; i+10 <= len(b); i++ {
		if b[i] == 0x2C && b[i+9]&0x80 != 0 {
			return true
		}
	}
	return false
}

func TestCountGIFFrames(t *testing.T) {
	single := singleGIF(t)
	multi := multiGIF(t)
	if !hasLocalColorTable(multi) {
		t.Fatal("multi-frame fixture lacks local color table; test would not cover that path")
	}
	if !bytes.Contains(multi, []byte("NETSCAPE2.0")) {
		t.Fatal("multi-frame fixture lacks application extension")
	}

	valid := []struct {
		name string
		b    []byte
	}{
		{"single frame", single},
		{"three frames with local palettes and extensions", multi},
	}
	for _, c := range valid {
		t.Run(c.name, func(t *testing.T) {
			g, err := gif.DecodeAll(bytes.NewReader(c.b))
			if err != nil {
				t.Fatalf("DecodeAll: %v", err)
			}
			n, err := countGIFFrames(c.b)
			if err != nil {
				t.Fatalf("countGIFFrames: %v", err)
			}
			if n != len(g.Image) {
				t.Fatalf("count = %d, DecodeAll = %d", n, len(g.Image))
			}
		})
	}

	badHeader := append([]byte("GIF90a"), multi[6:]...)
	bad := []struct {
		name string
		b    []byte
	}{
		{"empty", nil},
		{"too short", multi[:12]},
		{"header only", multi[:6]},
		{"bad header", badHeader},
		{"not gif", []byte("\x89PNG\r\n\x1a\n0000000000000000")},
		{"truncated mid-stream", multi[:len(multi)-10]},
		{"truncated after global table", multi[:13+6]},
		{"missing trailer", multi[:len(multi)-1]},
		{"unknown block", append(append([]byte{}, multi[:len(multi)-1]...), 0x99, 0x3B)},
	}
	for _, c := range bad {
		t.Run(c.name, func(t *testing.T) {
			n, err := countGIFFrames(c.b)
			if err == nil {
				t.Fatalf("want error, got n=%d", n)
			}
			if n != 0 {
				t.Fatalf("want 0 frames on error, got %d", n)
			}
		})
	}
}

func TestAnalyzeGIFAnimation(t *testing.T) {
	d := descriptor{}
	a, _ := d.Analyze(describer.Input{Path: "a.gif"}, multiGIF(t))
	if a["cod-image-animated"] != true {
		t.Fatalf("animated = %v", a["cod-image-animated"])
	}
	if a["cod-image-frames"] != 3 {
		t.Fatalf("frames = %#v, want int 3", a["cod-image-frames"])
	}

	s, _ := d.Analyze(describer.Input{Path: "s.gif"}, singleGIF(t))
	if s == nil {
		t.Fatal("single-frame gif should analyze")
	}
	if _, ok := s["cod-image-animated"]; ok {
		t.Fatal("single-frame gif must not set animated")
	}
	if _, ok := s["cod-image-frames"]; ok {
		t.Fatal("single-frame gif must not set frames")
	}
}

func FuzzCountGIFFrames(f *testing.F) {
	single := singleGIF(f)
	multi := multiGIF(f)
	f.Add(single)
	f.Add(multi)
	f.Add(multi[:len(multi)-1])
	f.Add([]byte("GIF89a"))
	f.Fuzz(func(t *testing.T, b []byte) {
		n, err := countGIFFrames(b) // 不得 panic
		if err != nil {
			return
		}
		if n < 0 {
			t.Fatalf("negative count %d", n)
		}
		if g, derr := gif.DecodeAll(bytes.NewReader(b)); derr == nil && n > len(g.Image) {
			t.Fatalf("count %d > DecodeAll %d", n, len(g.Image))
		}
	})
}
