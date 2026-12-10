package process

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// Font is a typeface that text is drawn in. One may be used by several
// goroutines at once.
type Font struct {
	sf *opentype.Font
	// A face keeps the outline it is working on and is not safe for two
	// goroutines, so the lock is held for as long as one is in use.
	mu    sync.Mutex
	faces map[int]font.Face // by size in 1/4 pixels
}

// ParseFont reads a TrueType or OpenType font file, or the first typeface of
// a collection (.ttc, .otc). Text is laid out a character at a time with the
// font's kerning and nothing more, which serves the Latin, Greek and
// Cyrillic scripts; scripts that need shaping (Arabic, the Indic scripts)
// are not drawn rightly.
func ParseFont(data []byte) (*Font, error) {
	sf, err := opentype.Parse(data)
	if err != nil {
		col, cerr := opentype.ParseCollection(data)
		if cerr != nil {
			return nil, fmt.Errorf("process: font: %w", err)
		}
		if sf, err = col.Font(0); err != nil {
			return nil, fmt.Errorf("process: font: %w", err)
		}
	}
	return &Font{sf: sf}, nil
}

// builtinFont is the typeface used where none is given: Go Bold, which has
// the Latin, Greek and Cyrillic scripts.
var builtinFont = sync.OnceValues(func() (*Font, error) { return ParseFont(gobold.TTF) })

// face returns the font's face at a pixel size. The font's lock must be
// held, and kept while the face is used.
func (ft *Font) face(size float64) (font.Face, error) {
	key := int(size*4 + 0.5)
	if f := ft.faces[key]; f != nil {
		return f, nil
	}
	f, err := opentype.NewFace(ft.sf, &opentype.FaceOptions{Size: float64(key) / 4, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		return nil, fmt.Errorf("process: text: %w", err)
	}
	if ft.faces == nil || len(ft.faces) > 64 {
		ft.faces = map[int]font.Face{}
	}
	ft.faces[key] = f
	return f, nil
}

// TextStyle says how a block of text is drawn: the text of a caption.
type TextStyle struct {
	Font    *Font       // nil for the built-in typeface
	Size    float64     // the type size, in pixels
	Color   color.Color // of the letters; nil is white
	Outline color.Color // drawn around the letters, a twelfth of Size wide; nil for none
	Box     color.Color // a rectangle behind the whole block; nil for none
}

// TextBlock is text laid out for drawing: broken into lines, and measured.
type TextBlock struct {
	style  TextStyle
	size   float64 // the type size used
	lines  []string
	widths []fixed.Int26_6
	w, h   int
	padY   int
	lineH  int
	ascent int
	gap    int     // from the top of a line to the top of its letters
	radius float64 // of the outline
}

// The most text a block takes: more is cut off. Caption files are not
// trusted, and a block is drawn into memory.
const (
	maxTextRunes = 2000
	maxTextLines = 40
)

// Layout breaks text into lines no wider than maxWidth pixels, the outline
// and the box's margin included, and measures the block. Lines in the text
// are separated by "\n" and are kept; one that is too wide is broken
// between words, and a word too wide for a line between letters. Lines
// that do not fit in maxHeight are left out, but the first is always kept.
func (s TextStyle) Layout(text string, maxWidth, maxHeight int) (*TextBlock, error) {
	ft := s.Font
	if ft == nil {
		var err error
		if ft, err = builtinFont(); err != nil {
			return nil, err
		}
		s.Font = ft
	}
	if s.Color == nil {
		s.Color = color.White
	}
	if math.IsNaN(s.Size) || s.Size < 1 {
		return nil, errors.New("process: text: the type size must be at least one pixel")
	}
	b := &TextBlock{style: s, size: min(s.Size, 2048)}
	if s.Outline != nil {
		b.radius = max(1.5, b.size/12)
	}
	// Room around the letters: for the outline, and inside a box.
	padX := int(math.Ceil(b.radius+0.5)) + 1
	b.padY = padX
	if s.Box != nil {
		padX, b.padY = max(padX, int(b.size/3+0.5)), max(padX, int(b.size/6+0.5))
	}

	ft.mu.Lock()
	defer ft.mu.Unlock()
	f, err := ft.face(b.size)
	if err != nil {
		return nil, err
	}
	m := f.Metrics()
	tall := (m.Ascent + m.Descent).Ceil()
	b.lineH = max(tall*6/5, 1)
	b.ascent, b.gap = m.Ascent.Ceil(), (b.lineH-tall)/2

	if utf8.RuneCountInString(text) > maxTextRunes {
		n := 0
		for i := range text {
			if n++; n > maxTextRunes {
				text = text[:i]
				break
			}
		}
	}
	room := fixed.I(max(maxWidth-2*padX, 1))
	fits := func(l string) bool { return font.MeasureString(f, l) <= room }
	most := min(maxTextLines, max(1, (maxHeight-2*b.padY)/b.lineH))
	add := func(l string) bool {
		if len(b.lines) >= most {
			return false
		}
		b.lines = append(b.lines, l)
		b.widths = append(b.widths, font.MeasureString(f, l))
		return true
	}
lines:
	for _, para := range strings.Split(strings.Trim(text, "\n"), "\n") {
		cur := ""
		for _, word := range strings.Fields(para) {
			if cur != "" {
				if fits(cur + " " + word) {
					cur += " " + word
					continue
				}
				if !add(cur) {
					break lines
				}
				cur = ""
			}
			// A word wider than a line is broken where the line is full.
			for !fits(word) {
				cut := 0
				for i := range word {
					if i > 0 && !fits(word[:i]) {
						break
					}
					cut = i
				}
				if cut == 0 { // not even one letter fits: take one all the same
					_, cut = utf8.DecodeRuneInString(word)
				}
				if !add(word[:cut]) {
					break lines
				}
				word = word[cut:]
			}
			cur = word
		}
		if !add(cur) { // an empty line of the text is kept as one
			break
		}
	}
	var widest fixed.Int26_6
	for _, w := range b.widths {
		widest = max(widest, w)
	}
	// Even sizes, so that the chroma samples of the block are whole.
	b.w = (widest.Ceil() + 2*padX + 1) &^ 1
	b.h = (len(b.lines)*b.lineH + 2*b.padY + 1) &^ 1
	return b, nil
}

// Size returns the width and height of the drawn block in pixels, outline
// and box included. Both are even.
func (b *TextBlock) Size() (w, h int) { return b.w, b.h }

// Lines returns the lines the text was broken into.
func (b *TextBlock) Lines() []string { return b.lines }

// Draw returns the block as a picture of its Size: the letters, each line
// centred, over their outline, over the box, and transparent elsewhere.
func (b *TextBlock) Draw() (*image.RGBA, error) {
	mask := image.NewAlpha(image.Rect(0, 0, b.w, b.h))
	ft := b.style.Font
	ft.mu.Lock()
	f, err := ft.face(b.size)
	if err == nil {
		d := font.Drawer{Dst: mask, Src: image.Opaque, Face: f}
		for i, l := range b.lines {
			d.Dot = fixed.Point26_6{X: (fixed.I(b.w) - b.widths[i]) / 2, Y: fixed.I(b.padY + i*b.lineH + b.gap + b.ascent)}
			d.DrawString(l)
		}
	}
	ft.mu.Unlock()
	if err != nil {
		return nil, err
	}
	letters := mask.Pix
	var around []byte
	if b.radius > 0 {
		around = spread(letters, mask.Stride, b.w, b.h, b.radius)
	}

	// Premultiplied colours, as fractions.
	type rgba [4]float64
	col := func(c color.Color) (v rgba) {
		if c != nil {
			r, g, bl, a := c.RGBA()
			v = rgba{float64(r) / 0xffff, float64(g) / 0xffff, float64(bl) / 0xffff, float64(a) / 0xffff}
		}
		return v
	}
	// over lays k of the colour c over v.
	over := func(v *rgba, c rgba, k float64) {
		rest := 1 - c[3]*k
		for i := range v {
			v[i] = c[i]*k + v[i]*rest
		}
	}
	text, outline, box := col(b.style.Color), col(b.style.Outline), col(b.style.Box)
	put := func(px []byte, v rgba) {
		for i := range v {
			px[i] = byte(v[i]*255 + 0.5)
		}
	}
	img := image.NewRGBA(image.Rect(0, 0, b.w, b.h))
	var plain [4]byte
	put(plain[:], box)
	for y := range b.h {
		row := img.Pix[y*img.Stride : y*img.Stride+4*b.w]
		for x := range b.w {
			i := y*mask.Stride + x
			lv, av := letters[i], byte(0)
			if around != nil {
				av = around[i]
			}
			px := row[4*x : 4*x+4]
			if lv == 0 && av == 0 {
				copy(px, plain[:])
				continue
			}
			v := box
			if av != 0 {
				over(&v, outline, float64(av)/255)
			}
			if lv != 0 {
				over(&v, text, float64(lv)/255)
			}
			put(px, v)
		}
	}
	return img, nil
}

// spread returns the w×h mask grown by r pixels all round, with a soft
// edge: each sample is the most that any sample of the mask within reach
// gives it, which is that sample where it is no further than r-½ away and
// falls to nothing a pixel further out. It is how an outline is made from
// the shapes of letters.
func spread(src []byte, stride, w, h int, r float64) []byte {
	type tap struct {
		dx, dy int
		k      uint32 // of 256
	}
	var taps []tap
	n := int(r+0.5) + 1
	for dy := -n; dy <= n; dy++ {
		for dx := -n; dx <= n; dx++ {
			k := r + 0.5 - math.Hypot(float64(dx), float64(dy))
			if k <= 0 || (dx == 0 && dy == 0) {
				continue
			}
			taps = append(taps, tap{dx, dy, uint32(math.Min(k, 1)*256 + 0.5)})
		}
	}
	out := make([]byte, w*h)
	for y := range h {
		copy(out[y*w:(y+1)*w], src[y*stride:y*stride+w])
	}
	for y := range h {
		for x := range w {
			v := uint32(src[y*stride+x])
			if v == 0 {
				continue
			}
			// A sample with the mask whole all round it reaches nowhere that
			// one of its neighbours, which is nearer, does not reach as well.
			if x > 0 && x < w-1 && y > 0 && y < h-1 {
				a, c, e := src[(y-1)*stride+x-1:], src[y*stride+x-1:], src[(y+1)*stride+x-1:]
				if a[0]&a[1]&a[2]&c[0]&c[2]&e[0]&e[1]&e[2] == 255 {
					continue
				}
			}
			for _, t := range taps {
				qx, qy := x+t.dx, y+t.dy
				if qx < 0 || qx >= w || qy < 0 || qy >= h {
					continue
				}
				if c := byte((v*t.k + 128) >> 8); c > out[qy*w+qx] {
					out[qy*w+qx] = c
				}
			}
		}
	}
	return out
}
