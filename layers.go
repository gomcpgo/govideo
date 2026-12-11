package govideo

import (
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/gomcpgo/govideo/caption"
	"github.com/gomcpgo/govideo/codec"
	"github.com/gomcpgo/govideo/process"
)

// This file holds what is laid over the programme picture of an export
// once the segments, their fades and their transitions have made it: the
// images added with AddOverlay, then the captions that are burned in (SPEC
// §7.9). Each is a process.Overlay, placed on the canvas once; a frame costs
// what the overlays on it cover.

// layers is everything laid over the picture of one export.
type layers struct {
	cv     Canvas
	images []*imageLayer

	// The burned-in captions by the frame they start at, the first that has
	// not started yet, and those that are on.
	cues []*burnCue
	next int
	live []*burnCue

	// What was laid over the last picture written, and over this one: a
	// number for each image with its weight, and for each caption. While
	// neither that nor the picture under it changes, the picture is not
	// made again.
	state, last []int64
	scratch     *codec.VideoFrame
}

// imageLayer is one image of AddOverlay: on for the output frames start to
// end-1, at its opacity, less through its fades.
type imageLayer struct {
	ov              *process.Overlay
	start, end      int64
	fadeIn, fadeOut int64
	opacity         float64
}

// weight is how much of the image frame n shows, in steps of the blend
// (process.Overlay.Over): its opacity, through its fades, which are taken at
// the middle of the frame as a segment's are.
func (l *imageLayer) weight(n int64) int64 {
	g := l.opacity
	if at := n - l.start; at < l.fadeIn {
		g *= (float64(at) + 0.5) / float64(l.fadeIn)
	}
	if left := l.end - n; left <= l.fadeOut {
		g *= (float64(left) - 0.5) / float64(l.fadeOut)
	}
	return int64(math.Round(g * overSteps))
}

// overSteps is the number of steps of opacity an overlay is blended in.
const overSteps = 256

// burnCue is one caption to draw into the picture, on for the output frames
// start to end-1. Its picture is made when it comes on and dropped when it
// goes off.
type burnCue struct {
	start, end int64
	block      *process.TextBlock
	margin     int // from the bottom of the canvas
	x, y       int
	id         int64
	ov         *process.Overlay
	drawn      bool
}

// burnItem is the cues of one AddCaptions in Burn mode, timed against the
// timeline.
type burnItem struct {
	path  string
	cues  []caption.Cue
	style CaptionStyle
}

// maxLiveCues is the most burned-in captions shown at once. One that would
// be another is left out: there is no room for it, and a caption file is
// not trusted to have few.
const maxLiveCues = 16

// newLayers prepares the overlays and burned-in captions of a timeline for
// a canvas. frameAt gives the output frame of a time on the timeline, which
// is total frames long. It returns nil when there is nothing to lay over.
func newLayers(t *Timeline, cv Canvas, burn []burnItem, frameAt func(time.Duration) int64, total int64) (*layers, error) {
	ls := &layers{cv: cv}
	for _, it := range t.overlays {
		l, err := newImageLayer(it, cv, frameAt, total)
		if err != nil {
			return nil, fmt.Errorf("govideo: overlay %s: %w", it.path, err)
		}
		if l != nil {
			ls.images = append(ls.images, l)
		}
	}
	fonts := map[string]*process.Font{}
	for _, it := range burn {
		if err := ls.addCues(it, fonts, frameAt, total); err != nil {
			return nil, fmt.Errorf("govideo: captions %s: %w", it.path, err)
		}
	}
	ls.arrange()
	if len(ls.images) == 0 && len(ls.cues) == 0 {
		return nil, nil
	}
	return ls, nil
}

// newImageLayer reads the image of an overlay and puts it in its place. It
// returns nil for an overlay that never shows: one that starts after the
// timeline ends, or lies wholly off the canvas.
func newImageLayer(it overlayItem, cv Canvas, frameAt func(time.Duration) int64, total int64) (*imageLayer, error) {
	o := it.opts
	for _, v := range [...]float64{o.Width, o.Height, o.X, o.Y, o.Opacity} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("the options are not finite (%+v)", o)
		}
	}
	switch {
	case o.Width < 0 || o.Height < 0:
		return nil, fmt.Errorf("Width and Height must not be negative (%v, %v)", o.Width, o.Height)
	case o.Opacity < 0 || o.Opacity > 1:
		return nil, fmt.Errorf("Opacity must be between 0 and 1 (%v)", o.Opacity)
	case o.Start < 0 || o.Duration < 0 || o.FadeIn < 0 || o.FadeOut < 0:
		return nil, fmt.Errorf("Start, Duration and the fades must not be negative")
	case o.Anchor < AnchorCenter || o.Anchor > AnchorBottomRight:
		return nil, fmt.Errorf("unknown anchor %d", o.Anchor)
	}
	img, format, orient, err := decodeImage(it.path)
	if err != nil {
		return nil, unprefixed(err, it.path)
	}
	// Lossy WebP holds limited-range samples, as video does.
	cut := process.NewCutout(process.Orient(img, orient), format == "webp")
	iw, ih := cut.Size()
	if iw <= 0 || ih <= 0 {
		return nil, fmt.Errorf("the image is empty")
	}

	l := &imageLayer{start: frameAt(o.Start), end: total, opacity: o.Opacity,
		fadeIn: frameAt(o.FadeIn), fadeOut: frameAt(o.FadeOut)}
	if o.Duration > 0 {
		l.end = min(total, frameAt(o.Start+o.Duration))
	}
	if l.opacity == 0 {
		l.opacity = 1
	}
	if l.start >= l.end {
		return nil, nil
	}

	// The size, then the place, both on whole pixels: an image that stands
	// still is sharpest so, and an image at its own size is not resampled.
	cw, ch := float64(cv.Width), float64(cv.Height)
	w, h := float64(iw), float64(ih)
	switch {
	case o.Width > 0 && o.Height > 0:
		w, h = o.Width*cw, o.Height*ch
	case o.Width > 0:
		w = o.Width * cw
		h = w * float64(ih) / float64(iw)
	case o.Height > 0:
		h = o.Height * ch
		w = h * float64(iw) / float64(ih)
	}
	w, h = math.Max(1, math.Round(w)), math.Max(1, math.Round(h))
	// How far along the canvas the anchor is, each way: 0, a half or 1.
	ax := [...]float64{0.5, 0, 0.5, 1, 0, 1, 0, 0.5, 1}[o.Anchor]
	ay := [...]float64{0.5, 0, 0, 0, 0.5, 0.5, 1, 1, 1}[o.Anchor]
	x := math.Round(ax*(cw-w) + o.X*cw)
	y := math.Round(ay*(ch-h) + o.Y*ch)
	if l.ov = cut.Place(cv.Width, cv.Height, x, y, w, h); l.ov == nil {
		return nil, nil
	}
	return l, nil
}

// unprefixed returns err without the "govideo: path: " that the readers of
// source files put before theirs, for a caller that names the file itself.
func unprefixed(err error, path string) error {
	if s := "govideo: " + path + ": "; strings.HasPrefix(err.Error(), s) {
		return wrapped{strings.TrimPrefix(err.Error(), s), err}
	}
	return err
}

// wrapped is an error under another message.
type wrapped struct {
	msg string
	err error
}

func (w wrapped) Error() string { return w.msg }
func (w wrapped) Unwrap() error { return w.err }

// resolve fills in what a caption style leaves to the canvas (see
// CaptionStyle).
func (s CaptionStyle) resolve(cv Canvas) (CaptionStyle, error) {
	if math.IsNaN(s.FontSize) || math.IsInf(s.FontSize, 0) || s.FontSize < 0 || s.MarginV < 0 {
		return s, fmt.Errorf("the style's FontSize and MarginV must not be negative (%v, %d)", s.FontSize, s.MarginV)
	}
	d := DefaultCaptionStyle
	if s.Font == "" && s.FontSize == 0 && s.Color == nil && s.Outline == nil && s.Background == nil && s.MarginV == 0 {
		s.Color, s.Outline = d.Color, d.Outline
	}
	k := float64(cv.Height) / 1080
	if s.FontSize == 0 {
		s.FontSize = math.Max(d.FontSize*k, 4)
	}
	if s.MarginV == 0 {
		s.MarginV = int(math.Round(float64(d.MarginV) * k))
	}
	return s, nil
}

// addCues lays out the cues of one caption file for burning in.
func (ls *layers) addCues(it burnItem, fonts map[string]*process.Font, frameAt func(time.Duration) int64, total int64) error {
	st, err := it.style.resolve(ls.cv)
	if err != nil {
		return err
	}
	ts := process.TextStyle{Size: st.FontSize, Color: st.Color, Outline: st.Outline, Box: st.Background}
	if st.Font != "" {
		if ts.Font = fonts[st.Font]; ts.Font == nil {
			data, err := os.ReadFile(st.Font)
			if err != nil {
				return err
			}
			if ts.Font, err = process.ParseFont(data); err != nil {
				return fmt.Errorf("font %s: %w", st.Font, err)
			}
			fonts[st.Font] = ts.Font
		}
	}
	for _, q := range it.cues {
		if strings.TrimSpace(q.Text) == "" {
			continue
		}
		c := &burnCue{start: frameAt(q.Start), margin: st.MarginV, id: int64(len(ls.cues))}
		// A caption shows for a frame at least, however short it is.
		if c.end = min(max(frameAt(q.End), c.start+1), total); c.start >= c.end {
			continue
		}
		if c.block, err = ts.Layout(q.Text, ls.cv.Width*9/10, ls.cv.Height); err != nil {
			return err
		}
		ls.cues = append(ls.cues, c)
	}
	return nil
}

// arrange gives every burned-in caption its place: centred, its margin
// above the bottom of the canvas, or, where captions that are still on are
// in the way, above them, as players stack captions that overlap in time. A
// caption keeps its place for as long as it is on.
func (ls *layers) arrange() {
	slices.SortStableFunc(ls.cues, func(a, b *burnCue) int {
		switch {
		case a.start < b.start:
			return -1
		case a.start > b.start:
			return 1
		}
		return 0
	})
	var live []*burnCue
	kept := ls.cues[:0]
	for _, c := range ls.cues {
		live = slices.DeleteFunc(live, func(e *burnCue) bool { return e.end <= c.start })
		if len(live) >= maxLiveCues {
			continue
		}
		w, h := c.block.Size()
		c.x = max(ls.cv.Width-w, 0) / 2 &^ 1
		y := (ls.cv.Height - c.margin - h) &^ 1
		for moved := true; moved; {
			moved = false
			for _, e := range live {
				if _, eh := e.block.Size(); y < e.y+eh && e.y < y+h {
					y, moved = e.y-h, true
				}
			}
		}
		c.y = max(y, 0)
		live = append(live, c)
		kept = append(kept, c)
	}
	clear(ls.cues[len(kept):])
	ls.cues = kept
}

// frame lays what is on at output frame n over the picture base, and
// returns what to hand to the video sink: a picture, or nil when the last
// one written is still the picture. fresh says that base is not the picture
// of the frame before; owned that base may be drawn on, where otherwise it
// is copied first. The picture returned is good until the next call.
func (ls *layers) frame(n int64, base *codec.VideoFrame, fresh, owned bool) (*codec.VideoFrame, error) {
	st := ls.state[:0]
	for i, l := range ls.images {
		if n >= l.start && n < l.end {
			if w := l.weight(n); w > 0 {
				st = append(st, int64(i)<<16|w)
			}
		}
	}
	for ls.next < len(ls.cues) && ls.cues[ls.next].start <= n {
		ls.live = append(ls.live, ls.cues[ls.next])
		ls.next++
	}
	ls.live = slices.DeleteFunc(ls.live, func(c *burnCue) bool {
		if c.end > n {
			return false
		}
		c.ov, c.block = nil, nil
		return true
	})
	for _, c := range ls.live {
		st = append(st, -1-c.id)
	}
	ls.state = st
	same := slices.Equal(st, ls.last)
	ls.last = append(ls.last[:0], st...)
	switch {
	case same && !fresh:
		return nil, nil
	case len(st) == 0:
		// Nothing is on. The picture goes out even if it is the one before,
		// when what was written last had something over it.
		return base, nil
	}
	pic := base
	if !owned {
		ls.scratch = copyFrame(ls.scratch, base)
		pic = ls.scratch
	}
	for _, l := range ls.images {
		if n >= l.start && n < l.end {
			if w := l.weight(n); w > 0 {
				l.ov.Over(pic, float64(w)/overSteps)
			}
		}
	}
	for _, c := range ls.live {
		if !c.drawn {
			c.drawn = true
			img, err := c.block.Draw()
			if err != nil {
				return nil, err
			}
			w, h := c.block.Size()
			c.ov = process.NewCutout(img, false).Place(ls.cv.Width, ls.cv.Height, float64(c.x), float64(c.y), float64(w), float64(h))
		}
		c.ov.Over(pic, 1)
	}
	return pic, nil
}

// copyFrame copies the picture f into into, which is reused when it is
// large enough (it may be nil), and returns it.
func copyFrame(into, f *codec.VideoFrame) *codec.VideoFrame {
	into = into.Reuse(f.Width, f.Height)
	into.Matrix, into.FullRange = f.Matrix, f.FullRange
	plane := func(dst, src []byte, stride, w, h int) {
		for y := range h {
			copy(dst[y*w:(y+1)*w], src[y*stride:y*stride+w])
		}
	}
	cw, ch := f.ChromaSize()
	plane(into.Y, f.Y, f.YStride, f.Width, f.Height)
	plane(into.Cb, f.Cb, f.CStride, cw, ch)
	plane(into.Cr, f.Cr, f.CStride, cw, ch)
	return into
}
