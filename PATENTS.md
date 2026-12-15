# Patent notice

govideo implements only codecs whose known patents have expired or that are offered royalty-free (MPEG-2 Video, MPEG-4 Part 2, Motion JPEG, MP3, AC-3, LPCM, FLAC, Vorbis, ALAC, VP8, VP9, AV1, Opus). Third parties have asserted patent claims against VP9, AV1 and Opus through patent pools and litigation; the project's authors make no representation that any codec is free of third-party patents.

govideo does **not** contain implementations of H.264/AVC, H.265/HEVC or AAC. When available, it calls the codecs provided and licensed by the operating system (Apple VideoToolbox/AudioToolbox, Microsoft Media Foundation). Use of those codecs is governed by your operating-system licence.

You are responsible for any patent licences your product requires. This notice is not legal advice.

## What is in this version

Of the codecs listed above, this version implements Motion JPEG (through the Go standard library), LPCM, an MP3 decoder, a FLAC encoder and decoder, an Opus decoder, a VP8 decoder and a VP9 decoder (profile 0). The Opus decoder is adapted from the reference implementation of RFC 6716; the royalty-free patent licences that Xiph.Org, Microsoft and Broadcom grant for Opus are named in [NOTICE](NOTICE), and the claims third parties make against Opus are the ones this notice speaks of above. The VP8 decoder is adapted from the reference decoder printed in RFC 6386, which comes with a patent grant from Google for that implementation; its text is in [NOTICE](NOTICE). By its words it does not include claims that would be infringed only as a consequence of further modification of that implementation; what that means for a decoder adapted from it is for you to judge. The VP9 decoder is written from the published VP9 bitstream specification and from no other implementation; no patent grant is claimed for it here, and the claims third parties make against VP9 are the ones this notice speaks of above. The `videoprobe` package additionally parses the *configuration headers* of H.264, HEVC, AV1 and AAC to report stream metadata. That is metadata parsing only: no audio or video of those formats is decoded or encoded.
