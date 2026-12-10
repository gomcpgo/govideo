package govideo_test

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/image/font/gofont/goregular"

	"github.com/gomcpgo/govideo"
	"github.com/gomcpgo/govideo/internal/oracle"
	"github.com/gomcpgo/govideo/videoprobe"
)

// Tests of what is laid over the picture: images (AddOverlay) and captions
// drawn into it (SPEC §7.9). They export in the intermediate profile and
// read the pictures back with Frame, so they need neither the system codecs
// nor the oracle.

var (
	layerBG  = color.RGBA{20, 40, 120, 255}
	layerInk = color.RGBA{250, 220, 30, 255}
)

func savePNG(t *testing.T, path string, img image.Image) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

// patch is a w×h image of one colour.
func patch(w, h int, c color.Color) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Rect, image.NewUniform(c), image.Point{}, draw.Src)
	return img
}

// badge writes a w×h image: a block of layerInk inside a transparent margin
// an eighth of each side wide, whose hidden colour is red.
func badge(t *testing.T, path string, w, h int) image.Rectangle {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Rect, image.NewUniform(color.NRGBA{255, 0, 0, 0}), image.Point{}, draw.Src)
	block := image.Rect(w/8, h/8, w-w/8, h-h/8)
	draw.Draw(img, block, image.NewUniform(layerInk), image.Point{}, draw.Src)
	savePNG(t, path, img)
	return block
}

// shots exports a timeline and returns a function that gives its frame n.
func shots(t *testing.T, tl *govideo.Timeline) (path string, frame func(n int) *image.RGBA) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "out.mov")
	if err := tl.Export(context.Background(), path, govideo.ExportOptions{Profile: govideo.ProfileIntermediate}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	return path, func(n int) *image.RGBA {
		t.Helper()
		img := frameAt(t, path, govideo.FrameOptions{At: frames30(n) + frames30(1)/2})
		m, ok := img.(*image.RGBA)
		if !ok || m.Rect != image.Rect(0, 0, cardW, cardH) {
			t.Fatalf("Frame returned a %T of %v", img, img.Bounds())
		}
		return m
	}
}

// isColour reports whether the pixel is c, to what Motion JPEG keeps.
func isColour(m *image.RGBA, x, y int, c [3]float64, tol float64) bool {
	p := m.RGBAAt(x, y)
	return math.Abs(float64(p.R)-c[0]) <= tol && math.Abs(float64(p.G)-c[1]) <= tol && math.Abs(float64(p.B)-c[2]) <= tol
}

func rgbOf(c color.RGBA) [3]float64 { return [3]float64{float64(c.R), float64(c.G), float64(c.B)} }

// inked returns the rectangle of the pixels nearer to layerInk than to
// layerBG, and how many they are.
func inked(m *image.RGBA) (box image.Rectangle, n int) {
	for y := range cardH {
		for x := range cardW {
			if p := m.RGBAAt(x, y); int(p.R)+int(p.G) > 270 {
				box = box.Union(image.Rect(x, y, x+1, y+1))
				n++
			}
		}
	}
	return box, n
}

func background(d time.Duration) *govideo.Timeline {
	tl := govideo.NewTimeline(cardCanvas(layerBG))
	tl.AddGenerated(d, govideo.GenerateOptions{Color: layerBG})
	return tl
}

// TestOverlay follows one overlay through its time: before it, through its
// fade in at less than full opacity, and after it.
func TestOverlay(t *testing.T) {
	logo := filepath.Join(t.TempDir(), "logo.png")
	block := badge(t, logo, 64, 40)
	tl := background(2 * time.Second)
	tl.AddOverlay(logo, govideo.OverlayOptions{
		Start: frames30(15), Duration: frames30(30), FadeIn: frames30(6), FadeOut: frames30(3),
		Anchor: govideo.AnchorBottomRight, X: -0.05, Y: -0.1, Opacity: 0.8,
	})
	_, frame := shots(t, tl)
	// The image's corner is at (640-64-32, 360-40-36).
	at := block.Add(image.Pt(544, 284))
	cx, cy := (at.Min.X+at.Max.X)/2, (at.Min.Y+at.Max.Y)/2
	for _, c := range []struct {
		n int
		w float64 // how much of the overlay shows
	}{
		{0, 0}, {14, 0}, {15, 0.8 * 0.5 / 6}, {17, 0.8 * 2.5 / 6}, {20, 0.8 * 5.5 / 6}, {21, 0.8}, {30, 0.8}, {41, 0.8},
		{42, 0.8 * 2.5 / 3}, {44, 0.8 * 0.5 / 3}, {45, 0}, {59, 0},
	} {
		m := frame(c.n)
		if want := mixRGB(layerBG, layerInk, c.w); !isColour(m, cx, cy, want, 9) {
			t.Errorf("frame %d: the overlay's middle is %v, want rgb(%.0f,%.0f,%.0f)", c.n, m.RGBAAt(cx, cy), want[0], want[1], want[2])
		}
		// Nothing of it outside its block: its margin is transparent, and
		// the red hidden there must not show even at the edges.
		for _, p := range []image.Point{{at.Min.X - 5, cy}, {at.Max.X + 4, cy}, {cx, at.Min.Y - 4}, {cx, at.Max.Y + 3}, {20, 20}, {320, 180}} {
			if !isColour(m, p.X, p.Y, rgbOf(layerBG), 9) {
				t.Errorf("frame %d: %v is %v, want the background", c.n, p, m.RGBAAt(p.X, p.Y))
			}
		}
		if c.w == 0.8 {
			if box, _ := inked(m); box != at {
				// Motion JPEG rings by a pixel at so hard an edge.
				if !at.Inset(1).In(box) || !box.In(at.Inset(-2)) {
					t.Errorf("frame %d: the overlay covers %v, want %v", c.n, box, at)
				}
			}
		}
	}
}

// TestOverlayPlaces checks sizes and anchors.
func TestOverlayPlaces(t *testing.T) {
	logo := filepath.Join(t.TempDir(), "logo.png")
	savePNG(t, logo, patch(64, 32, layerInk))
	for _, c := range []struct {
		o    govideo.OverlayOptions
		want image.Rectangle
	}{
		{govideo.OverlayOptions{}, image.Rect(288, 164, 352, 196)},
		{govideo.OverlayOptions{Anchor: govideo.AnchorTopLeft}, image.Rect(0, 0, 64, 32)},
		{govideo.OverlayOptions{Anchor: govideo.AnchorTop}, image.Rect(288, 0, 352, 32)},
		{govideo.OverlayOptions{Anchor: govideo.AnchorTopRight}, image.Rect(576, 0, 640, 32)},
		{govideo.OverlayOptions{Anchor: govideo.AnchorLeft}, image.Rect(0, 164, 64, 196)},
		{govideo.OverlayOptions{Anchor: govideo.AnchorRight}, image.Rect(576, 164, 640, 196)},
		{govideo.OverlayOptions{Anchor: govideo.AnchorBottomLeft}, image.Rect(0, 328, 64, 360)},
		{govideo.OverlayOptions{Anchor: govideo.AnchorBottom}, image.Rect(288, 328, 352, 360)},
		{govideo.OverlayOptions{Anchor: govideo.AnchorBottomRight}, image.Rect(576, 328, 640, 360)},
		{govideo.OverlayOptions{Anchor: govideo.AnchorTopLeft, X: 0.1, Y: 0.2}, image.Rect(64, 72, 128, 104)},
		// A quarter of the width, and the height that goes with it.
		{govideo.OverlayOptions{Anchor: govideo.AnchorTopLeft, Width: 0.25}, image.Rect(0, 0, 160, 80)},
		{govideo.OverlayOptions{Anchor: govideo.AnchorBottomRight, Height: 0.5}, image.Rect(280, 180, 640, 360)},
		{govideo.OverlayOptions{Width: 0.5, Height: 0.1}, image.Rect(160, 162, 480, 198)},
		// Partly off the canvas.
		{govideo.OverlayOptions{Anchor: govideo.AnchorTopLeft, X: -0.05, Y: -0.05}, image.Rect(0, 0, 32, 14)},
	} {
		tl := background(frames30(2))
		tl.AddOverlay(logo, c.o)
		_, frame := shots(t, tl)
		got, _ := inked(frame(1))
		if d := got.Min.Sub(c.want.Min); max(d.X, -d.X, d.Y, -d.Y) > 1 {
			t.Errorf("%+v: at %v, want %v", c.o, got, c.want)
		} else if d := got.Max.Sub(c.want.Max); max(d.X, -d.X, d.Y, -d.Y) > 1 {
			t.Errorf("%+v: at %v, want %v", c.o, got, c.want)
		}
	}
}

// TestOverlayOverSegments lays overlays over what else a timeline does: a
// still, whose one picture the sink repeats and which must come back clean
// when the overlay goes; a crossfade; and two overlays one over the other.
func TestOverlayOverSegments(t *testing.T) {
	dir := t.TempDir()
	logo, still := filepath.Join(dir, "logo.png"), filepath.Join(dir, "still.png")
	savePNG(t, logo, patch(64, 32, layerInk))
	white := filepath.Join(dir, "white.png")
	savePNG(t, white, patch(16, 8, color.White))
	writePNG(t, still, cardW, cardH, layerBG)
	green := color.RGBA{20, 150, 40, 255}

	tl := govideo.NewTimeline(cardCanvas(color.Black))
	tl.AddImage(still, frames30(30), govideo.ImageOptions{})
	tl.AddGenerated(frames30(30), govideo.GenerateOptions{Color: green,
		Transition: govideo.Transition{Type: govideo.Crossfade, Duration: frames30(10)}})
	// On the still alone, then gone; and through the crossfade.
	tl.AddOverlay(logo, govideo.OverlayOptions{Start: frames30(5), Duration: frames30(5), Anchor: govideo.AnchorTopLeft})
	tl.AddOverlay(logo, govideo.OverlayOptions{Start: frames30(18), Anchor: govideo.AnchorTopLeft})
	tl.AddOverlay(white, govideo.OverlayOptions{Start: frames30(18), Anchor: govideo.AnchorTopLeft})
	_, frame := shots(t, tl)
	for n := range 50 {
		m := frame(n)
		on := (n >= 5 && n < 10) || n >= 18
		corner := rgbOf(layerBG)
		switch {
		case n >= 30:
			corner = rgbOf(green)
		case n >= 20:
			corner = mixRGB(layerBG, green, (float64(n-20)+0.5)/10)
		}
		under := corner
		if on {
			under = rgbOf(layerInk)
		}
		if !isColour(m, 40, 20, under, 9) {
			t.Errorf("frame %d: where the overlay goes is %v, want rgb(%.0f,%.0f,%.0f)", n, m.RGBAAt(40, 20), under[0], under[1], under[2])
		}
		if !isColour(m, 400, 200, corner, 9) {
			t.Errorf("frame %d: the picture is %v, want rgb(%.0f,%.0f,%.0f)", n, m.RGBAAt(400, 200), corner[0], corner[1], corner[2])
		}
		// The overlay added last lies over the one before.
		if top := m.RGBAAt(6, 3); (n >= 18) != (int(top.R)+int(top.G)+int(top.B) > 700) {
			t.Errorf("frame %d: the second overlay's place is %v", n, top)
		}
	}
}

// TestOverlayFormats lays a lossy WebP file with transparency over the
// picture, at an orientation: its samples are of limited range, and its
// margin hides red.
func TestOverlayFormats(t *testing.T) {
	logo := filepath.Join(t.TempDir(), "logo.webp")
	if err := os.WriteFile(logo, lossyWebPStill(t, 6, false), 0o644); err != nil {
		t.Fatal(err)
	}
	tl := background(frames30(2))
	tl.AddOverlay(logo, govideo.OverlayOptions{})
	_, frame := shots(t, tl)
	m := frame(0)
	// The image is 200x200 in the middle: (220,80) to (420,280).
	if p := m.RGBAAt(320, 180); int(p.R)+int(p.G)+int(p.B) < 3*240 {
		t.Errorf("the white square is %v", p)
	}
	for y := 80; y < 280; y++ {
		for x := 220; x < 420; x++ {
			if p := m.RGBAAt(x, y); int(p.R) > int(p.G)+40 {
				t.Fatalf("(%d,%d) is %v: the red under the transparent margin shows", x, y, p)
			}
		}
	}
	for _, p := range []image.Point{{225, 180}, {380, 180}, {320, 85}, {320, 275}, {100, 100}} {
		if !isColour(m, p.X, p.Y, rgbOf(layerBG), 12) {
			t.Errorf("%v is %v, want the background through the margin", p, m.RGBAAt(p.X, p.Y))
		}
	}
}

func TestOverlayErrors(t *testing.T) {
	dir := t.TempDir()
	logo := filepath.Join(dir, "logo.png")
	badge(t, logo, 32, 32)
	junk := filepath.Join(dir, "junk.png")
	os.WriteFile(junk, []byte("not a picture"), 0o644)
	for name, c := range map[string]struct {
		path string
		o    govideo.OverlayOptions
	}{
		"missing file":      {filepath.Join(dir, "none.png"), govideo.OverlayOptions{}},
		"not an image":      {junk, govideo.OverlayOptions{}},
		"negative width":    {logo, govideo.OverlayOptions{Width: -0.1}},
		"opacity above one": {logo, govideo.OverlayOptions{Opacity: 1.5}},
		"opacity NaN":       {logo, govideo.OverlayOptions{Opacity: math.NaN()}},
		"infinite place":    {logo, govideo.OverlayOptions{X: math.Inf(1)}},
		"negative start":    {logo, govideo.OverlayOptions{Start: -time.Second}},
		"negative fade":     {logo, govideo.OverlayOptions{FadeOut: -time.Second}},
		"unknown anchor":    {logo, govideo.OverlayOptions{Anchor: 9}},
	} {
		tl := background(frames30(2))
		tl.AddOverlay(c.path, c.o)
		out := filepath.Join(dir, "out.mov")
		err := tl.Export(context.Background(), out, govideo.ExportOptions{Profile: govideo.ProfileIntermediate})
		if err == nil || !strings.Contains(err.Error(), filepath.Base(c.path)) {
			t.Errorf("%s: error %v, want one that names the file", name, err)
		}
		if _, serr := os.Stat(out); serr == nil {
			t.Errorf("%s: a file was written", name)
		}
	}
	// An overlay that never shows is no error: after the end, or off the canvas.
	tl := background(frames30(2))
	tl.AddOverlay(logo, govideo.OverlayOptions{Start: time.Minute})
	tl.AddOverlay(logo, govideo.OverlayOptions{X: 3})
	_, frame := shots(t, tl)
	if _, n := inked(frame(1)); n != 0 {
		t.Errorf("%d pixels of an overlay that should not show", n)
	}
}

// TestOverlayAgainstOracle compares an overlay with ffmpeg's overlay filter
// over the same picture.
func TestOverlayAgainstOracle(t *testing.T) {
	oracle.Require(t)
	dir := t.TempDir()
	logo := filepath.Join(dir, "logo.png")
	// Soft transparency over changing colour, at an odd place.
	img := image.NewNRGBA(image.Rect(0, 0, 200, 120))
	for y := range 120 {
		for x := range 200 {
			a := 255 * math.Sin(math.Pi*float64(x)/200) * math.Sin(math.Pi*float64(y)/120)
			img.SetNRGBA(x, y, color.NRGBA{uint8(55 + x), uint8(230 - y), uint8(40 + (x+y)/2), uint8(a)})
		}
	}
	savePNG(t, logo, img)
	base := govideo.NewTimeline(cardCanvas(color.Black))
	base.AddGenerated(frames30(3), govideo.GenerateOptions{Pattern: govideo.PatternBars})
	plain, _ := render(t, base)
	base.AddOverlay(logo, govideo.OverlayOptions{Anchor: govideo.AnchorTopLeft, X: 101.0 / cardW, Y: 57.0 / cardH})
	_, ours := render(t, base)

	raw := oracle.FFmpegOutput(t, "-i", plain, "-i", logo, "-filter_complex", "[0:v][1:v]overlay=101:57:format=auto,format=rgb24",
		"-frames:v", "1", "-f", "rawvideo", "-")
	if len(raw) != cardW*cardH*3 {
		t.Fatalf("the oracle gave %d bytes", len(raw))
	}
	// Where the overlay is, and everywhere.
	var sum, n float64
	for y := 57; y < 177; y++ {
		for x := 101; x < 301; x++ {
			for c := range 3 {
				d := float64(ours[1][(y*cardW+x)*3+c]) - float64(raw[(y*cardW+x)*3+c])
				sum, n = sum+d*d, n+1
			}
		}
	}
	if db := 10 * math.Log10(255*255/(sum/n)); db < 38 {
		t.Errorf("the overlay is %.1f dB from the oracle's, want 38 at least", db)
	} else {
		t.Logf("overlay: %.1f dB against the oracle", db)
	}
	if db := psnr(ours[1], raw); db < 40 {
		t.Errorf("the picture is %.1f dB from the oracle's", db)
	}
}

func writeText(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// bright returns the rectangle of the pixels that are nearly white, and how
// many they are: the letters of a caption in the default style.
func bright(m *image.RGBA) (box image.Rectangle, n int) {
	for y := range cardH {
		for x := range cardW {
			if p := m.RGBAAt(x, y); int(p.R)+int(p.G)+int(p.B) > 3*200 {
				box = box.Union(image.Rect(x, y, x+1, y+1))
				n++
			}
		}
	}
	return box, n
}

// TestBurnCaptions draws captions into the picture: each for its time, in
// the middle near the bottom, with no subtitle track beside them.
func TestBurnCaptions(t *testing.T) {
	dir := t.TempDir()
	srt := writeText(t, filepath.Join(dir, "subs.srt"),
		"1\n00:00:00,500 --> 00:00:01,000\nHello there\n\n2\n00:00:01,200 --> 00:00:01,500\nA second caption,\non two lines\n\n3\n00:00:01,700 --> 00:00:01,710\nx\n")
	tl := background(2 * time.Second)
	tl.AddCaptions(srt, govideo.CaptionOptions{Mode: govideo.Burn, Sidecar: true})
	out, frame := shots(t, tl)

	info, err := videoprobe.ProbeFile(context.Background(), out)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range info.Streams {
		if s.Kind == videoprobe.Subtitle {
			t.Errorf("burned-in captions also have a track (%s)", s.Codec)
		}
	}
	if side, err := os.ReadFile(strings.TrimSuffix(out, ".mov") + ".vtt"); err != nil || !strings.Contains(string(side), "Hello there") {
		t.Errorf("sidecar: %v, %q", err, side)
	}

	var one, two image.Rectangle
	for n := range 60 {
		box, count := bright(frame(n))
		switch {
		case n >= 15 && n < 30:
			one = box
		case n >= 36 && n < 45:
			two = box
		case n == 51: // shorter than a frame: shown for one
			if count == 0 {
				t.Errorf("frame %d: the shortest caption is not shown", n)
			}
			continue
		default:
			if count != 0 {
				t.Errorf("frame %d: %d bright pixels at %v and no caption on", n, count, box)
			}
			continue
		}
		if count < 60 {
			t.Errorf("frame %d: %d bright pixels, want a caption", n, count)
		}
		// In the middle, and in the bottom fifth with a margin under it. The
		// default style on a canvas 360 high is a third of its 1080 sizes:
		// type of 16 pixels, 20 above the bottom.
		if mid := (box.Min.X + box.Max.X) / 2; mid < cardW/2-4 || mid > cardW/2+4 {
			t.Errorf("frame %d: the caption is at %v, not in the middle", n, box)
		}
		if box.Min.Y < cardH*4/5-22 || box.Max.Y > cardH-20 || box.Max.Y < cardH-36 {
			t.Errorf("frame %d: the caption is at %v", n, box)
		}
	}
	if two.Dy() < one.Dy()*3/2 || two.Max.Y > one.Max.Y+3 {
		t.Errorf("one line at %v, two lines at %v", one, two)
	}
	// An outline: around the letters the picture is darker than the background.
	m := frame(20)
	dark := 0
	for y := one.Min.Y - 2; y < one.Max.Y+2; y++ {
		for x := one.Min.X - 2; x < one.Max.X+2; x++ {
			if p := m.RGBAAt(x, y); int(p.R)+int(p.G)+int(p.B) < 100 {
				dark++
			}
		}
	}
	if dark < 100 {
		t.Errorf("%d dark pixels round the letters, want an outline", dark)
	}
}

// TestBurnStacking shows captions that overlap in time: the later goes
// above the earlier, and stays where it is when the earlier ends.
func TestBurnStacking(t *testing.T) {
	dir := t.TempDir()
	vtt := writeText(t, filepath.Join(dir, "subs.vtt"),
		"WEBVTT\n\n00:00.200 --> 00:01.000\nFirst\n\n00:00.600 --> 00:01.600\nSecond\n")
	tl := background(2 * time.Second)
	tl.AddCaptions(vtt, govideo.CaptionOptions{Mode: govideo.Burn, Style: govideo.CaptionStyle{FontSize: 24, MarginV: 30}})
	_, frame := shots(t, tl)
	first, _ := bright(frame(10))
	both, _ := bright(frame(24))
	second, _ := bright(frame(40))
	if first.Empty() || second.Empty() {
		t.Fatalf("captions at %v and %v", first, second)
	}
	if first.Max.Y > cardH-30 || first.Max.Y < cardH-45 {
		t.Errorf("the first caption is at %v, want its foot 30 above the bottom", first)
	}
	if second.Max.Y > first.Min.Y {
		t.Errorf("the second caption (%v) is not above the first (%v)", second, first)
	}
	if both.Min.Y != second.Min.Y || both.Max.Y != first.Max.Y {
		t.Errorf("together they cover %v; apart %v and %v", both, first, second)
	}
	if n := frame(50); !isColour(n, 320, 300, rgbOf(layerBG), 9) {
		t.Errorf("after the captions: %v", n.RGBAAt(320, 300))
	}
}

// TestBurnStyles checks the box, a font from a file, the two modes side by
// side, and what is refused.
func TestBurnStyles(t *testing.T) {
	dir := t.TempDir()
	srt := writeText(t, filepath.Join(dir, "subs.srt"), "1\n00:00:00,000 --> 00:00:01,000\nWide enough to measure\n")
	export := func(o govideo.CaptionOptions, more ...govideo.CaptionOptions) (string, *image.RGBA) {
		tl := background(frames30(4))
		tl.AddCaptions(srt, o)
		for _, m := range more {
			tl.AddCaptions(srt, m)
		}
		out, frame := shots(t, tl)
		return out, frame(1)
	}

	// A box of its own colour behind the text, wider than the text.
	boxed := govideo.CaptionStyle{FontSize: 20, Color: color.White, Background: color.RGBA{200, 0, 0, 255}, MarginV: 40}
	_, m := export(govideo.CaptionOptions{Mode: govideo.Burn, Style: boxed})
	text, _ := bright(m)
	var box image.Rectangle
	for y := range cardH {
		for x := range cardW {
			if p := m.RGBAAt(x, y); p.R > 150 && p.G < 60 && p.B < 60 {
				box = box.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	if !text.In(box) || box.Dx() < text.Dx()+8 || box.Max.Y > cardH-38 || box.Max.Y < cardH-43 {
		t.Errorf("the text is at %v and its box at %v", text, box)
	}

	// Another typeface is another width; the same size and place.
	font := filepath.Join(dir, "font.ttf")
	if err := os.WriteFile(font, goregular.TTF, 0o644); err != nil {
		t.Fatal(err)
	}
	plain := govideo.CaptionStyle{FontSize: 20, Color: color.White, MarginV: 40}
	_, m = export(govideo.CaptionOptions{Mode: govideo.Burn, Style: plain})
	bold, _ := bright(m)
	plain.Font = font
	_, m = export(govideo.CaptionOptions{Mode: govideo.Burn, Style: plain})
	regular, _ := bright(m)
	if regular.Empty() || regular.Dx() >= bold.Dx()-4 {
		t.Errorf("Go Regular from a file is %v wide, the built-in Go Bold %v", regular, bold)
	}

	// One file burned in and once more as a track: one track, and the picture.
	out, m := export(govideo.CaptionOptions{Mode: govideo.Burn}, govideo.CaptionOptions{Language: "eng"})
	info, err := videoprobe.ProbeFile(context.Background(), out)
	if err != nil {
		t.Fatal(err)
	}
	tracks := 0
	for _, s := range info.Streams {
		if s.Kind == videoprobe.Subtitle {
			tracks++
		}
	}
	if _, n := bright(m); tracks != 1 || n == 0 {
		t.Errorf("%d subtitle tracks and %d bright pixels, want one track and the caption in the picture", tracks, n)
	}

	for name, o := range map[string]govideo.CaptionOptions{
		"no such font":    {Mode: govideo.Burn, Style: govideo.CaptionStyle{Font: filepath.Join(dir, "none.ttf")}},
		"not a font":      {Mode: govideo.Burn, Style: govideo.CaptionStyle{Font: srt}},
		"negative size":   {Mode: govideo.Burn, Style: govideo.CaptionStyle{FontSize: -4}},
		"negative margin": {Mode: govideo.Burn, Style: govideo.CaptionStyle{MarginV: -4}},
		"unknown mode":    {Mode: 7},
	} {
		tl := background(frames30(4))
		tl.AddCaptions(srt, o)
		err := tl.Export(context.Background(), filepath.Join(dir, "bad.mov"), govideo.ExportOptions{Profile: govideo.ProfileIntermediate})
		if err == nil || !strings.Contains(err.Error(), "subs.srt") {
			t.Errorf("%s: error %v, want one that names the caption file", name, err)
		}
	}
}

// TestBurnMany burns in a caption file with far more captions at once than
// a picture has room for: the export must stay quick and show what fits.
func TestBurnMany(t *testing.T) {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for i := range 3000 {
		fmt.Fprintf(&b, "00:00.%03d --> 00:02.000\nCaption %d\n\n", i%1000, i)
	}
	vtt := writeText(t, filepath.Join(t.TempDir(), "many.vtt"), b.String())
	tl := background(2 * time.Second)
	tl.AddCaptions(vtt, govideo.CaptionOptions{Mode: govideo.Burn})
	start := time.Now()
	_, frame := shots(t, tl)
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("the export took %v", d)
	}
	box, n := bright(frame(45))
	if n == 0 || box.Min.Y < 0 || box.Dy() < 150 {
		t.Errorf("captions cover %v (%d pixels), want a stack of them", box, n)
	}
}

// TestOverlayThroughSystemCodecs exports an overlay and a caption over a
// still as H.264. That sink keeps the last picture it was given to encode
// again while nothing changes, so what comes and goes over a picture that
// stands still must reach it each time.
func TestOverlayThroughSystemCodecs(t *testing.T) {
	requireOS(t)
	dir := t.TempDir()
	logo, still := filepath.Join(dir, "logo.png"), filepath.Join(dir, "still.png")
	savePNG(t, logo, patch(64, 32, layerInk))
	writePNG(t, still, cardW, cardH, layerBG)
	srt := writeText(t, filepath.Join(dir, "subs.srt"), "1\n00:00:00,500 --> 00:00:00,800\nOver a still\n")
	tl := govideo.NewTimeline(cardCanvas(color.Black))
	tl.AddImage(still, frames30(40), govideo.ImageOptions{})
	tl.AddOverlay(logo, govideo.OverlayOptions{Start: frames30(5), Duration: frames30(5), Anchor: govideo.AnchorTopLeft})
	tl.AddCaptions(srt, govideo.CaptionOptions{Mode: govideo.Burn})
	out := filepath.Join(dir, "out.mp4")
	if err := retryOnVM(t, func() error {
		return tl.Export(context.Background(), out, govideo.ExportOptions{Profile: govideo.ProfileCompatible})
	}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	for n := range 40 {
		m, ok := frameAt(t, out, govideo.FrameOptions{At: frames30(n) + frames30(1)/2}).(*image.RGBA)
		if !ok {
			t.Fatal("Frame did not return an *image.RGBA")
		}
		want := rgbOf(layerBG)
		if n >= 5 && n < 10 {
			want = rgbOf(layerInk)
		}
		if !isColour(m, 30, 16, want, 14) {
			t.Errorf("frame %d: where the overlay goes is %v, want rgb(%.0f,%.0f,%.0f)", n, m.RGBAAt(30, 16), want[0], want[1], want[2])
		}
		if _, count := bright(m); (count > 40) != (n >= 15 && n < 24) {
			t.Errorf("frame %d: %d bright pixels of a caption", n, count)
		}
	}
}
