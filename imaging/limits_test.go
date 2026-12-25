package imaging

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
	"golang.org/x/image/tiff"
)

func TestFillRejectsOversizedIntermediateEvenWhenFinalCanvasFits(t *testing.T) {
	config := DefaultConfig()
	config.Limits.Width = 64
	config.Limits.Height = 64
	config.Limits.Pixels = 4096
	engine := testEngine(t, config)
	if _, err := engine.ProcessBytes(t.Context(), pngInput(t, 40, 1), NewPlan().Fill(2, 2, true)); err == nil {
		t.Fatal("fill exceeded admitted intermediate width")
	}
}

// jpegWithDimensions encodes a small baseline JPEG and rewrites its SOF0
// dimensions, so header-level admission sees a large photo without pixels.
func jpegWithDimensions(t *testing.T, width, height int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewYCbCr(image.Rect(0, 0, 16, 16), image.YCbCrSubsampleRatio420), nil); err != nil {
		t.Fatal(err)
	}
	data := b.Bytes()
	at := bytes.Index(data, []byte{0xff, 0xc0})
	if at < 0 {
		t.Fatal("baseline JPEG has no SOF0 marker")
	}
	binary.BigEndian.PutUint16(data[at+5:], uint16(height))
	binary.BigEndian.PutUint16(data[at+7:], uint16(width))
	return data
}

// progressiveJPEG builds a gray square whose scans each hold a few bytes that say "every block is
// unchanged", the cheapest scan a file can contain. comment is stored before the scans.
func progressiveJPEG(side, scans int, comment []byte) []byte {
	var b bytes.Buffer
	segment := func(marker byte, body []byte) {
		b.Write([]byte{0xff, marker})
		_ = binary.Write(&b, binary.BigEndian, uint16(len(body)+2))
		b.Write(body)
	}
	b.Write([]byte{0xff, 0xd8})
	if comment != nil {
		segment(0xfe, comment)
	}
	segment(0xdb, append([]byte{0}, bytes.Repeat([]byte{1}, 64)...))
	segment(0xc2, []byte{8, byte(side >> 8), byte(side), byte(side >> 8), byte(side), 1, 1, 0x11, 0})
	// One code of one bit: 0xe0 ends the band in this block and in the 2^14 + n blocks after it.
	segment(0xc4, append(append([]byte{0x10, 1}, make([]byte, 15)...), 0xe0))
	blocks := ((side + 7) / 8) * ((side + 7) / 8)
	var bits strings.Builder
	for range (blocks + 32766) / 32767 {
		bits.WriteString("0" + strings.Repeat("1", 14))
	}
	for bits.Len()%8 != 0 {
		bits.WriteByte('1')
	}
	var coded []byte
	for at := 0; at < bits.Len(); at += 8 {
		n, err := strconv.ParseUint(bits.String()[at:at+8], 2, 8)
		if err != nil {
			panic(err)
		}
		coded = append(coded, byte(n))
		if n == 0xff {
			coded = append(coded, 0)
		}
	}
	for range scans {
		segment(jpegScan, []byte{1, 1, 0, 1, 1, 0})
		b.Write(coded)
	}
	b.Write([]byte{0xff, jpegEnd})
	return b.Bytes()
}

// A scan of 44 bytes makes the decoder visit every block of a canvas of 25 million pixels, so a
// file of a few kilobytes could keep the engine busy for seconds.
func TestJPEGScansAreBounded(t *testing.T) {
	limits := DefaultLimits()
	markers := bytes.Repeat([]byte{0xff, jpegScan}, 200)
	for name, test := range map[string]struct {
		data []byte
		ok   bool
	}{
		"most scans":                  {progressiveJPEG(200, maxJPEGScans, nil), true},
		"one more":                    {progressiveJPEG(200, maxJPEGScans+1, nil), false},
		"marker bytes in a comment":   {progressiveJPEG(200, 10, markers), true},
		"too many after stray bytes":  {append(append([]byte{0xff, 0xd8, 0xff, 0xff}, 0xfe, 0, 2, 7, 0xff, 0, 0xff, jpegReset), progressiveJPEG(200, maxJPEGScans+1, nil)[2:]...), false},
		"large canvas, too many":      {progressiveJPEG(5000, 1000, nil), false},
		"large canvas, ordinary file": {progressiveJPEG(5000, 10, nil), true},
	} {
		info, err := Inspect(test.data, limits)
		if test.ok && (err != nil || info.Format != JPEG) {
			t.Errorf("%s: refused: %v", name, err)
		}
		if !test.ok && (!errors.Is(err, fault.Invalid) || !strings.HasSuffix(err.Error(), limited().Error())) {
			t.Errorf("%s: accepted: %v", name, err)
		}
		if !strings.HasPrefix(name, "large") {
			if _, err := jpeg.Decode(bytes.NewReader(test.data)); err != nil {
				t.Errorf("%s: the decoder reads the file differently: %v", name, err)
			}
		}
	}
}

func TestDefaultLimitsAdmitAdvertisedPixelBudget(t *testing.T) {
	limits := DefaultLimits()
	// 25 MP at the advertised Pixels limit, in the most expensive decoder.
	info, err := Inspect(jpegWithDimensions(t, 5000, 5000), limits)
	if err != nil || info.Width != 5000 || info.Height != 5000 {
		t.Fatal("default limits reject the advertised pixel budget", err)
	}
	input := int64(len(jpegWithDimensions(t, 5000, 5000)))
	for _, format := range []Format{JPEG, PNG, WebP, GIF, TIFF, BMP} {
		large := Info{Format: format, Width: 5000, Height: 5000, Images: 1, Orientation: 6}
		for _, plan := range []Plan{NewPlan().Format(JPEG), NewPlan().Fit(1024, 1024, false).Format(WebP), NewPlan().Rotate(Rotate90).Grayscale().Brightness(10).Format(PNG), NewPlan().Blur(2).Background(color.NRGBA{A: 255}).Format(JPEG), NewPlan().Format(AVIF)} {
			if err := limits.admit(input, int64(large.Width)*int64(large.Height)*format.decodePeakBytes()); err != nil {
				t.Fatal("default limits reject decoding the advertised pixel budget", format)
			}
			if _, err := plan.admit(t.Context(), inspection{Info: large}, plan.output, input, limits, PortableBackend); err != nil {
				t.Fatal("default limits reject a 25 MP pipeline", format, plan.output, err)
			}
		}
	}
	// The pure-Go lossless WebP encoder reserves 128 bytes per pixel plus fixed workspace, so a
	// full-size 25 MP WebP re-encode exceeds the default budget (documented).
	full := Info{Format: JPEG, Width: 5000, Height: 5000, Images: 1, Orientation: 1}
	if _, err := NewPlan().Format(WebP).admit(t.Context(), inspection{Info: full}, WebP, input, limits, PortableBackend); err == nil {
		t.Fatal("full-size lossless WebP encoding was admitted beyond its measured cost")
	}
	over := jpegWithDimensions(t, 5001, 5000)
	if _, err := Inspect(over, limits); err == nil {
		t.Fatal("pixel limit ignored")
	}
}

func TestTwelveMegapixelPhotoIsProcessedWithDefaults(t *testing.T) {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewYCbCr(image.Rect(0, 0, 4000, 3000), image.YCbCrSubsampleRatio420), &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	result, err := testEngine(t, DefaultConfig()).ProcessBytes(t.Context(), b.Bytes(), NewPlan().Fit(1024, 1024, false).Format(JPEG))
	if err != nil || result.Info().Width != 1024 || result.Info().Height != 768 {
		t.Fatal("ordinary phone photo rejected", err)
	}
}

func TestThinImageResamplingAndBlurIncludeWeightsAndRows(t *testing.T) {
	config := DefaultConfig()
	config.Limits.WorkingBytes = 32 << 10
	config.Limits.OutputBytes = 2048
	e := testEngine(t, config)
	input := pngInput(t, 1, 1000)
	// Pixel canvases fit this budget, but Lanczos weights and blur's float32
	// rows do not. Nearest-neighbor needs neither and remains available.
	for _, plan := range []Plan{NewPlan().Resize(1, 999), NewPlan().Blur(1)} {
		if result, err := e.ProcessBytes(t.Context(), input, plan); err == nil || result.Size() != 0 {
			t.Fatal("thin-image filter escaped its workspace budget")
		}
	}
	if _, err := e.ProcessBytes(t.Context(), input, NewPlan().Resize(1, 999).Resampling(NearestNeighbor)); err != nil {
		t.Fatal("bounded nearest-neighbor processing rejected", err)
	}
}

// A four-channel, 16-bit Deflate strip can grow to twice its raw size
// while the decoded canvas is live.
func TestSixteenBitDeflateTIFFStripIsAdmittedAtItsLivePeak(t *testing.T) {
	const side = 1024
	img := image.NewNRGBA64(image.Rect(0, 0, side, side))
	var b bytes.Buffer
	if err := tiff.Encode(&b, img, &tiff.Options{Compression: tiff.Deflate}); err != nil {
		t.Fatal(err)
	}
	config := DefaultConfig()
	config.Backend = PortableBackend
	config.Limits.OutputBytes = 1 << 20
	budget := int64(b.Len()) + side*side*(8+3*8) + 16 + tiffDecodeOverhead
	plan := NewPlan().Crop(0, 0, 1, 1).Format(PNG)
	config.Limits.WorkingBytes = budget - 1
	if result, err := testEngine(t, config).ProcessBytes(t.Context(), b.Bytes(), plan); err == nil || !strings.Contains(err.Error(), "image exceeds configured resource limits") || result.Size() != 0 {
		t.Fatalf("expected a workspace refusal below %d bytes: %v", budget, err)
	}
	config.Limits.WorkingBytes = budget
	result, err := testEngine(t, config).ProcessBytes(t.Context(), b.Bytes(), plan)
	if err != nil || result.Size() == 0 || result.Info().Width != 1 || result.Info().Height != 1 {
		t.Fatalf("expected a decoded and cropped image at %d bytes: %v", budget, err)
	}
}

// imaging.md: WorkingBytes is "the retained encoded input plus the live pixel
// buffers of that phase". The pinned decoder inflates the strip through a
// bytes.Buffer that doubles (8 MiB -> 16 MiB here) while the old buffer is still
// live, so the canvas, the old buffer and the new buffer are live together.
func TestSixteenBitDeflateTIFFAdmissionCountsBufferGrowthPeak(t *testing.T) {
	const side = 1024
	img := image.NewNRGBA64(image.Rect(0, 0, side, side))
	var b bytes.Buffer
	if err := tiff.Encode(&b, img, &tiff.Options{Compression: tiff.Deflate}); err != nil {
		t.Fatal(err)
	}
	const raw, canvas = side * side * 8, side * side * 8
	config := DefaultConfig()
	config.Backend = PortableBackend
	config.Limits.OutputBytes = 1 << 20
	// Live at the growth step: canvas + old buffer (raw) + new buffer (2*raw).
	livePeak := int64(b.Len()) + canvas + 3*raw
	config.Limits.WorkingBytes = livePeak - 1
	plan := NewPlan().Crop(0, 0, 1, 1).Format(PNG)
	if result, err := testEngine(t, config).ProcessBytes(t.Context(), b.Bytes(), plan); err == nil || result.Size() != 0 {
		t.Errorf("admitted a decode whose simultaneous buffers need %d bytes under a %d byte budget", livePeak, livePeak-1)
	}
}

// tiff16Deflate builds one RGB strip or an RGBA tile table. The tiles all
// reference the same compressed zero block, so the fixture stays small.
func tiff16Deflate(t *testing.T, side, tile, samples int) []byte {
	t.Helper()
	type field struct {
		tag, kind    uint16
		count, value uint32
	}
	short := func(tag uint16, n uint16) field { return field{tag, 3, 1, uint32(n)} }
	long := func(tag uint16, n int) field { return field{tag, 4, 1, uint32(n)} }
	entries := []field{
		long(256, side), long(257, side), {258, 3, uint32(samples), 0},
		short(259, 8), short(262, 2), short(277, uint16(samples)),
	}
	blockSide, blocks := side, 1
	tagOffset, tagSize := uint16(273), uint16(279)
	if tile == 0 {
		entries = append(entries, long(278, side))
	} else {
		blockSide, blocks = tile, (side/tile)*(side/tile)
		tagOffset, tagSize = 324, 325
		entries = append(entries, long(322, tile), long(323, tile))
	}
	if samples == 4 {
		entries = append(entries, short(338, 2))
	}
	var packed bytes.Buffer
	z := zlib.NewWriter(&packed)
	if _, err := z.Write(make([]byte, blockSide*blockSide*samples*2)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}

	bitsOffset := 8 + 2 + (len(entries)+2)*12 + 4
	entries[2].value = uint32(bitsOffset)
	blockOffset := bitsOffset + samples*2
	if blocks == 1 {
		entries = append(entries, long(tagOffset, blockOffset), long(tagSize, packed.Len()))
	} else {
		entries = append(entries, field{tagOffset, 4, uint32(blocks), uint32(blockOffset)},
			field{tagSize, 4, uint32(blocks), uint32(blockOffset + 4*blocks)})
		blockOffset += 8 * blocks
	}
	slices.SortFunc(entries, func(a, b field) int { return int(a.tag) - int(b.tag) })
	order := binary.LittleEndian
	data := []byte("II\x2a\x00")
	data = order.AppendUint32(data, 8)
	data = order.AppendUint16(data, uint16(len(entries)))
	for _, entry := range entries {
		data = order.AppendUint16(data, entry.tag)
		data = order.AppendUint16(data, entry.kind)
		data = order.AppendUint32(data, entry.count)
		data = order.AppendUint32(data, entry.value)
	}
	data = order.AppendUint32(data, 0)
	for range samples {
		data = order.AppendUint16(data, 16)
	}
	if blocks > 1 {
		for range blocks {
			data = order.AppendUint32(data, uint32(blockOffset))
		}
		for range blocks {
			data = order.AppendUint32(data, uint32(packed.Len()))
		}
	}
	return append(data, packed.Bytes()...)
}

func TestPortableTIFFWorkspaceIncludesSourcePixelsAndBlockTables(t *testing.T) {
	for _, test := range []struct {
		name                        string
		side, tile, samples, blocks int
	}{
		{"16-bit RGB strip", 1024, 0, 3, 1},
		{"16-bit RGBA tiles", 4096, 16, 4, 65536},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := tiff16Deflate(t, test.side, test.tile, test.samples)
			limits := DefaultLimits()
			// The portable codec decodes both formats to an 8-byte canvas.
			budget := int64(len(input)) + int64(test.side)*int64(test.side)*int64(8+6*test.samples) + 16*int64(test.blocks) + tiffDecodeOverhead
			limits.WorkingBytes = budget - 1
			if _, err := Inspect(input, limits); err == nil || !strings.Contains(err.Error(), "image exceeds configured resource limits") {
				t.Fatalf("expected workspace refusal: %v", err)
			}
			limits.WorkingBytes = budget
			if info, err := Inspect(input, limits); err != nil || info.Format != TIFF {
				t.Fatalf("expected admission at the full workspace budget: %+v, %v", info, err)
			}
		})
	}
}
