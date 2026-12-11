package govideo

import (
	"image/color"
	"time"
)

// FitMode says how a source picture is placed on the canvas.
type FitMode int

const (
	Contain FitMode = iota // scale to fit; letterbox or pillarbox with the background
	Cover                  // scale to fill; crop the overflow
	Stretch                // scale to the canvas, ignoring aspect ratio
)

// Canvas is the fixed output picture format of a timeline.
type Canvas struct {
	Width, Height int         // default 1920x1080
	FrameRate     Rational    // constant output rate; default 30/1
	Fit           FitMode     // how sources of other shapes are placed
	Background    color.Color // shown in the padding and behind transparent stills; default black
}

// DeinterlaceMode says whether a clip's frames are taken to be interlaced:
// two fields captured half a frame apart, one on the even rows and one on
// the odd rows. Such a frame is shown as two pictures, one per field, each
// with the other field's rows interpolated; shown whole, whatever moved
// between the fields is drawn twice, as a comb.
type DeinterlaceMode int

const (
	// DeinterlaceAuto follows the stream. H.264 says for every picture
	// whether it is a pair of fields and which comes first; other codecs
	// are shown as decoded.
	DeinterlaceAuto DeinterlaceMode = iota
	// DeinterlaceOff shows frames as they are decoded, for a stream marked
	// interlaced whose pictures are not.
	DeinterlaceOff
	// DeinterlaceTopFirst and DeinterlaceBottomFirst treat every frame as two
	// fields in the order named, for a stream that is interlaced but does
	// not say so, or says it wrongly.
	DeinterlaceTopFirst
	DeinterlaceBottomFirst
)

// TransitionType selects how one segment gives way to the next.
type TransitionType int

const (
	// Crossfade dissolves the picture of the outgoing segment into that of
	// the incoming one, and fades the sound of the first out as the sound of
	// the second comes in.
	Crossfade TransitionType = iota
)

// Transition joins a segment to the one before it on the timeline. It is
// set on the incoming segment. The zero value is a plain cut.
//
// For Duration the two segments are shown together: the incoming segment
// starts that long before the outgoing one ends, so each transition makes
// the timeline shorter by its Duration, and the material it mixes is the end
// of one segment and the start of the other, nothing beyond what a cut
// would have shown. A segment must be at least as long as the transitions at
// its two ends together; the first segment has no transition.
//
// The pictures are mixed in proportion to the time elapsed. The sounds are
// mixed with equal-power gains, which keep the loudness of two unrelated
// sounds even through the join.
type Transition struct {
	Type     TransitionType
	Duration time.Duration // 0 for a cut
}

// ClipOptions configures a clip added with AddClip.
type ClipOptions struct {
	Trim        TimeRange       // part of the source to use; the zero value uses all of it
	Mute        bool            // drop the clip's own audio
	Gain        float64         // linear gain for the clip's audio; 0 means 1.0
	Deinterlace DeinterlaceMode // how interlaced video is handled; the zero value follows the stream

	// FadeIn and FadeOut are how long the clip takes to appear at its start
	// and to disappear at its end: the picture fades from and to the canvas
	// background and the clip's sound from and to silence, both in
	// proportion to the time elapsed. Fades take place within the clip and
	// do not change its length. For one segment dissolving into the next
	// use Transition.
	FadeIn, FadeOut time.Duration
	// Transition is how the clip replaces the segment before it.
	Transition Transition
}

// Placement says where a picture sits on the canvas, relative to where the
// canvas's Fit mode puts it. The zero value leaves it there.
type Placement struct {
	// Scale magnifies the fitted picture about its centre: 1.2 shows it a
	// fifth larger, so that its edges pass out of view (or, where it did not
	// fill the canvas, so that it fills more of it), and 0.5 shows it at
	// half size with the background around it. 0 means 1.
	Scale float64
	// X and Y move the picture's centre away from the centre of the canvas,
	// as fractions of the canvas width and height: X 0.1 puts it a tenth of
	// the canvas width to the right, Y -0.1 a tenth of the height up.
	X, Y float64
}

// ImageOptions configures a still image added with AddImage.
type ImageOptions struct {
	// From and To move the picture while it is shown, the pan and zoom often
	// called the Ken Burns effect: it starts at the placement From and goes
	// at a steady rate to the placement To, which it reaches as the image
	// ends. To{Scale: 1.15} is a slow zoom in; From{Scale: 1.2, X: 0.1} with
	// To{Scale: 1.2, X: -0.1} pans from the left of the picture to the right.
	// With both left zero the picture stays as the Fit mode places it; with
	// the two equal it stays at that placement.
	From, To Placement

	// FadeIn and FadeOut fade the picture from and to the canvas background
	// at the start and end of the time it is shown, within that time.
	FadeIn, FadeOut time.Duration
	// Transition is how the image replaces the segment before it.
	Transition Transition
}

// AudioMode says how an added audio file joins the output.
type AudioMode int

const (
	Mix     AudioMode = iota // sum into the programme audio
	Track                    // carry as a separate audio track
	Replace                  // substitute the programme audio over its span
)

// AudioOptions configures an audio file added with AddAudio.
type AudioOptions struct {
	Mode     AudioMode
	Gain     float64       // linear gain; 0 means 1.0
	Start    time.Duration // position on the timeline
	Trim     TimeRange     // part of the source to use; zero value uses all
	FadeIn   time.Duration
	FadeOut  time.Duration
	Language string // ISO 639-2 code for Track mode
}

// CaptionMode says how captions are delivered.
type CaptionMode int

const (
	// Soft puts the captions in a subtitle track that the viewer turns on
	// and off.
	Soft CaptionMode = iota
	// Burn draws the captions into the picture, where every player shows
	// them and none can hide them. The file then has no subtitle track for
	// them.
	Burn
)

// CaptionStyle is the look of burned-in captions. The text is centred near
// the bottom of the picture; a line too long for nine tenths of the canvas
// width is broken between words. Text is laid out a character at a time,
// which serves the Latin, Greek and Cyrillic scripts but not those that
// need shaping, such as Arabic and the Indic scripts.
//
// The zero value is DefaultCaptionStyle with its sizes scaled to the canvas
// height. Once any field is set the others mean what they say, except that
// a FontSize or MarginV of 0 is still the scaled default and a nil Color is
// white.
type CaptionStyle struct {
	// Font is the path of a TrueType or OpenType font file. Empty is the
	// built-in typeface, Go Bold.
	Font       string
	FontSize   float64     // in canvas pixels
	Color      color.Color // of the letters
	Outline    color.Color // around the letters, a twelfth of FontSize wide; nil for none
	Background color.Color // a box behind the text, which may be translucent; nil for none
	MarginV    int         // from the bottom of the canvas to the bottom of the text, in canvas pixels
}

// DefaultCaptionStyle is white text with a black outline near the bottom,
// with sizes for a canvas 1080 pixels high.
var DefaultCaptionStyle = CaptionStyle{FontSize: 48, Color: color.White, Outline: color.Black, MarginV: 60}

// CaptionOptions configures captions added with AddCaptions.
type CaptionOptions struct {
	Mode     CaptionMode
	Style    CaptionStyle  // for Burn
	Offset   time.Duration // shift applied to every cue
	Language string        // ISO 639-2 code of the subtitle track
	Sidecar  bool          // also write a .vtt file next to the output
}

// Anchor names a point of the canvas: its centre, a corner, or the middle
// of an edge. An overlay anchored there has its own point of that name on
// it, so AnchorBottomRight puts the overlay in the bottom right corner.
type Anchor int

const (
	AnchorCenter Anchor = iota
	AnchorTopLeft
	AnchorTop
	AnchorTopRight
	AnchorLeft
	AnchorRight
	AnchorBottomLeft
	AnchorBottom
	AnchorBottomRight
)

// OverlayOptions configures an image laid over the picture with AddOverlay.
// The zero value shows the image for the whole timeline, in the middle of
// the canvas, at its own size.
type OverlayOptions struct {
	// Start is when the overlay appears, on the timeline, and Duration how
	// long it is shown. A Duration of 0 shows it to the end.
	Start, Duration time.Duration

	// Width and Height are the size of the overlay as fractions of the
	// canvas width and height: Width 0.15 makes it 15% of the canvas wide.
	// With one of them 0 the other follows from the shape of the image; with
	// both 0 the image is shown at its own size, a pixel of it to a pixel of
	// the canvas. With both set the image is stretched to them.
	Width, Height float64

	// Anchor is the point of the canvas the overlay is placed against, and
	// X and Y move it from there, as fractions of the canvas width and
	// height: with AnchorBottomRight, X -0.02 and Y -0.03 leave a margin of
	// 2% of the width to its right and 3% of the height below it. The
	// overlay is placed on whole pixels and may lie partly outside the
	// canvas.
	Anchor Anchor
	X, Y   float64

	// Opacity is how much of the overlay shows where the image is opaque: 1
	// all of it, 0.5 half, mixed with the picture under it. 0 means 1.
	Opacity float64

	// FadeIn and FadeOut are how long the overlay takes to appear at its
	// start and to disappear at its end, within the time it is shown.
	FadeIn, FadeOut time.Duration
}

type itemKind int

const (
	itemClip itemKind = iota
	itemImage
	itemGenerated
)

type item struct {
	kind  itemKind
	path  string
	dur   time.Duration // images
	clip  ClipOptions
	image ImageOptions
	gen   GenerateOptions
}

// joining returns the fades and the transition of the item, which every
// kind of segment has.
func (it item) joining() (fadeIn, fadeOut time.Duration, tr Transition) {
	switch it.kind {
	case itemImage:
		return it.image.FadeIn, it.image.FadeOut, it.image.Transition
	case itemGenerated:
		return it.gen.FadeIn, it.gen.FadeOut, it.gen.Transition
	}
	return it.clip.FadeIn, it.clip.FadeOut, it.clip.Transition
}

// label names the item in error messages.
func (it item) label() string {
	if it.kind == itemGenerated {
		return "generated " + it.gen.Pattern.String() + " segment"
	}
	return it.path
}

type audioItem struct {
	path string
	opts AudioOptions
}

type captionItem struct {
	path string
	opts CaptionOptions
}

type overlayItem struct {
	path string
	opts OverlayOptions
}

// Timeline is an ordered sequence of clips, still images and generated
// segments, plus audio files, captions and images laid over it. Nothing is
// read until Export.
type Timeline struct {
	canvas   Canvas
	items    []item
	audio    []audioItem
	captions []captionItem
	overlays []overlayItem
}

// NewTimeline returns an empty timeline with the given canvas.
func NewTimeline(c Canvas) *Timeline {
	if c.Width <= 0 || c.Height <= 0 {
		c.Width, c.Height = 1920, 1080
	}
	if c.FrameRate.Num <= 0 || c.FrameRate.Den <= 0 {
		c.FrameRate = R(30, 1)
	}
	if c.Background == nil {
		c.Background = color.Black
	}
	return &Timeline{canvas: c}
}

// AddClip appends a video (or audio-only) file to the timeline.
func (t *Timeline) AddClip(path string, o ClipOptions) {
	t.items = append(t.items, item{kind: itemClip, path: path, clip: o})
}

// AddImage appends a still image shown for d, with silence on the audio side.
// The image may be a PNG, JPEG, GIF or WebP file, or, where the operating
// system decodes it (macOS; Windows with the HEIF Image and HEVC Video
// Extensions), a HEIC file: elsewhere a HEIC file is an ErrCodecUnavailable
// when the timeline is exported.
func (t *Timeline) AddImage(path string, d time.Duration, o ImageOptions) {
	t.items = append(t.items, item{kind: itemImage, path: path, dur: d, image: o})
}

// AddAudio lays an audio file over the timeline.
func (t *Timeline) AddAudio(path string, o AudioOptions) {
	t.audio = append(t.audio, audioItem{path, o})
}

// AddCaptions attaches an SRT or WebVTT file, timed against the timeline:
// as a subtitle track, or drawn into the picture (CaptionOptions.Mode).
func (t *Timeline) AddCaptions(path string, o CaptionOptions) {
	t.captions = append(t.captions, captionItem{path, o})
}

// AddOverlay lays an image over the picture: a logo in a corner, a
// watermark. The image may be a file of any kind AddImage takes; where it
// is transparent or translucent the picture under it shows. It lies over
// whatever the timeline shows while it is on, fades and transitions
// included, and under burned-in captions; an overlay added later lies over
// those added before.
func (t *Timeline) AddOverlay(path string, o OverlayOptions) {
	t.overlays = append(t.overlays, overlayItem{path, o})
}
