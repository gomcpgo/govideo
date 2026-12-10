package process

import (
	"image"
	"image/color"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"

	"golang.org/x/image/font/gofont/goregular"
)

func TestTextLayout(t *testing.T) {
	st := TextStyle{Size: 20}
	one, err := st.Layout("one two three four five six seven eight nine ten", 10000, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if got := one.Lines(); len(got) != 1 {
		t.Fatalf("with room to spare the text was broken: %q", got)
	}
	wide, tall := one.Size()
	if wide%2 != 0 || tall%2 != 0 {
		t.Errorf("size %dx%d is not even", wide, tall)
	}

	// A third of the room: broken between words, every line inside it, and
	// nothing lost.
	b, err := st.Layout("one two three four five six seven eight nine ten", wide/3, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(b.Lines()); n < 3 || n > 5 {
		t.Errorf("broken into %d lines: %q", n, b.Lines())
	}
	if got := strings.Join(b.Lines(), " "); got != "one two three four five six seven eight nine ten" {
		t.Errorf("the lines hold %q", got)
	}
	if w, h := b.Size(); w > wide/3+1 || h <= tall {
		t.Errorf("block %dx%d for a width of %d (one line is %d high)", w, h, wide/3, tall)
	}

	// The text's own lines are kept, an empty one too.
	b, _ = st.Layout("first\n\nthird line\n", 10000, 1000)
	if got := b.Lines(); len(got) != 3 || got[0] != "first" || got[1] != "" || got[2] != "third line" {
		t.Errorf("lines %q", got)
	}

	// A word too long for a line is broken between letters, and all of it
	// is still there.
	long := strings.Repeat("Wm", 40)
	b, _ = st.Layout("a "+long+" z", 200, 10000)
	if got := strings.Join(b.Lines(), ""); got != "a"+long+"z" || len(b.Lines()) < 4 {
		t.Errorf("a long word came out as %q", b.Lines())
	}
	if w, _ := b.Size(); w > 200 {
		t.Errorf("a block %d wide for a width of 200", w)
	}

	// No more lines than the height has room for, but one at least; and
	// hostile text stays small.
	b, _ = st.Layout("a\nb\nc\nd\ne\nf", 500, 3*tall)
	if n := len(b.Lines()); n < 2 || n > 3 {
		t.Errorf("%d lines in room for three", n)
	}
	b, _ = st.Layout("a\nb\nc", 500, 1)
	if n := len(b.Lines()); n != 1 {
		t.Errorf("%d lines where none fits, want the first", n)
	}
	b, _ = st.Layout(strings.Repeat("x ", 100000), 300, 1<<20)
	if n := len(b.Lines()); n > maxTextLines {
		t.Errorf("%d lines", n)
	}
	b, _ = st.Layout("é", 1, 1) // not even one letter fits
	if got := b.Lines(); len(got) != 1 || got[0] != "é" {
		t.Errorf("lines %q", got)
	}

	for _, bad := range []float64{0, -3, 0.5, math.NaN()} {
		if _, err := (TextStyle{Size: bad}).Layout("x", 100, 100); err == nil {
			t.Errorf("a type size of %v was accepted", bad)
		}
	}
}

// TestTextDraw checks what a block is made of: letters in their colour, an
// outline all round them, a box behind, and nothing else.
func TestTextDraw(t *testing.T) {
	white, red, blue := color.RGBA{255, 255, 255, 255}, color.RGBA{255, 0, 0, 255}, color.NRGBA{0, 0, 255, 128}
	count := func(img *image.RGBA) (letters, outline, box, none int) {
		for i := 0; i < len(img.Pix); i += 4 {
			switch p := [4]byte(img.Pix[i : i+4]); p {
			case [4]byte{255, 255, 255, 255}:
				letters++
			case [4]byte{255, 0, 0, 255}:
				outline++
			case [4]byte{0, 0, 128, 128}:
				box++
			case [4]byte{}:
				none++
			}
		}
		return
	}
	draw := func(st TextStyle) *image.RGBA {
		b, err := st.Layout("Hill Hi", 1000, 1000)
		if err != nil {
			t.Fatal(err)
		}
		img, err := b.Draw()
		if err != nil {
			t.Fatal(err)
		}
		if w, h := b.Size(); img.Rect != image.Rect(0, 0, w, h) {
			t.Fatalf("drew %v for a block of %dx%d", img.Rect, w, h)
		}
		return img
	}

	bare := draw(TextStyle{Size: 64, Color: white})
	letters, outline, box, none := count(bare)
	if letters < 500 || outline != 0 || box != 0 || none < letters {
		t.Errorf("letters alone: %d letters, %d outline, %d box, %d nothing", letters, outline, box, none)
	}

	lined := draw(TextStyle{Size: 64, Color: white, Outline: red})
	l2, outline, _, none := count(lined)
	if l2 < letters*9/10 || outline < letters/2 || none == 0 {
		t.Errorf("outlined: %d letters (%d without the outline), %d outline, %d nothing", l2, letters, outline, none)
	}
	// Round every letter's sample there is outline or letter, opaque, for
	// three pixels at least (the outline is four wide at this size).
	w := lined.Rect.Dx()
	for i := 0; i < len(lined.Pix); i += 4 {
		if [4]byte(lined.Pix[i:i+4]) != [4]byte{255, 255, 255, 255} {
			continue
		}
		x, y := i/4%w, i/4/w
		for _, d := range [][2]int{{3, 0}, {-3, 0}, {0, 3}, {0, -3}, {2, 2}, {-2, -2}, {2, -2}, {-2, 2}} {
			if a := lined.RGBAAt(x+d[0], y+d[1]).A; a != 255 {
				t.Fatalf("(%d,%d) is a letter and (%d,%d) is not covered: alpha %d", x, y, x+d[0], y+d[1], a)
			}
		}
	}
	// The outline stops at the edge of the block: its outermost samples are clear.
	for x := range w {
		if lined.RGBAAt(x, 0).A != 0 || lined.RGBAAt(x, lined.Rect.Dy()-1).A != 0 {
			t.Fatalf("the outline reaches the block's edge at column %d", x)
		}
	}

	boxed := draw(TextStyle{Size: 64, Color: white, Outline: red, Box: blue})
	_, _, box, none = count(boxed)
	if box < len(boxed.Pix)/4/3 || none != 0 {
		t.Errorf("boxed: %d of %d samples are the box, %d nothing", box, len(boxed.Pix)/4, none)
	}
	if boxed.Rect.Dx() <= lined.Rect.Dx() {
		t.Errorf("the box (%v) leaves no margin round the text (%v)", boxed.Rect, lined.Rect)
	}
}

// TestSpread holds the outline to its definition, worked out the slow way:
// the shortcut for samples inside a shape must change nothing.
func TestSpread(t *testing.T) {
	const w, h = 61, 47
	rng := rand.New(rand.NewPCG(3, 4))
	src := make([]byte, w*h)
	// Blobs with soft edges, and a few single samples.
	for range 6 {
		cx, cy, rad := rng.Float64()*w, rng.Float64()*h, 2+rng.Float64()*9
		for y := range h {
			for x := range w {
				v := 255 * math.Max(0, math.Min(1, rad-math.Hypot(float64(x)-cx, float64(y)-cy)))
				src[y*w+x] = max(src[y*w+x], byte(v))
			}
		}
	}
	src[3*w+50], src[40*w+2] = 255, 90
	for _, r := range []float64{1, 1.5, 3, 4.25, 8} {
		got := spread(src, w, w, h, r)
		for y := range h {
			for x := range w {
				want := uint32(src[y*w+x])
				n := int(r) + 2
				for dy := -n; dy <= n; dy++ {
					for dx := -n; dx <= n; dx++ {
						qx, qy := x+dx, y+dy
						k := math.Min(1, r+0.5-math.Hypot(float64(dx), float64(dy)))
						if qx < 0 || qx >= w || qy < 0 || qy >= h || k <= 0 {
							continue
						}
						want = max(want, (uint32(src[qy*w+qx])*uint32(k*256+0.5)+128)>>8)
					}
				}
				if uint32(got[y*w+x]) != want {
					t.Fatalf("radius %v: (%d,%d) = %d, want %d", r, x, y, got[y*w+x], want)
				}
			}
		}
	}
}

// TestFonts draws with a font that was read from its file's bytes, on
// several goroutines at once: a font may be shared.
func TestFonts(t *testing.T) {
	ft, err := ParseFont(goregular.TTF)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseFont([]byte("not a font")); err == nil {
		t.Error("nonsense was read as a font")
	}
	var wg sync.WaitGroup
	sizes := make([][2]int, 8)
	for i := range sizes {
		wg.Go(func() {
			for _, f := range []*Font{ft, nil} {
				b, err := TextStyle{Font: f, Size: 30, Outline: color.Black}.Layout("Shared between goroutines", 400, 400)
				if err != nil {
					t.Error(err)
					return
				}
				if _, err := b.Draw(); err != nil {
					t.Error(err)
				}
				if f != nil {
					sizes[i][0], sizes[i][1] = b.Size()
				}
			}
			if err := DrawText(image.NewRGBA(image.Rect(0, 0, 200, 60)), "title", 100, 30, 24, 0, color.White); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for _, s := range sizes {
		if s != sizes[0] || s[0] == 0 {
			t.Fatalf("the same text measured differently: %v", sizes)
		}
	}
	// Another typeface is another width.
	a, _ := TextStyle{Font: ft, Size: 30}.Layout("Shared between goroutines", 4000, 400)
	b, _ := TextStyle{Size: 30}.Layout("Shared between goroutines", 4000, 400)
	if aw, _ := a.Size(); aw == func() int { w, _ := b.Size(); return w }() {
		t.Error("Go Regular and the built-in Go Bold measure the same")
	}
}

// FuzzText lays out and draws any text at any size: caption files are not
// trusted. The block must stay inside the room it was given, with one line
// at least.
func FuzzText(f *testing.F) {
	f.Add("Hello there", 20.0, 300, 200, true)
	f.Add("a\n\n\nb "+strings.Repeat("W", 300), 7.5, 40, 30, false)
	f.Add("\xff\xfe \t​́ مرحبا", 64.0, 2, 2, true)
	f.Fuzz(func(t *testing.T, text string, size float64, w, h int, box bool) {
		if len(text) > 1<<12 || size > 200 || w > 2000 || h > 2000 {
			return
		}
		st := TextStyle{Size: size, Outline: color.Black}
		if box {
			st.Box = color.NRGBA{0, 0, 0, 128}
		}
		b, err := st.Layout(text, w, h)
		if err != nil {
			if size >= 1 {
				t.Fatalf("size %v: %v", size, err)
			}
			return
		}
		if n := len(b.Lines()); n < 1 || n > maxTextLines {
			t.Fatalf("%d lines", n)
		}
		img, err := b.Draw()
		if err != nil {
			t.Fatal(err)
		}
		if bw, bh := b.Size(); img.Rect != image.Rect(0, 0, bw, bh) || bw%2 != 0 || bh%2 != 0 {
			t.Fatalf("a block of %dx%d drawn as %v", bw, bh, img.Rect)
		}
		for i := 0; i < len(img.Pix); i += 4 {
			if p := img.Pix[i : i+4]; p[0] > p[3] || p[1] > p[3] || p[2] > p[3] {
				t.Fatalf("a sample of more colour than opacity: %v", p)
			}
		}
	})
}
