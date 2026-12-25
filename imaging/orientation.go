package imaging

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
)

// maxJPEGScans bounds the passes over one JPEG. Encoders write about ten scans for a progressive
// photo, and each scan of a few bytes makes the decoder visit every block of the canvas again.
const maxJPEGScans = 100

const (
	jpegScan  = 0xda
	jpegEnd   = 0xd9
	jpegApp1  = 0xe1
	jpegReset = 0xd0 // The first of eight restart markers.
)

// nextJPEGMarker returns the first marker with a segment at or after p, or the end marker, and the
// position behind it. Like the decoder it ignores stray bytes, "\xff\x00" and restart markers, which
// also steps over the coded data of a scan. The marker is zero when the data ends before one.
func nextJPEGMarker(data []byte, p int) (marker byte, next int) {
	for p < len(data) {
		at := bytes.IndexByte(data[p:], 0xff)
		if at < 0 {
			break
		}
		for p += at; p < len(data) && data[p] == 0xff; {
			p++
		}
		if p == len(data) {
			break
		}
		marker = data[p]
		p++
		if marker > 0x01 && (marker < jpegReset || marker > jpegReset+7) {
			return marker, p
		}
	}
	return 0, len(data)
}

// jpegSegment returns the body of the segment at p and the position behind it.
func jpegSegment(data []byte, p int) (body []byte, next int, ok bool) {
	if len(data)-p < 2 {
		return nil, 0, false
	}
	n := int(binary.BigEndian.Uint16(data[p:]))
	if n < 2 || n > len(data)-p {
		return nil, 0, false
	}
	return data[p+2 : p+n], p + n, true
}

// jpegScans counts the scans that the decoder would run.
func jpegScans(data []byte) (scans int) {
	for p := 2; ; {
		marker, next := nextJPEGMarker(data, p)
		if marker == 0 || marker == jpegEnd {
			return scans
		}
		if marker == jpegScan {
			scans++
		}
		var ok bool
		if _, p, ok = jpegSegment(data, next); !ok {
			return scans
		}
	}
}

func jpegOrientation(data []byte) (uint8, error) {
	for p := 2; ; {
		marker, next := nextJPEGMarker(data, p)
		if marker == jpegScan || marker == jpegEnd {
			return 1, nil
		}
		body, after, ok := jpegSegment(data, next)
		if marker == 0 || !ok {
			return 0, unsupported()
		}
		if marker == jpegApp1 && bytes.HasPrefix(body, []byte("Exif\x00\x00")) {
			return exifOrientation(body)
		}
		p = after
	}
}

func tiffOrder(data []byte) (binary.ByteOrder, uint32, error) {
	if len(data) < 8 {
		return nil, 0, unsupported()
	}
	var order binary.ByteOrder
	switch string(data[:4]) {
	case "II\x2a\x00":
		order = binary.LittleEndian
	case "MM\x00\x2a":
		order = binary.BigEndian
	default:
		return nil, 0, unsupported()
	}
	return order, order.Uint32(data[4:]), nil
}

// Only the first IFD's orientation is read. No thumbnail, GPS pointer, nested
// metadata tree, or attacker-controlled allocation is followed. A value outside
// 1..8 is undefined, which cameras and editors do write, and reads as 1.
func exifOrientation(data []byte) (uint8, error) {
	data = bytes.TrimPrefix(data, []byte("Exif\x00\x00"))
	order, offset, err := tiffOrder(data)
	if err != nil {
		return 0, err
	}
	entries, _, err := tiffIFD(data, order, offset)
	if err != nil {
		return 0, err
	}
	for _, entry := range entries {
		if order.Uint16(entry) != 274 {
			continue
		}
		if order.Uint16(entry[2:]) != 3 || order.Uint32(entry[4:]) != 1 {
			return 0, unsupported()
		}
		n := order.Uint16(entry[8:])
		if n < 1 || n > 8 {
			return 1, nil
		}
		return uint8(n), nil
	}
	return 1, nil
}
func tiffIFD(data []byte, order binary.ByteOrder, offset uint32) ([][]byte, uint32, error) {
	if offset < 8 || uint64(offset)+2 > uint64(len(data)) {
		return nil, 0, unsupported()
	}
	p := int(offset)
	count := int(order.Uint16(data[p:]))
	p += 2
	if count > 2048 || count*12+4 > len(data)-p {
		return nil, 0, unsupported()
	}
	entries := make([][]byte, count)
	for i := range entries {
		entries[i] = data[p+i*12 : p+(i+1)*12]
	}
	return entries, order.Uint32(data[p+count*12:]), nil
}
func tiffScalar(entry []byte, order binary.ByteOrder) (int, error) {
	if order.Uint32(entry[4:]) != 1 {
		return 0, unsupported()
	}
	switch order.Uint16(entry[2:]) {
	case 3:
		return int(order.Uint16(entry[8:])), nil
	case 4:
		return int(order.Uint32(entry[8:])), nil
	default:
		return 0, unsupported()
	}
}
func tiffDetails(data []byte, l Limits, config image.Config) (int, uint8, int64, error) {
	order, offset, err := tiffOrder(data)
	if err != nil {
		return 0, 0, 0, err
	}
	seen := make(map[uint32]bool)
	orientation := uint8(1)
	var pixels, workspace int64
	for offset != 0 {
		if seen[offset] || len(seen) >= l.Frames {
			return 0, 0, 0, limited()
		}
		seen[offset] = true
		entries, next, err := tiffIFD(data, order, offset)
		if err != nil {
			return 0, 0, 0, err
		}
		w, h := 0, 0
		for _, e := range entries {
			switch order.Uint16(e) {
			case 256:
				w, err = tiffScalar(e, order)
			case 257:
				h, err = tiffScalar(e, order)
			case 274:
				if len(seen) == 1 {
					var o int
					o, err = tiffScalar(e, order)
					if o >= 1 && o <= 8 {
						orientation = uint8(o)
					}
				}
			}
			if err != nil {
				return 0, 0, 0, err
			}
		}
		if err := l.dimensions(w, h); err != nil {
			return 0, 0, 0, err
		}
		pagePixels := int64(w) * int64(h)
		if len(seen) == 1 {
			workspace, err = tiffDecodeWorkspace(data, order, entries, config)
			if err != nil {
				return 0, 0, 0, err
			}
		}
		pixels += pagePixels
		if pixels > l.Pixels {
			return 0, 0, 0, limited()
		}
		offset = next
	}
	if len(seen) == 0 {
		return 0, 0, 0, unsupported()
	}
	return len(seen), orientation, workspace, nil
}

// tiffDecodeOverhead allows for decompressor and directory bookkeeping.
const tiffDecodeOverhead = 64 << 10

// tiffDecodeWorkspace counts the canvas, raw source buffer growth, and the
// decoder's two uint arrays for strip or tile tables.
func tiffDecodeWorkspace(data []byte, order binary.ByteOrder, entries [][]byte, config image.Config) (int64, error) {
	width, height := int64(config.Width), int64(config.Height)
	bitsPerPixel := int64(1) // TIFF defaults to one bit per sample.
	stripHeight, tileWidth, tileHeight := height, int64(0), int64(0)
	for _, entry := range entries {
		tag := order.Uint16(entry)
		switch tag {
		case 258, 278, 322, 323:
			n, err := tiffFirstValue(data, order, entry)
			if err != nil {
				return 0, err
			}
			switch tag {
			case 258:
				// DecodeConfig has already checked the sample count and depth.
				bitsPerPixel = n * int64(order.Uint32(entry[4:]))
			case 278:
				if n > 0 {
					stripHeight = min(n, height)
				}
			case 322:
				tileWidth = n
			case 323:
				tileHeight = n
			}
		}
	}
	canvasBytes := int64(4)
	switch config.ColorModel {
	case color.GrayModel:
		canvasBytes = 1
	case color.Gray16Model:
		canvasBytes = 2
	case color.RGBA64Model, color.NRGBA64Model:
		canvasBytes = 8
	default:
		if _, paletted := config.ColorModel.(color.Palette); paletted {
			canvasBytes = 1
		}
	}
	blocks := (height + stripHeight - 1) / stripHeight
	rawBytes := ((width*bitsPerPixel + 7) / 8) * height
	if tileWidth > 0 {
		if tileHeight <= 0 || tileWidth > max(width+16, 1024) || tileHeight > max(height+16, 1024) {
			return 0, unsupported()
		}
		blocks = ((width + tileWidth - 1) / tileWidth) * ((height + tileHeight - 1) / tileHeight)
		// A padded tile can be larger than a small decoded canvas.
		rawBytes = max(rawBytes, ((tileWidth*bitsPerPixel+7)/8)*tileHeight)
	}
	// Strip inflation can briefly hold the old buffer and its doubled allocation.
	return canvasBytes*width*height + 3*rawBytes + 16*blocks + tiffDecodeOverhead, nil
}

func tiffFirstValue(data []byte, order binary.ByteOrder, entry []byte) (int64, error) {
	var size int
	switch order.Uint16(entry[2:]) {
	case 1:
		size = 1
	case 3:
		size = 2
	case 4:
		size = 4
	default:
		return 0, unsupported()
	}
	count := uint64(order.Uint32(entry[4:]))
	if count == 0 {
		return 0, unsupported()
	}
	value := entry[8:]
	if count*uint64(size) > uint64(len(value)) {
		offset := uint64(order.Uint32(value))
		if offset+uint64(size) > uint64(len(data)) {
			return 0, unsupported()
		}
		value = data[offset:]
	}
	switch size {
	case 1:
		return int64(value[0]), nil
	case 2:
		return int64(order.Uint16(value)), nil
	default:
		return int64(order.Uint32(value)), nil
	}
}
