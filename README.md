# govideo

A Go package for combining video clips, still images, audio tracks and captions into one exported video, plus `videoprobe`, a pure-Go media inspector (an `ffprobe` subset).

```
go get github.com/gomcpgo/govideo
```

Requires Go 1.27 or later. No cgo.

**A faster build.** Scaling, the mixing of two pictures (dissolves, fades), the colour conversions, the tone mapping of high dynamic range clips, the sample-rate conversion of sound and the two filters of the VP9 decoder have vector code (NEON on arm64, AVX2 on amd64) that the Go toolchain compiles only when asked, because the `simd/archsimd` package it is written with is still an experiment:

```
GOEXPERIMENT=simd go build ./...
```

Scaling is then about three times as fast, a dissolve, a fade or a colour conversion five to seven times, and tone mapping and the conversion of sound to another sample rate two and a half times. An export of a high dynamic range clip takes a third to two fifths less time, one of a VP9 clip a quarter to two fifths less, and one of a clip that is only reduced a tenth less (measured on an Apple M1 Pro); one of a clip that is not BT.709 limited range takes a quarter to a third less (measured on an Intel Core i7). The pictures and the sound are the same, byte for byte, as the default build's. `govideo.BuildInfo().SIMD` reports whether the vector code is in use.

In either build, scaling, tone mapping, the conversion of a clip that is not BT.709 limited range and the turning of a rotated clip's pictures share the rows of a picture among the processors (`GOMAXPROCS`), and the picture is the same bytes however many there are.

> **Status: phase 1 in progress.** On **macOS** and **Windows**, H.264, HEVC and AAC are decoded through the system codecs (VideoToolbox and AudioToolbox; Media Foundation), and the widely playable **H.264 + AAC** export works. The Windows backend is new: it decodes video on the graphics processor where there is one (and in software otherwise), encodes with the software encoder only, and has run on x64 only. Linux has no system codecs, so there only Motion JPEG, VP8, VP9, LPCM, MP3, FLAC and Opus input work for now, with FLAC as an audio output. The native AV1 codec and the Opus encoder are not written yet. See [Roadmap](#roadmap).

## Inspecting media: `videoprobe`

```go
info, err := videoprobe.ProbeFile(ctx, "clip.mov")
for _, s := range info.Streams {
    fmt.Println(s.Kind, s.Codec, s.Profile, s.Duration)
    if v := s.Video; v != nil {
        fmt.Println(v.Width, v.Height, v.FrameRate, v.Rotation, v.HDR, v.VFR)
    }
}
js, _ := info.JSON() // field names close to `ffprobe -show_format -show_streams -of json`
```

`videoprobe` reads container structure and codec configuration headers only. It never decodes media, has no third-party dependencies, and works the same on macOS, Windows and Linux.

| | Supported |
|---|---|
| Containers | MP4, MOV, 3GP, fragmented MP4, Matroska, WebM (including files with no duration or cues), AVI, WAV, MP3, FLAC, Ogg (Opus streams), MPEG transport streams (`.ts`, `.m2ts`, `.mts`) |
| Video headers | H.264, HEVC, AV1, VP8, VP9; ProRes and Motion JPEG are identified |
| Audio headers | AAC (LC, HE-AAC, HE-AACv2), Opus, FLAC, MP3, ALAC, LPCM |
| Reported | duration, start time, frame rate, variable-frame-rate flag, coded and display size, aspect ratio, rotation, bit depth, chroma format, colour tags, HLG/PQ, Dolby Vision configuration, sample rate, channels, language, faststart, fragmentation, tags |

An MP3 file's length comes from the Xing, Info or VBRI header that most encoders write, and is the length of the sound: where the header states the encoder's delay and padding, they are left out, and the decoder's own delay with them, as ffmpeg leaves them out when it decodes the file. A file with no such header is measured by reading every frame header, which gives the exact length of a variable-rate file at the cost of reading it through. (ffprobe estimates such a file from its bit rate, so the two can disagree; `videoprobe`'s figure is the one the file decodes to.)

A FLAC file's length is the one its header states, and where the header leaves it out (a file written to a pipe), it is taken from the last frame, without reading the file through. Its tags (the Vorbis comment block) are in `Info.Tags`, their names in lower case.

An Opus file (`.opus`, or `.ogg` with an Opus stream in it) is reported with the format `ogg`. Its length is the position its last page states, less where its first packet starts and less the samples its header says to drop: the length of what a player plays, found without reading the file through. Its tags (the comment header) are in `Info.Tags`. An Ogg file with no Opus stream in it (Vorbis, FLAC, Theora) is not read.

## One picture from a video: `govideo.Frame`

```go
img, err := govideo.Frame(ctx, "clip.mp4", govideo.FrameOptions{
    At:    2 * time.Second, // past the end gives the last frame
    Width: 320,             // the height follows; leave both zero for the full size
})
// img is an *image.RGBA: encode it with image/jpeg or image/png.
```

`Frame` decodes the picture on screen at a given time, for a thumbnail or a poster frame. It starts from the sync sample before that time, so a frame late in a long file costs no more than an early one. The picture comes out upright (the file's rotation is applied) and with square pixels. It reads the same files and codecs as clips do, with the same platform limits: H.264 and HEVC on macOS and Windows, Motion JPEG everywhere.

## Building a video: `govideo`

```go
tl := govideo.NewTimeline(govideo.Canvas{
    Width: 1920, Height: 1080,
    FrameRate: govideo.R(30, 1),
    Fit:       govideo.Contain,
})
tl.AddGenerated(2*time.Second, govideo.GenerateOptions{
    Pattern: govideo.PatternGradient, Color: color.RGBA{20, 30, 90, 255}, Color2: color.Black,
    Text:    "Summer 2026",
})
tl.AddImage("title.png", 3*time.Second, govideo.ImageOptions{
    To: govideo.Placement{Scale: 1.15}, // a slow zoom in
})
tl.AddClip("intro.mov", govideo.ClipOptions{
    Trim:       govideo.Range(2*time.Second, 14*time.Second),
    Transition: govideo.Transition{Type: govideo.Crossfade, Duration: time.Second / 2},
    FadeOut:    time.Second,
})
tl.AddAudio("music.wav", govideo.AudioOptions{Mode: govideo.Mix, Gain: 0.3, FadeOut: 2 * time.Second})
tl.AddOverlay("logo.png", govideo.OverlayOptions{ // a logo in the corner, for the whole video
    Anchor: govideo.AnchorBottomRight, X: -0.02, Y: -0.03, Width: 0.12, Opacity: 0.8,
})
tl.AddCaptions("subs.srt", govideo.CaptionOptions{Sidecar: true})   // a subtitle track
tl.AddCaptions("subs.srt", govideo.CaptionOptions{Mode: govideo.Burn}) // or drawn into the picture

err := tl.Export(ctx, "out.mp4", govideo.ExportOptions{
    Profile:  govideo.ProfileAuto, // H.264 + AAC where the system has the encoders
    Progress: func(p govideo.Progress) { fmt.Printf("%d/%d\n", p.Frame, p.TotalFrames) },
})
```

The sound of a timeline can be written by itself, for example a recording made ready for speech recognition:

```go
tl := govideo.NewTimeline(govideo.Canvas{})
tl.AddClip("meeting.mp4", govideo.ClipOptions{Trim: govideo.Range(0, 30*time.Minute)})

err := tl.ExportAudio(ctx, "meeting.m4a", govideo.AudioExportOptions{SampleRate: 16000, Channels: 1})
```

What works today:

- **Clips** in MP4, MOV, 3GP, Matroska, AVI or MPEG transport streams, with trimming. (Of a transport stream H.264 and AAC are read; an AVCHD clip whose sound is AC-3 exports with `Mute` set.) Video: H.264 (including interlaced streams; 10-bit and 4:2:2 streams on macOS only) and HEVC (8-bit and 10-bit; on Windows 4:2:0 only), both on macOS and Windows, and Motion JPEG. Interlaced H.264 is deinterlaced: each frame is shown as its two fields, in the order the stream gives, so a 50 or 60 fps canvas keeps all of the motion and a slower one shows no combing. Audio: AAC (LC, HE-AAC, HE-AACv2, xHE-AAC; macOS and Windows, up to 5.1 on Windows), MP3, FLAC, LPCM; multichannel audio is mixed down to stereo at the usual level (ITU-R BS.775). Rotation and mirroring metadata are applied; B-frame reordering, edit lists and encoder priming are handled, so picture and sound stay aligned across joins. Fragmented MP4 and variable frame rate sources work. A file that was cut short plays as far as it goes. High dynamic range clips (HLG and PQ: iPhone and Android HDR video, HDR10, HDR10+, and Dolby Vision with an HLG or HDR10 base layer) are tone-mapped to the standard range and BT.709 colours, so they sit beside ordinary clips without looking washed out.
- **Still images** (PNG, JPEG, GIF, WebP, and HEIC on macOS and Windows) shown for a set duration. The EXIF orientation of a JPEG, PNG or WebP picture is applied, and the rotation and mirroring a HEIC file states, so a photo comes out the right way up. Transparent parts show the canvas background colour.
- **HEIC photos**, the format phones save by default, are decoded by the operating system, because the picture inside is HEVC (see the codec policy below): ImageIO on macOS, the Windows Imaging Component on Windows, which needs the HEIF Image Extensions and the HEVC Video Extensions from the Microsoft Store. An AVIF still goes the same way where the system has a decoder for it. Elsewhere, and on a Windows without the extensions, such a still is refused with an error that says what is missing.
- **Mixed shapes and frame rates.** Every source is scaled onto the canvas (`Contain`, `Cover` or `Stretch`) and resampled to the canvas frame rate by timestamp. A clip whose pixels are not square (DV, some broadcast and camera files) is shown in the shape the file states.
- **Pan and zoom over a still** ("Ken Burns"): `ImageOptions.From` and `To` give where the picture sits at the start and at the end (a magnification and an offset from the centre), and it moves between them at a steady rate, positioned to a fraction of a pixel so that slow motion is smooth.
- **Fades and crossfades.** `FadeIn` and `FadeOut` on any clip, image or generated segment fade its picture from and to the canvas background and its sound from and to silence. `Transition` on a segment dissolves the one before into it, picture and sound, over the given time; the two overlap for that long, so the timeline gets shorter by it. Times given to `AddAudio` and caption files refer to the timeline as it then is.
- **Generated segments** (`AddGenerated`): a solid colour, colour bars, a gradient, a checkerboard, or an animated test card that carries a timecode and a machine-readable frame number; optional centred text for title cards (Latin script); optional sine tone or once-a-second beep.
- **Audio** from WAV, MP3, FLAC and Opus files or the audio track of any supported clip: mixed into the programme with gain and fades, carried as a separate track, or replacing the programme audio. Everything is resampled to 48 kHz stereo.
- **MP3** is decoded by a decoder written in Go, on every platform: MPEG-1, MPEG-2 and MPEG-2.5 layer III, in `.mp3` files and in MP4, MOV, Matroska and AVI. A file whose header states the encoder's delay starts where its sound does, without the silence an MP3 file otherwise begins with, and a trim far into a long file does not decode what comes before it. Layers I and II (`.mp2`) and free-format streams are not decoded.
- **FLAC** is decoded by a decoder written in Go, on every platform: every sample size from 4 to 32 bits, 1 to 8 channels, blocks of fixed or varying size, in `.flac` files and in MP4 and Matroska. Decoding is exact, and tested to be: a FLAC file carries a checksum of its sound, and the standard's example files and the IETF decoder test files all decode to theirs. A trim far into a long file goes to its place without reading what comes before, though a `.flac` file has no index: a frame is found by its number. A frame that fails its checksum is silence of its own length, so the sound after damage stays in place. What govideo writes as `.flac` it reads back to the sample.
- **Opus** is decoded by a decoder written in Go, on every platform: speech, music and the two together, packets of 2.5 to 120 ms, mono, stereo and surround up to 7.1, in `.opus` and `.ogg` files and in WebM, Matroska and MP4. It is adapted from the reference decoder of the standard (RFC 6716; see [NOTICE](NOTICE)) and held to it: it reads the standard's test vectors symbol for symbol and gives their samples to within a step of 16 bits. The sound is at 48 kHz whatever was encoded, starts where the file says it does (the samples a header says to drop are dropped) and ends where the file says it ends. A trim far into a long file decodes a second ahead of the cut and nothing before that. Ambisonic streams are refused, and other audio in Ogg (Vorbis, FLAC) is not read yet.
- **VP8** is decoded by a decoder written in Go, on every platform: what Firefox and Chrome record, in WebM and Matroska files. It is adapted from the reference decoder printed in the format's specification (RFC 6386; see [NOTICE](NOTICE)), and its pictures are the ones every other decoder gives, sample for sample: the format's test vectors decode to the checksums published with them, and the tests compare whole pictures with ffmpeg's. A stream whose picture changes size on the way (a window resized while it is recorded) is followed, a stream that starts between key frames shows nothing until its first key frame, and a trim starts at the key frame before the cut. The rows of a picture are decoded on all the processors, behind one that reads the stream, and the pictures are the same bytes however many there are; there is no vector code yet. A 720p stream decodes at some 350 to 750 frames a second on an Apple M1 Pro. The transparency a WebM file may carry beside the picture is not read.
- **VP9** is decoded by a decoder written in Go, on every platform: profile 0 (8 bits, 4:2:0), which is what Chrome records and what most VP9 on the web is, in WebM, Matroska and MP4 files. It is written from the format's published specification, and its pictures are the ones every other decoder gives, sample for sample: the 341 profile 0 test vectors of the format decode to the checksums published with them, and the tests compare whole pictures with ffmpeg's. Frames that are not shown, frames that only show an earlier one again, tiles, lossless frames and reference frames of another size are all decoded; a stream whose picture changes size on the way is followed; a packet that holds several pictures (a stream in layers) shows the last of them. Streams of the other profiles (10 or 12 bits, or chroma at another size) are refused with an error that names the profile. The columns of tiles a picture is divided in are decoded on all the processors (two columns from 512 samples of width, four from 1024 and eight from 2048 in what browsers and YouTube write), and so is the filter that follows; the pictures are the same bytes however many there are. On an Apple M1 Pro a 1080p film decodes at about 140 frames a second and a 720p camera recording at about 240; with the vector code of its filters ("A faster build", above) at about 250 and 370.
- **Images laid over the video** (`AddOverlay`): a logo in a corner, a watermark. An image file of any kind a still can be, placed against a corner, an edge or the centre of the canvas, at its own size or a fraction of the canvas, for all of the timeline or part of it, with an opacity and fades. The image's transparency is kept through scaling, so no fringe of the colour under its transparent parts shows at its edges. A frame costs what the image covers of it, whatever the size of the image file.
- **Captions** from SRT or WebVTT: as a soft subtitle track (`tx3g`), with an optional `.vtt` sidecar for web players, or drawn into the picture (`Burn`), where every player shows them. Burned-in captions are centred near the bottom, long lines are broken between words, and captions that overlap in time are stacked. `CaptionStyle` sets the type size, the colours of the letters and of an outline, a box behind the text, the margin, and a TrueType or OpenType font file; without one the text is set in Go Bold. Text is laid out a character at a time, which serves the Latin, Greek and Cyrillic scripts; scripts that need shaping (Arabic, the Indic scripts) and right-to-left text are not supported.
- **Export**, with the index at the front of the file (faststart), in `.mp4` or `.mov`:
  - `ProfileCompatible`: H.264 High + AAC-LC, tagged BT.709. macOS and Windows. Video is encoded to a picture quality chosen by `Quality`, so the size follows the content: a slide show comes out small, a busy scene keeps its detail and takes what it needs. Where the system encoder has no quality mode (Intel Macs without a hardware encoder) an average bit rate chosen from the picture size is used. Set `VideoBitrate` when you need a predictable size instead (the two cannot be combined: the system encoder has no quality mode with a ceiling). The rate is a long-term average: the Windows encoder comes to it over several seconds, so a clip of a few seconds can come out well above it. `AudioBitrate` sets the audio rate.
  - `ProfileIntermediate`: Motion JPEG + 16-bit LPCM, using only native codecs, on every platform. The files are large; this is a format that editors and ffmpeg read, not a delivery format.
  - `ProfileAuto` (the default) picks `ProfileCompatible` when the system has the encoders, else `ProfileIntermediate`.
- **Audio-only export** (`ExportAudio`): the timeline's sound as a file, at a sample rate and channel count of your choosing (48 kHz stereo unless you say otherwise; one channel is the two mixed to mono). No picture is decoded, so it is fast, and a clip gives its sound even where its video has no decoder.
  - `.wav`: 16-bit PCM, on every platform. Up to 4 GB, which is 37 hours at 16 kHz mono and 6 hours at 48 kHz stereo.
  - `.flac`: the same 16-bit samples compressed without loss, by an encoder written in Go, on every platform. About half the size of the `.wav`, less for clean sound: speech at 16 kHz mono takes a little over 1 MB a minute. Every sample decodes exactly as it went in; the file carries a checksum of them.
  - `.m4a`: AAC-LC from the system encoder, on macOS and Windows. The Windows encoder has no 8 or 12 kHz output. `Bitrate` is taken to the nearest rate the encoder has for the layout; left at 0, the encoder chooses (24 kbit/s for 16 kHz mono, about 11 MB an hour; 128 kbit/s for 48 kHz stereo).
  - The file is as long as the timeline to the sample, and segments start and end on the sample nearest their time, not on a frame of the canvas. An `AddAudio` file in `Track` mode, which is a separate track of a video, is left out.

Known limits: the tone curve for HDR sources is a fixed one that suits camera footage (a film graded for HDR comes out a little dark), PQ light above 1000 cd/m² comes out white, and Dolby Vision and HDR10+ metadata are not used; deinterlacing rebuilds each field on its own, so a stream marked interlaced whose pictures are not loses vertical detail (set `ClipOptions.Deinterlace` to `DeinterlaceOff` for such a clip, or to a field order for an interlaced stream that is not marked); H.264 output has no B-frames (on the system encoder they did not make files smaller); an overlay stands still (it has no pan or zoom) and is always an image, not a clip; burned-in captions have one style for a whole file, and the markup of a caption file (italics, colours, positions) is dropped; a HEIC or AVIF still is the picture the system's decoder gives, in 8 bits, and its colours are not converted from the camera's primaries (a phone's Display P3) to the canvas's, as a JPEG's are not; on Windows that decoder does not read the transparency of a HEIC file, and it does not take the colour matrix from the file (a phone's photos come out right; a HEIC file with no colour profile whose picture is BT.601, and any AVIF file, come out with reds and greens a little off).

Anything that needs a codec this host lacks fails with `*govideo.ErrCodecUnavailable`, which names the codec, the operation and the reason. That includes streams the system decoder refuses (AAC Main and LTP profiles, for example) and HEIC stills where the system cannot decode them. A file in a container that is recognised but not read (MXF, ASF, Ogg with no Opus stream in it, and others) fails with `*videoprobe.UnsupportedFormatError`. `govideo.Codecs()` lists what is usable.

## Codec policy

govideo natively implements only codecs whose patents have expired or that are royalty-free. Patent-pooled codecs (H.264, HEVC, AAC) are used **only through the operating system's own codecs** (VideoToolbox/AudioToolbox on macOS, Media Foundation on Windows). The macOS bindings use [purego](https://github.com/ebitengine/purego) and the Windows ones `syscall`; there is no cgo.

- **If the platform has no codec, govideo has no codec.** Linux has no licensed OS codec, so on Linux govideo will never decode or encode H.264, HEVC or AAC. Only the royalty-free path (WebM/VP8/VP9/AV1/Opus input, AV1 + Opus output) will work there. There will be no OpenH264, ffmpeg or other fallback.
- **Windows:** HEVC decoding needs Microsoft's HEVC Video Extensions; without them an HEVC clip is refused with an error that says so. A HEIC still needs them and the HEIF Image Extensions. "N" editions need the Media Feature Pack.
- **OS codec licences target end-user devices.** Check the OS licence terms before server or cloud use.
- VP9, AV1 and Opus have contested third-party patent claims. See [PATENTS.md](PATENTS.md). You are responsible for your own product's codec licensing.

No FFmpeg/libav code is used. FFmpeg and ffprobe binaries are run only by the tests, as black-box oracles.

## Roadmap

| Phase | Adds |
|---|---|
| 0 (done) | Containers, `videoprobe`, timeline, scaling, stills, LPCM audio mixing, soft captions, codec registry, test oracle |
| 1 (in progress) | Done: macOS and Windows system codecs (H.264, HEVC decode, AAC), H.264 + AAC export, generated segments, AVI input, deinterlacing of H.264, fades, crossfades, pan and zoom on stills, single frames (`Frame`), MP3 in `videoprobe`, audio-only export (`ExportAudio`), a native FLAC encoder, native MP3 and FLAC decoders, HDR to SDR tone mapping, images laid over the video, burned-in captions, HEIC stills, vector code for scaling, blending, colour conversion, tone mapping and audio resampling, native Opus, VP8 and VP9 decoders. To do: hardware encoders on Windows |
| 2 | Native AV1 decoder and encoder, Opus encoder, AV1 + Opus export, Linux end to end |
| 3 | Other codecs in MPEG-TS, interlaced sources in other codecs, AC-3, ProRes via macOS, and other archive formats |
| 4 | SIMD and encoder efficiency |

A JSON project file for describing builds, and a small command line for simple operations, are planned.

## Testing

```
go test ./...
```

Tests that compare against ffprobe or decode exports with ffmpeg skip themselves when those binaries are not installed or lack an encoder a fixture needs, and tests of the system codecs skip where there are none. Since `go test` shows a skipped test as it shows a passing one, this lists them with their reasons:

```
go run ./internal/testreport ./...
```

It takes the arguments of `go test`. With `GOVIDEO_ORACLE_STRICT=1` a test that would skip for want of ffmpeg fails instead; CI sets it on every runner.

Some fixtures are made by an encoder that only some machines have: VideoToolbox's on macOS, and on Windows NVIDIA's (`h264_nvenc`, `hevc_nvenc`), Intel's (`h264_qsv`, `hevc_qsv`) and Media Foundation's own (`h264_mf`). They are skipped where ffmpeg cannot make them, also with `GOVIDEO_ORACLE_STRICT=1`. The NVIDIA encoders of ffmpeg 9.1 need NVIDIA driver 610.00 or later; with an older driver their fixtures are skipped, and the reason given is ffmpeg's message.

The suite has three builds to pass: the one above, the one with `GOEXPERIMENT=simd` (the vector kernels, which are held to the scalar ones bit for bit), and that one with `-tags purego` (which puts the scalar kernels back). This runs all three on the machine at hand, with gofmt and `go vet`, the oracle strict, and a line for each step at the end:

```
go run ./internal/fulltest
```

Run it before merging: a pull request's checks on GitHub are five jobs, each of which tests something no other does (the Go code on Linux, the AVX2 and the NEON kernels, the macOS and the Windows system codecs), so that they are done in minutes. Every platform three ways runs after a merge into `main`, when a pull request changes the workflows, and by hand (`gh workflow run full.yml --ref <branch>`).

A run of ffmpeg or ffprobe that has not ended after a fifth of `go test`'s `-timeout` (two minutes of the usual ten) is killed and made once more.

Test media is generated at test time and never committed, apart from two WebP stills of a few hundred bytes written out in `webp_test.go`.

To check your own footage, point the suite at a folder of media files. Each file is exported with every available profile and the picture is compared with ffmpeg's own decoding of the source:

```
GOVIDEO_TEST_MEDIA=/path/to/videos go test . -run TestRealMedia -v
```

With the variable set, `fulltest` runs this once as its last step.

`TestMeasureH264` (see its comment) encodes the same folder with a range of encoder settings and writes size, PSNR, SSIM and VMAF for each to a CSV file. It is how the encoder defaults were chosen.

The Opus decoder has the test vectors of its standard to pass (RFC 8251; opus-codec.org/testvectors), which are not in the repository. With their folder named, this decodes each one, checks after every packet that the decoder's entropy decoder is in the state the encoder's ended in, and holds the samples to the reference decode beside each vector:

```
GOVIDEO_OPUS_VECTORS=/path/to/opus_newvectors go test ./internal/opus -run TestVectors -v
```

The VP8 decoder has test vectors too (the files `vp80-00-comprehensive-001.ivf` to `018.ivf` and the `.md5` file of each, from github.com/webmproject/vp8-test-vectors). With their folder named, this decodes each one and holds every picture to the checksum of the one the reference decoder gives:

```
GOVIDEO_VP8_VECTORS=/path/to/vp8-test-vectors go test ./internal/vp8 -run TestVectors -v
```

`GOVIDEO_VP8_FILES=/path/to/folder go test ./codec/native -run TestVP8Files -v` compares the pictures of every VP8 file of a folder with ffmpeg's, byte for byte.

The VP9 decoder has the same two (the vectors are the files `vp90-2-*` of the libvpx test data, `storage.googleapis.com/downloads.webmproject.org/test_data/libvpx/`, each with its `.md5` file):

```
GOVIDEO_VP9_VECTORS=/path/to/vectors go test ./internal/vp9 -run TestVectors -v
GOVIDEO_VP9_FILES=/path/to/folder go test ./codec/native -run TestVP9Files -v
```

The folder may instead hold the sub-folders `video/`, `audio/` (files for `AddAudio`; each must work or be refused as a missing codec), `stills/`, and `unsupported/` (files that must be refused with an error naming the codec or format).

## Licence

Apache-2.0. See [LICENSE](LICENSE), [NOTICE](NOTICE) and [PATENTS.md](PATENTS.md).
