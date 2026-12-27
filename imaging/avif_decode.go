package imaging

import (
	"bytes"
	"image"

	"github.com/gen2brain/gav1d/av1"
	"github.com/gen2brain/gav1d/avif"
)

func decodeAVIF(data []byte, container *avifContainer) (image.Image, error) {
	if container.track != nil {
		sequence, err := decodeAVIFSequence(data, container)
		if err != nil {
			return nil, err
		}
		return sequence.frames[0], nil
	}
	limit := container.maxFramePixels
	if container.maxGridPixels > limit {
		// The codec has one limit for a coded tile and for the image that a grid assembles.
		if err := container.checkCodedFrames(); err != nil {
			return nil, err
		}
		limit = container.maxGridPixels
	}
	return avif.Decode(bytes.NewReader(data), avif.Options{FrameSizeLimit: int(limit)})
}

// checkCodedFrames refuses a coded frame that is larger than the workspace was admitted for.
// The codec reads the headers itself, so both passes see the same sizes; it decodes no pixels.
func (c *avifContainer) checkCodedFrames() error {
	for _, item := range c.coded {
		decoder := av1.Decoder{FrameSizeLimit: int(c.maxFramePixels), Accel: avifHeadersOnly{}}
		if point := c.property(item, "a1op"); len(point) > 0 {
			decoder.OperatingPoint = int(point[0])
		}
		if _, err := decoder.DecodeOBUs(bytes.Join(item.parts, nil)); err != nil {
			return err
		}
	}
	return nil
}

// avifHeadersOnly takes the place of the codec's pixel decoder and does nothing.
type avifHeadersOnly struct{}

// NewSurface returns an empty stand-in and allocates no frame.
func (avifHeadersOnly) NewSurface(av1.AccelFormat) (any, error) { return struct{}{}, nil }

// FreeSurface does nothing.
func (avifHeadersOnly) FreeSurface(any) {}

// Decode leaves the frame undecoded.
func (avifHeadersOnly) Decode(*av1.AccelFrame) error { return nil }

func decodeAVIFSequence(data []byte, container *avifContainer) (imageSequence, error) {
	if container == nil || container.track == nil {
		return imageSequence{}, unsupported()
	}
	track := container.track
	plays, err := track.plays()
	if err != nil {
		return imageSequence{}, err
	}
	decoded, err := avif.DecodeAll(bytes.NewReader(data), avif.Options{FrameSizeLimit: int(container.maxFramePixels)})
	if err != nil {
		return imageSequence{}, invalid("invalid AVIF animation")
	}
	// DecodeAll falls back to the primary still image on a sequence error.
	// Require the exact inspected timeline, including positive delays for a
	// one-frame sequence, so that fallback never becomes successful processing.
	if len(decoded.Image) != len(track.samples) || len(decoded.Delay) != len(track.samples) {
		return imageSequence{}, invalid("decoded AVIF sequence differs from its header")
	}
	decodedPlays := uint32(0)
	if decoded.LoopCount < 0 {
		decodedPlays = 1
	} else if decoded.LoopCount > 0 {
		decodedPlays = uint32(decoded.LoopCount) + 1
	}
	if decodedPlays != plays {
		return imageSequence{}, invalid("decoded AVIF loop count differs from its header")
	}
	sequence := imageSequence{frames: decoded.Image, plays: plays}
	for i, img := range decoded.Image {
		if img == nil || img.Bounds().Dx() != track.width || img.Bounds().Dy() != track.height || decoded.Delay[i] != float64(track.deltas[i])/float64(track.timescale) {
			return imageSequence{}, invalid("decoded AVIF frame differs from its header")
		}
		sequence.delays = append(sequence.delays, frameDelay{track.deltas[i], track.timescale})
	}
	return sequence, nil
}
