package server

import (
	"slices"
	"strings"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"

	"github.com/kevmo314/urdp/internal/encoder"
)

// videoCodec describes how a codec is negotiated and packetized.
type videoCodec struct {
	codec     encoder.Codec
	mime      string
	pt        webrtc.PayloadType
	fmtp      string
	payloader func() rtp.Payloader
}

var videoCodecs = []videoCodec{
	{encoder.H264, webrtc.MimeTypeH264, 102, "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
		func() rtp.Payloader { return &codecs.H264Payloader{} }},
	{encoder.H265, webrtc.MimeTypeH265, 116, "",
		func() rtp.Payloader { return &codecs.H265Payloader{} }},
	{encoder.AV1, webrtc.MimeTypeAV1, 45, "",
		func() rtp.Payloader { return &codecs.AV1Payloader{} }},
	{encoder.VP9, webrtc.MimeTypeVP9, 98, "profile-id=0",
		func() rtp.Payloader { return &codecs.VP9Payloader{} }},
	// VP8 is also how browsers send the viewer's webcam.
	{encoder.VP8, webrtc.MimeTypeVP8, 96, "",
		func() rtp.Payloader { return &codecs.VP8Payloader{EnablePictureID: true} }},
}

func lookupCodec(c encoder.Codec) videoCodec {
	for _, v := range videoCodecs {
		if v.codec == c {
			return v
		}
	}
	return videoCodecs[0]
}

// DefaultCodecs is the server's preference when the viewer doesn't ask for
// a codec: H.264 first, as every browser decodes it in hardware with the
// least latency.
var DefaultCodecs = []encoder.Codec{encoder.H264, encoder.H265, encoder.AV1, encoder.VP9, encoder.VP8}

// A WebRTC Main 10 HEVC or profile 2 VP9 offer is explicit. AV1
// profile 0 alone doesn't establish 10-bit decoding capability.
func offeredVideoCodecs(sdp string) []string {
	var pts []string
	names, profiles := map[string]string{}, map[string]string{}
	inVideo := false
	for line := range strings.SplitSeq(sdp, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "m=") {
			if inVideo {
				break
			}
			inVideo = strings.HasPrefix(line, "m=video ")
			if inVideo {
				fields := strings.Fields(line)
				if len(fields) > 3 && fields[1] != "0" {
					pts = fields[3:]
				}
			}
			continue
		}
		if !inVideo {
			continue
		}
		attr, val, _ := strings.Cut(line, " ")
		kind, pt, _ := strings.Cut(attr, ":")
		switch kind {
		case "a=rtpmap":
			name, _, _ := strings.Cut(val, "/")
			names[pt] = strings.ToUpper(name)
		case "a=fmtp":
			for param := range strings.SplitSeq(val, ";") {
				k, v, _ := strings.Cut(param, "=")
				if strings.EqualFold(strings.TrimSpace(k), "profile-id") {
					profiles[pt] = strings.TrimSpace(v)
				}
			}
		}
	}
	var out []string
	for _, pt := range pts {
		name, profile := names[pt], profiles[pt]
		if name == "VP9" || name == "H265" {
			base := "0"
			if name == "H265" {
				base = "1"
			}
			if profile == "2" {
				name += "-10"
			} else if profile != "" && profile != base {
				continue
			}
		}
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}

type videoFormat struct {
	codec encoder.Codec
	ten   bool
	full  bool
}

func (f videoFormat) name() string {
	if f.full {
		if f.ten {
			return "AV1-444-10"
		}
		return "AV1-444"
	}
	if f.ten {
		return string(f.codec) + "-10"
	}
	return string(f.codec)
}

func (f videoFormat) rtp() videoCodec {
	v := lookupCodec(f.codec)
	if f.ten && (f.codec == encoder.VP9 || f.codec == encoder.H265) {
		v.fmtp = "profile-id=2"
	}
	return v
}

// Preserve the requested codec and the configured preference order.
// Within each codec, prefer the most precise mutually supported format.
func (s *Server) selectVideo(requested string, offered []string, link, allowTen bool) videoFormat {
	prefs := s.cfg.Codecs
	if link {
		prefs = append([]encoder.Codec{encoder.VP9}, prefs...)
	}
	if c, err := encoder.ParseCodec(requested); err == nil {
		prefs = append([]encoder.Codec{c}, prefs...)
	}
	opts := s.cfg.Encoder
	opts.TenBit = false
	eight := encoder.Codecs(opts)
	opts.TenBit = true
	ten := encoder.Codecs(opts)
	for _, c := range prefs {
		if link && c == encoder.AV1 {
			opts.FullChroma = true
			for _, depth := range []bool{true, false} {
				f := videoFormat{codec: c, ten: depth, full: true}
				opts.TenBit = depth
				if slices.Contains(offered, f.name()) && slices.Contains(encoder.Codecs(opts), c) {
					return f
				}
			}
		}
		if allowTen && slices.Contains(ten, c) && slices.Contains(offered, string(c)+"-10") {
			return videoFormat{codec: c, ten: true}
		}
		if slices.Contains(eight, c) && slices.Contains(offered, string(c)) {
			return videoFormat{codec: c}
		}
	}
	return videoFormat{}
}
