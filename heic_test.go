package govideo_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	govideo "github.com/gomcpgo/govideo"

	"github.com/gomcpgo/govideo/internal/container/isobmff"
	"github.com/gomcpgo/govideo/internal/oracle"
)

// The HEIC files of these tests are written here: the oracle encodes a
// picture as HEVC (it has no HEIF writer), and the coded picture is put in
// a HEIF file as its one item, with the properties a test asks for. The
// layout is that of ISO/IEC 14496-12 (the meta box and its items) and
// ISO/IEC 23008-12 (the item properties of an image).

// heicPicture is a coded picture as a HEIF item holds it: the decoder
// configuration record and the sample.
type heicPicture struct {
	record, data []byte
	w, h         int
}

// hevcPicture has the oracle encode a picture as one HEVC intra frame, of
// the full range and with the BT.709 matrix, both stated in the stream;
// filter is put before the encoder (to take the transparency of the picture
// as a grey one, for example).
//
// The matrix is 709 because of the decoder of Windows, which does not take
// it from the stream: measured, it uses BT.709 for a file with no colour
// profile and BT.601 for a file with one (a phone's file has one and is
// BT.601, so a phone's pictures are right; SPEC §14.1). A fixture in BT.709
// with no profile is the one every decoder reads alike.
func hevcPicture(t *testing.T, img image.Image, pixFmt, filter string) heicPicture {
	t.Helper()
	dir := t.TempDir()
	src, mp4 := filepath.Join(dir, "in.png"), filepath.Join(dir, "out.mp4")
	savePNG(t, src, img)
	vf := "scale=out_color_matrix=bt709:out_range=full,format=" + pixFmt
	if filter != "" {
		vf = filter + "," + vf
	}
	args := []string{"-i", src, "-frames:v", "1", "-vf", vf, "-color_range", "pc", "-colorspace", "bt709",
		"-c:v", "libx265", "-crf", "10", "-x265-params", "log-level=error", "-tag:v", "hvc1", mp4}
	err := oracle.TryFFmpeg(args...)
	if err != nil {
		// ffmpeg 9.1's mp4 muxer now and then refuses the one packet of a
		// gray picture ("Not yet implemented"; about 1 run in 40 on a Mac),
		// and a second run writes it.
		err = oracle.TryFFmpeg(args...)
	}
	if err != nil {
		oracle.Missing(t, "ffmpeg cannot encode HEVC with libx265: %v", err)
	}
	data, err := os.ReadFile(mp4)
	if err != nil {
		t.Fatal(err)
	}
	f, err := isobmff.Open(context.Background(), bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Tracks) != 1 || len(f.Tracks[0].Entries) != 1 {
		t.Fatalf("the oracle's file has %d tracks", len(f.Tracks))
	}
	tr := f.Tracks[0]
	e := tr.Entries[0]
	s, err := tr.Iter().Next()
	if err != nil {
		t.Fatal(err)
	}
	sample, err := f.ReadSample(s, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Boxes["hvcC"]) == 0 {
		t.Fatalf("the oracle's file has no hvcC (entry %q)", e.Format)
	}
	return heicPicture{record: e.Boxes["hvcC"], data: bytes.Clone(sample), w: e.Width, h: e.Height}
}

func be16(v int) []byte { return binary.BigEndian.AppendUint16(nil, uint16(v)) }
func be32(v int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(v)) }

// fullBox is a box that begins with a version and flags.
func fullBox(typ string, version byte, payload ...[]byte) []byte {
	return isobmff.Box(typ, append([][]byte{{version, 0, 0, 0}}, payload...)...)
}

// Properties that turn a picture: irot by quarter turns anticlockwise, imir
// about a vertical axis (0: left and right change places) or a horizontal
// one (1).
func irot(quarters int) []byte { return isobmff.Box("irot", []byte{byte(quarters & 3)}) }
func imir(axis int) []byte     { return isobmff.Box("imir", []byte{byte(axis & 1)}) }

// heicTurns is the properties that show a stored picture as each EXIF
// orientation does, in the order they are applied.
func heicTurns(o int) [][]byte {
	switch o {
	case 2:
		return [][]byte{imir(1)}
	case 3:
		return [][]byte{irot(2)}
	case 4:
		return [][]byte{imir(0)}
	case 5:
		return [][]byte{irot(1), imir(0)}
	case 6:
		return [][]byte{irot(3)}
	case 7:
		return [][]byte{irot(3), imir(0)}
	case 8:
		return [][]byte{irot(1)}
	}
	return nil
}

// heicFile writes a HEIF file whose primary item is pic, with the
// properties in turns applied to it in that order. alpha, if not nil, is
// the picture's transparency, a second item that is its auxiliary image.
func heicFile(pic heicPicture, alpha *heicPicture, turns ...[]byte) []byte {
	const mainID, alphaID = 1, 2
	// Properties are numbered from 1 in the order they lie in ipco. The
	// high bit of an association marks a property a reader may not ignore.
	props := [][]byte{isobmff.Box("hvcC", pic.record), fullBox("ispe", 0, be32(pic.w), be32(pic.h))}
	own := []byte{1 | 0x80, 2}
	var turned []byte
	for _, p := range turns {
		props = append(props, p)
		if t := string(p[4:8]); t == "colr" || t == "pixi" {
			own = append(own, byte(len(props)))
			continue
		}
		turned = append(turned, byte(len(props))|0x80)
	}
	assoc := [][]byte{append(be16(mainID), append([]byte{byte(len(own) + len(turned))}, append(own, turned...)...)...)}
	items := []heicPicture{pic}
	infe := [][]byte{fullBox("infe", 2, be16(mainID), be16(0), []byte("hvc1"), []byte{0})}
	var iref []byte
	if alpha != nil {
		n := len(props)
		props = append(props, isobmff.Box("hvcC", alpha.record), fullBox("ispe", 0, be32(alpha.w), be32(alpha.h)),
			fullBox("auxC", 0, []byte("urn:mpeg:hevc:2015:auxid:1\x00")))
		a := append([]byte{byte(n+1) | 0x80, byte(n + 2), byte(n+3) | 0x80}, turned...)
		assoc = append(assoc, append(be16(alphaID), append([]byte{byte(len(a))}, a...)...))
		items = append(items, *alpha)
		infe = append(infe, fullBox("infe", 2, be16(alphaID), be16(0), []byte("hvc1"), []byte{0}))
		iref = fullBox("iref", 0, isobmff.Box("auxl", be16(alphaID), be16(1), be16(mainID)))
	}
	ftyp := isobmff.Box("ftyp", []byte("heic"), be32(0), []byte("mif1"), []byte("heic"), []byte("heix"))
	// The items lie one after another in the mdat box, which follows the
	// meta box: where is only known once the meta box is written, and its
	// size does not depend on the offsets in it.
	meta := func(first int) []byte {
		iloc := [][]byte{{0x44, 0x00}, be16(len(items))} // offsets and lengths of 4 bytes, no base offset
		at := first
		for i, it := range items {
			iloc = append(iloc, be16(i+1), be16(0), be16(1), be32(at), be32(len(it.data)))
			at += len(it.data)
		}
		return fullBox("meta", 0,
			fullBox("hdlr", 0, be32(0), []byte("pict"), make([]byte, 12), []byte{0}),
			fullBox("pitm", 0, be16(mainID)),
			fullBox("iloc", 0, iloc...),
			fullBox("iinf", 0, append([][]byte{be16(len(items))}, infe...)...),
			iref,
			isobmff.Box("iprp",
				isobmff.Box("ipco", props...),
				fullBox("ipma", 0, append([][]byte{be32(len(assoc))}, assoc...)...)))
	}
	m := meta(len(ftyp) + len(meta(0)) + 8)
	var payload [][]byte
	for _, it := range items {
		payload = append(payload, it.data)
	}
	return bytes.Join([][]byte{ftyp, m, isobmff.Box("mdat", payload...)}, nil)
}

// heicStill writes a HEIC file of the picture, with its transparency and
// turns if any, into a directory of the test.
func heicStill(t *testing.T, name string, pic heicPicture, alpha *heicPicture, turns ...[]byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, heicFile(pic, alpha, turns...), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// requireHEIC skips a test where the system does not decode HEIC stills: no
// backend, or a Windows without the HEVC Video Extensions (the CI runners)
// or the HEIF Image Extensions.
func requireHEIC(t *testing.T) {
	t.Helper()
	requireHEVC(t)
	oracle.Require(t)
	path := heicStill(t, "probe.heic", hevcPicture(t, patch(64, 64, color.NRGBA{90, 120, 150, 255}), "yuv420p", ""), nil)
	var cu *govideo.ErrCodecUnavailable
	if _, err := stillFrame(path, 64, 64, color.Black); errors.As(err, &cu) {
		t.Skipf("no HEIC decoder on this machine: %v", err)
	}
}

// stillFrame exports a still over a canvas of w×h and returns the picture
// of the export.
func stillFrame(path string, w, h int, back color.Color) (*image.RGBA, error) {
	tl := govideo.NewTimeline(govideo.Canvas{Width: w, Height: h, FrameRate: govideo.R(30, 1), Background: back})
	tl.AddImage(path, time.Second/10, govideo.ImageOptions{})
	out := path + ".mov"
	defer os.Remove(out)
	if err := tl.Export(context.Background(), out, govideo.ExportOptions{Profile: govideo.ProfileIntermediate}); err != nil {
		return nil, err
	}
	img, err := govideo.Frame(context.Background(), out, govideo.FrameOptions{})
	if err != nil {
		return nil, err
	}
	m, ok := img.(*image.RGBA)
	if !ok || m.Rect != image.Rect(0, 0, w, h) {
		return nil, fmt.Errorf("the export's picture is a %T of %v", img, img.Bounds())
	}
	return m, nil
}

// heicScene is a picture of smooth, strongly coloured slopes, which a
// decoder with the wrong matrix or range gets visibly wrong and a lossy
// codec keeps well, with transparency that falls away from the middle.
func heicScene(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			u, v := float64(x)/float64(w-1), float64(y)/float64(h-1)
			c := color.NRGBA{uint8(20 + 215*u), uint8(20 + 215*v), uint8(20 + 215*(1-u)), 255}
			if y >= h/2 {
				c = color.NRGBA{uint8(235 - 215*v), uint8(20 + 215*u*(1-v)*2), uint8(128 + 100*math.Sin(6*u)), 255}
			}
			r := math.Hypot(u-0.5, v-0.5) * 2
			c.A = uint8(255 * math.Max(0, math.Min(1, 2*(1.1-r))))
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

// opaque returns the picture without its transparency.
func opaque(img *image.NRGBA) *image.NRGBA {
	out := image.NewNRGBA(img.Rect)
	copy(out.Pix, img.Pix)
	for i := 3; i < len(out.Pix); i += 4 {
		out.Pix[i] = 255
	}
	return out
}

// TestHEICStill checks the picture of a HEIC still against the picture that
// was encoded: the system decodes it, and its colours are the source's, to
// what the two lossy codecs on the way allow. A decoder that took the wrong
// matrix or range for the stream is some 10 dB further off.
func TestHEICStill(t *testing.T) {
	requireHEIC(t)
	const w, h = 640, 480
	src := opaque(heicScene(w, h))
	got, err := stillFrame(heicStill(t, "scene.heic", hevcPicture(t, src, "yuv420p", ""), nil), w, h, color.Black)
	if err != nil {
		t.Fatal(err)
	}
	var se float64
	for y := range h {
		for x := range w {
			a, b := got.RGBAAt(x, y), src.NRGBAAt(x, y)
			for _, d := range [3]int{int(a.R) - int(b.R), int(a.G) - int(b.G), int(a.B) - int(b.B)} {
				se += float64(d * d)
			}
		}
	}
	p := 10 * math.Log10(255*255/(se/float64(3*w*h)))
	t.Logf("the still against its source: %.1f dB", p)
	if p < 36 {
		t.Errorf("a HEIC still is %.1f dB from the picture that was encoded, want at least 36", p)
	}
}

// TestHEICOrientation checks that a HEIC still is shown the way its file
// says. A HEIF file does not use the EXIF tag: it states a rotation (irot)
// and a mirroring (imir), applied in that order, and the eight combinations
// are the eight EXIF orientations. Windows turns the picture while decoding
// it and macOS reports the orientation; either way the export must show the
// stored picture's marks where the orientation puts them.
func TestHEICOrientation(t *testing.T) {
	requireHEIC(t)
	var (
		red   = color.NRGBA{255, 0, 0, 255}
		green = color.NRGBA{0, 255, 0, 255}
		blue  = color.NRGBA{0, 0, 255, 255}
		white = color.NRGBA{255, 255, 255, 255}
	)
	// 120x80, so that a quarter turn also changes the shape.
	const w, h = 120, 80
	colours := [4]color.NRGBA{red, green, blue, white}
	pic := hevcPicture(t, quadrants(w, h, colours), "yuv420p", "")
	s := orientedStill{name: "heic", w: w, h: h, tol: 24,
		marks: []mark{{.25, .25, red}, {.75, .25, green}, {.25, .75, blue}, {.75, .75, white}}}
	// The oracle reads each file the same way up: compared on a picture of
	// slopes, since the two decoders differ at the hard edges of the marks.
	scene := hevcPicture(t, opaque(heicScene(240, 160)), "yuv420p", "")
	dir := t.TempDir()
	for o := 1; o <= 8; o++ {
		t.Run(fmt.Sprint(o), func(t *testing.T) {
			s.make = func(o int) []byte { return heicFile(pic, nil, heicTurns(o)...) }
			showsOriented(t, filepath.Join(dir, fmt.Sprintf("%d.heic", o)), s, o)
			in := filepath.Join(dir, fmt.Sprintf("scene-%d.heic", o))
			if err := os.WriteFile(in, heicFile(scene, nil, heicTurns(o)...), 0o644); err != nil {
				t.Fatal(err)
			}
			p := stillPSNR(t, in, filepath.Join(dir, "out.mov"))
			t.Logf("against the oracle: %.1f dB", p)
			if p < 36 {
				t.Errorf("picture differs from the oracle's (PSNR %.1f dB)", p)
			}
		})
	}
}

// TestHEICTransparency covers a HEIC file whose picture has transparency, a
// second coded picture that is the first one's auxiliary image. macOS reads
// it, and the canvas shows through; the decoder of Windows gives the
// picture without it (measured: it reports no alpha for such a file), which
// is a known limit and is held here so that a change is noticed.
func TestHEICTransparency(t *testing.T) {
	requireHEIC(t)
	const w, h = 320, 240
	src := heicScene(w, h)
	alpha := hevcPicture(t, src, "gray", "alphaextract")
	back := color.NRGBA{32, 64, 192, 255}
	got, err := stillFrame(heicStill(t, "alpha.heic", hevcPicture(t, opaque(src), "yuv420p", ""), &alpha), w, h, back)
	if err != nil {
		t.Fatal(err)
	}
	// The corner is transparent in the source and the middle is not.
	corner, middle := got.RGBAAt(6, 6), got.RGBAAt(w/2, h/4)
	want := src.NRGBAAt(w/2, h/4)
	if !near(int(middle.R), int(want.R), 12) || !near(int(middle.G), int(want.G), 12) || !near(int(middle.B), int(want.B), 12) {
		t.Errorf("the middle of the picture is %v, want %v", middle, want)
	}
	isBack := near(int(corner.R), int(back.R), 12) && near(int(corner.G), int(back.G), 12) && near(int(corner.B), int(back.B), 12)
	if runtime.GOOS == "windows" {
		if isBack {
			t.Error("Windows now reads the transparency of a HEIC file: the limit in the README and this test are out of date")
		}
		return
	}
	if !isBack {
		t.Errorf("the transparent corner shows %v, want the canvas %v", corner, back)
	}
}

// TestHEICOverlay lays a HEIC picture over a timeline, which reads it as a
// still is read.
func TestHEICOverlay(t *testing.T) {
	requireHEIC(t)
	ink := color.NRGBA{230, 200, 40, 255}
	logo := heicStill(t, "logo.heic", hevcPicture(t, patch(160, 96, ink), "yuv420p", ""), nil)
	tl := govideo.NewTimeline(govideo.Canvas{Width: cardW, Height: cardH, FrameRate: govideo.R(cardFPS, 1)})
	tl.AddGenerated(frames30(4), govideo.GenerateOptions{Pattern: govideo.PatternSolid, Color: color.NRGBA{20, 40, 60, 255}})
	tl.AddOverlay(logo, govideo.OverlayOptions{})
	_, frame := shots(t, tl)
	m := frame(1)
	if c := m.RGBAAt(cardW/2, cardH/2); !near(int(c.R), int(ink.R), 12) || !near(int(c.G), int(ink.G), 12) || !near(int(c.B), int(ink.B), 16) {
		t.Errorf("the middle of the overlay is %v, want %v", c, ink)
	}
	if c := m.RGBAAt(8, 8); !near(int(c.R), 20, 8) || !near(int(c.G), 40, 8) || !near(int(c.B), 60, 8) {
		t.Errorf("beside the overlay the picture is %v, want the programme", c)
	}
}

// TestHEICDamaged checks what a HEIC file that cannot be decoded comes to:
// an error that names the file, and, where the system has the decoder, not
// the error of a missing codec.
func TestHEICDamaged(t *testing.T) {
	requireHEIC(t)
	whole := heicFile(hevcPicture(t, opaque(heicScene(320, 240)), "yuv420p", ""), nil)
	dir := t.TempDir()
	for name, data := range map[string][]byte{
		"no picture":  whole[:bytes.Index(whole, []byte("mdat"))+4],
		"header only": whole[:64],
	} {
		path := filepath.Join(dir, "damaged.heic")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		back := color.NRGBA{200, 40, 120, 255} // so that the failure says whether anything was drawn
		got, err := stillFrame(path, 320, 240, back)
		var cu *govideo.ErrCodecUnavailable
		switch {
		case err == nil:
			t.Errorf("%s: the file was read as a picture (its middle is %v over a background of %v)", name, got.RGBAAt(160, 120), back)
		case errors.As(err, &cu):
			t.Errorf("%s: %v, want an error of the file, not of a missing codec", name, err)
		case !strings.Contains(err.Error(), "damaged.heic"):
			t.Errorf("%s: the error does not name the file: %v", name, err)
		}
	}
}

// TestAVIFStill covers an AVIF still, which goes to the system's decoder as
// a HEIC one does. The picture's greys are held everywhere. Its colours are
// held except on Windows, whose decoder does not take the matrix from the
// file (measured: it decodes a BT.601 file as BT.709 and a BT.709 file as
// BT.601), which is a known limit.
func TestAVIFStill(t *testing.T) {
	requireOS(t)
	oracle.Require(t)
	const w, h = 320, 240
	src := opaque(heicScene(w, h))
	for y := range h / 8 {
		for x := range w {
			v := uint8(255 * x / (w - 1))
			src.SetNRGBA(x, y, color.NRGBA{v, v, v, 255})
		}
	}
	dir := t.TempDir()
	in, path := filepath.Join(dir, "in.png"), filepath.Join(dir, "a.avif")
	savePNG(t, in, src)
	vf := "scale=out_color_matrix=bt709:out_range=full,format=yuv420p"
	if err := oracle.TryFFmpeg("-i", in, "-frames:v", "1", "-vf", vf, "-color_range", "pc", "-colorspace", "bt709",
		"-c:v", "libsvtav1", "-crf", "12", "-svtav1-params", "avif=1", path); err != nil {
		if err2 := oracle.TryFFmpeg("-i", in, "-frames:v", "1", "-vf", vf, "-color_range", "pc", "-colorspace", "bt709",
			"-c:v", "libaom-av1", "-crf", "12", "-still-picture", "1", path); err2 != nil {
			oracle.Missing(t, "ffmpeg cannot write an AVIF file: %v; %v", err, err2)
		}
	}
	got, err := stillFrame(path, w, h, color.Black)
	var cu *govideo.ErrCodecUnavailable
	if errors.As(err, &cu) {
		if cu.Codec != "avif" {
			t.Errorf("the error names the codec %q, want avif: %v", cu.Codec, err)
		}
		t.Skipf("no AVIF decoder on this machine: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	for x := 8; x < w; x += 16 {
		want := int(src.NRGBAAt(x, 8).R)
		if c := got.RGBAAt(x, 8); !near(int(c.R), want, 6) || !near(int(c.G), want, 6) || !near(int(c.B), want, 6) {
			t.Errorf("the grey at x=%d is %v, want %d", x, c, want)
		}
	}
	var se float64
	for y := h / 8; y < h; y++ {
		for x := range w {
			a, b := got.RGBAAt(x, y), src.NRGBAAt(x, y)
			for _, d := range [3]int{int(a.R) - int(b.R), int(a.G) - int(b.G), int(a.B) - int(b.B)} {
				se += float64(d * d)
			}
		}
	}
	p := 10 * math.Log10(255*255/(se/float64(3*w*(h-h/8))))
	t.Logf("the still's colours against its source: %.1f dB", p)
	if runtime.GOOS == "windows" {
		if p >= 36 {
			t.Error("Windows now decodes an AVIF file with the matrix it states: the limit in the README and this test are out of date")
		}
		return
	}
	if p < 36 {
		t.Errorf("an AVIF still is %.1f dB from the picture that was encoded, want at least 36", p)
	}
}
