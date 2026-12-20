package imagex

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"time"
)

// Meta is what the EXIF of an image says; zero values when it says nothing.
type Meta struct {
	Orientation int `json:"orientation,omitempty"` // 1–8; 0: none
	// TakenAt: DateTimeOriginal (else DateTime) with OffsetTimeOriginal; without the offset the
	// camera's clock is read as UTC (TakenZone false).
	TakenAt      time.Time `json:"taken_at,omitzero"`
	TakenZone    bool      `json:"taken_zone,omitempty"`
	Make         string    `json:"make,omitempty"`
	Model        string    `json:"model,omitempty"`
	Lens         string    `json:"lens,omitempty"`
	Software     string    `json:"software,omitempty"`
	FNumber      float64   `json:"f_number,omitempty"`
	ExposureTime string    `json:"exposure_time,omitempty"` // "1/250", "2"
	ISO          int       `json:"iso,omitempty"`
	FocalLength  float64   `json:"focal_length,omitempty"` // mm
	GPS          *GPS      `json:"gps,omitempty"`
}

// GPS position in degrees (south and west negative), Altitude in metres when known.
type GPS struct {
	Lat      float64  `json:"lat"`
	Lon      float64  `json:"lon"`
	Altitude *float64 `json:"altitude,omitempty"`
}

// Camera is "Make Model" without the make repeated in the model ("Apple iPhone 15").
func (m Meta) Camera() string {
	if m.Make == "" || strings.HasPrefix(strings.ToLower(m.Model), strings.ToLower(m.Make)) {
		return m.Model
	}
	return strings.TrimSpace(m.Make + " " + m.Model)
}

// ReadMeta reads the EXIF of a JPEG (APP1), a PNG (eXIf) or a WebP (EXIF chunk); a missing or
// broken EXIF gives what could be read.
func ReadMeta(data []byte) Meta {
	tiff := exifBlock(data)
	if tiff == nil {
		return Meta{}
	}
	return parseTIFF(tiff)
}

func exifBlock(data []byte) []byte {
	switch {
	case len(data) > 4 && data[0] == 0xFF && data[1] == 0xD8:
		for i := 2; i+4 <= len(data); {
			if data[i] != 0xFF {
				return nil
			}
			marker := data[i+1]
			if marker == 0xD8 || marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
				i += 2
				continue
			}
			if marker == 0xDA || marker == 0xD9 { // the image data: no EXIF after it
				return nil
			}
			size := int(binary.BigEndian.Uint16(data[i+2:]))
			if size < 2 || i+2+size > len(data) {
				return nil
			}
			seg := data[i+4 : i+2+size]
			if marker == 0xE1 && bytes.HasPrefix(seg, []byte("Exif\x00\x00")) {
				return seg[6:]
			}
			i += 2 + size
		}
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		for i := 8; i+12 <= len(data); {
			n := int(binary.BigEndian.Uint32(data[i:]))
			typ := string(data[i+4 : i+8])
			if n < 0 || i+12+n > len(data) {
				return nil
			}
			if typ == "eXIf" {
				return data[i+8 : i+8+n]
			}
			if typ == "IDAT" || typ == "IEND" {
				return nil
			}
			i += 12 + n
		}
	case len(data) > 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		for i := 12; i+8 <= len(data); {
			n := int(binary.LittleEndian.Uint32(data[i+4:]))
			if n < 0 || i+8+n > len(data) {
				return nil
			}
			if string(data[i:i+4]) == "EXIF" {
				return bytes.TrimPrefix(data[i+8:i+8+n], []byte("Exif\x00\x00"))
			}
			i += 8 + n + n%2
		}
	}
	return nil
}

type tiffReader struct {
	b     []byte
	order binary.ByteOrder
}

type entry struct {
	typ   uint16
	count uint32
	value []byte
}

var typeSize = map[uint16]int{1: 1, 2: 1, 3: 2, 4: 4, 5: 8, 7: 1, 9: 4, 10: 8}

// ifd reads the entries of the directory at off (nil when broken).
func (t tiffReader) ifd(off int) map[uint16]entry {
	if off < 8 || off+2 > len(t.b) {
		return nil
	}
	n := int(t.order.Uint16(t.b[off:]))
	out := map[uint16]entry{}
	for i := 0; i < n && i < 500; i++ {
		e := off + 2 + i*12
		if e+12 > len(t.b) {
			break
		}
		typ := t.order.Uint16(t.b[e+2:])
		count := t.order.Uint32(t.b[e+4:])
		size, ok := typeSize[typ]
		if !ok || count > 1<<16 {
			continue
		}
		total := size * int(count)
		var v []byte
		if total <= 4 {
			v = t.b[e+8 : e+8+total]
		} else {
			p := int(t.order.Uint32(t.b[e+8:]))
			if p < 0 || p+total > len(t.b) {
				continue
			}
			v = t.b[p : p+total]
		}
		out[t.order.Uint16(t.b[e:])] = entry{typ, count, v}
	}
	return out
}

func (t tiffReader) str(e entry) string {
	if e.typ != 2 && e.typ != 7 {
		return ""
	}
	s := string(bytes.TrimRight(e.value, "\x00 "))
	if i := strings.IndexByte(s, 0); i >= 0 {
		s = s[:i]
	}
	return strings.ToValidUTF8(strings.TrimSpace(s), "")
}

func (t tiffReader) uint(e entry) (uint32, bool) {
	switch {
	case e.typ == 3 && len(e.value) >= 2:
		return uint32(t.order.Uint16(e.value)), true
	case e.typ == 4 && len(e.value) >= 4:
		return t.order.Uint32(e.value), true
	case e.typ == 1 && len(e.value) >= 1:
		return uint32(e.value[0]), true
	}
	return 0, false
}

// rationals of an entry (RATIONAL or SRATIONAL).
func (t tiffReader) rationals(e entry) [][2]int64 {
	if e.typ != 5 && e.typ != 10 {
		return nil
	}
	var out [][2]int64
	for i := 0; i+8 <= len(e.value); i += 8 {
		n, d := t.order.Uint32(e.value[i:]), t.order.Uint32(e.value[i+4:])
		if e.typ == 10 {
			out = append(out, [2]int64{int64(int32(n)), int64(int32(d))})
		} else {
			out = append(out, [2]int64{int64(n), int64(d)})
		}
	}
	return out
}

func (t tiffReader) float(e entry) float64 {
	r := t.rationals(e)
	if len(r) == 0 || r[0][1] == 0 {
		return 0
	}
	return float64(r[0][0]) / float64(r[0][1])
}

func parseTIFF(b []byte) (m Meta) {
	defer func() {
		if recover() != nil { // a broken EXIF never fails an upload
			m = Meta{}
		}
	}()
	if len(b) < 8 {
		return m
	}
	t := tiffReader{b: b}
	switch string(b[:2]) {
	case "II":
		t.order = binary.LittleEndian
	case "MM":
		t.order = binary.BigEndian
	default:
		return m
	}
	ifd0 := t.ifd(int(t.order.Uint32(b[4:])))
	if ifd0 == nil {
		return m
	}
	if v, ok := t.uint(ifd0[0x0112]); ok && v >= 1 && v <= 8 {
		m.Orientation = int(v)
	}
	m.Make, m.Model, m.Software = t.str(ifd0[0x010F]), t.str(ifd0[0x0110]), t.str(ifd0[0x0131])
	taken, offset := t.str(ifd0[0x0132]), ""
	if p, ok := t.uint(ifd0[0x8769]); ok {
		ex := t.ifd(int(p))
		if s := t.str(ex[0x9003]); s != "" {
			taken, offset = s, t.str(ex[0x9011])
		}
		m.Lens = t.str(ex[0xA434])
		m.FNumber = round(t.float(ex[0x829D]), 1)
		m.FocalLength = round(t.float(ex[0x920A]), 1)
		if v, ok := t.uint(ex[0x8827]); ok {
			m.ISO = int(v)
		}
		if r := t.rationals(ex[0x829A]); len(r) > 0 && r[0][1] > 0 && r[0][0] > 0 {
			n, d := r[0][0], r[0][1]
			switch {
			case n%d == 0:
				m.ExposureTime = fmt.Sprint(n / d)
			case n < d:
				m.ExposureTime = fmt.Sprintf("1/%d", int64(math.Round(float64(d)/float64(n))))
			default:
				m.ExposureTime = fmt.Sprint(round(float64(n)/float64(d), 1))
			}
		}
	}
	m.TakenAt, m.TakenZone = parseTaken(taken, offset)
	if p, ok := t.uint(ifd0[0x8825]); ok {
		g := t.ifd(int(p))
		lat, okLat := t.degrees(g[2], t.str(g[1]), "S")
		lon, okLon := t.degrees(g[4], t.str(g[3]), "W")
		if okLat && okLon && (lat != 0 || lon != 0) {
			m.GPS = &GPS{Lat: lat, Lon: lon}
			if alt := t.rationals(g[6]); len(alt) > 0 && alt[0][1] != 0 {
				a := round(float64(alt[0][0])/float64(alt[0][1]), 1)
				if len(g[5].value) > 0 && g[5].value[0] == 1 {
					a = -a
				}
				m.GPS.Altitude = &a
			}
		}
	}
	return m
}

func (t tiffReader) degrees(e entry, ref, negative string) (float64, bool) {
	r := t.rationals(e)
	if len(r) != 3 {
		return 0, false
	}
	var v float64
	for i, div := range []float64{1, 60, 3600} {
		if r[i][1] == 0 {
			return 0, false
		}
		v += float64(r[i][0]) / float64(r[i][1]) / div
	}
	if strings.EqualFold(ref, negative) {
		v = -v
	}
	if math.Abs(v) > 180 {
		return 0, false
	}
	return round(v, 7), true
}

func parseTaken(s, offset string) (time.Time, bool) {
	if s == "" || strings.HasPrefix(s, "0000") {
		return time.Time{}, false
	}
	if offset != "" {
		if t, err := time.Parse("2006:01:02 15:04:05-07:00", s+offset); err == nil {
			return t, true
		}
	}
	t, err := time.Parse("2006:01:02 15:04:05", s)
	if err != nil {
		return time.Time{}, false
	}
	return t, false
}

func round(v float64, digits int) float64 {
	p := math.Pow(10, float64(digits))
	return math.Round(v*p) / p
}
