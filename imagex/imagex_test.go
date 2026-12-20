package imagex_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
	"time"

	"github.com/grey0ne/go_utils/imagex"
)

// tiff builds an EXIF block (little endian): IFD0 with the tags of ifd0, the Exif and GPS
// directories when given. Values: string (ASCII), uint16 (SHORT), [][2]uint32 (RATIONALs).
type tag struct {
	id    uint16
	value any
}

func tiff(ifd0, exif, gps []tag) []byte {
	var b bytes.Buffer
	b.WriteString("II*\x00")
	binary.Write(&b, binary.LittleEndian, uint32(8))
	type dir struct{ tags []tag }
	// layout: IFD0, then Exif IFD, then GPS IFD, then the data
	size := func(tags []tag) int { return 2 + 12*len(tags) + 4 }
	all := [][]tag{ifd0, exif, gps}
	if exif != nil {
		ifd0 = append(ifd0, tag{0x8769, uint32(0)})
	}
	if gps != nil {
		ifd0 = append(ifd0, tag{0x8825, uint32(0)})
	}
	all[0] = ifd0
	offs := []int{8, 8 + size(ifd0), 8 + size(ifd0) + size(exif)}
	dataOff := offs[2] + size(gps)
	if exif != nil {
		ifd0[len(ifd0)-1-btoi(gps != nil)].value = uint32(offs[1])
	}
	if gps != nil {
		ifd0[len(ifd0)-1].value = uint32(offs[2])
	}
	var data bytes.Buffer
	for _, tags := range all {
		if tags == nil {
			continue
		}
		binary.Write(&b, binary.LittleEndian, uint16(len(tags)))
		for _, t := range tags {
			binary.Write(&b, binary.LittleEndian, t.id)
			var typ uint16
			var count uint32
			var raw []byte
			switch v := t.value.(type) {
			case string:
				typ, count, raw = 2, uint32(len(v)+1), append([]byte(v), 0)
			case uint16:
				typ, count, raw = 3, 1, binary.LittleEndian.AppendUint16(nil, v)
			case uint32:
				typ, count, raw = 4, 1, binary.LittleEndian.AppendUint32(nil, v)
			case [][2]uint32:
				typ, count = 5, uint32(len(v))
				for _, r := range v {
					raw = binary.LittleEndian.AppendUint32(raw, r[0])
					raw = binary.LittleEndian.AppendUint32(raw, r[1])
				}
			case []byte:
				typ, count, raw = 1, uint32(len(v)), v
			}
			binary.Write(&b, binary.LittleEndian, typ)
			binary.Write(&b, binary.LittleEndian, count)
			if len(raw) <= 4 {
				raw = append(raw, make([]byte, 4-len(raw))...)
				b.Write(raw)
			} else {
				binary.Write(&b, binary.LittleEndian, uint32(dataOff+data.Len()))
				data.Write(raw)
			}
		}
		binary.Write(&b, binary.LittleEndian, uint32(0))
	}
	_ = dir{}
	b.Write(data.Bytes())
	return b.Bytes()
}

func btoi(v bool) int {
	if v {
		return 1
	}
	return 0
}

// withEXIF puts an APP1 segment after the SOI of a JPEG.
func withEXIF(jpg, block []byte) []byte {
	seg := append([]byte("Exif\x00\x00"), block...)
	out := append([]byte{0xFF, 0xD8, 0xFF, 0xE1}, binary.BigEndian.AppendUint16(nil, uint16(len(seg)+2))...)
	out = append(out, seg...)
	return append(out, jpg[2:]...)
}

func testJPEG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		for y := 0; y < h; y++ {
			img.Set(x, y, color.RGBA{uint8(x * 255 / w), uint8(y * 255 / h), 0, 255})
		}
	}
	// the top left pixel red: the orientation tests find it
	for x := 0; x < min(8, w); x++ {
		for y := 0; y < min(8, h); y++ {
			img.Set(x, y, color.RGBA{255, 0, 0, 255})
		}
	}
	var b bytes.Buffer
	jpeg.Encode(&b, img, &jpeg.Options{Quality: 95})
	return b.Bytes()
}

var photoEXIF = tiff(
	[]tag{{0x010F, "Apple"}, {0x0110, "iPhone 15 Pro"}, {0x0112, uint16(6)}, {0x0131, "17.2"}},
	[]tag{{0x9003, "2026:07:14 18:30:05"}, {0x9011, "+03:00"}, {0xA434, "iPhone 15 Pro back camera 6.86mm f/1.78"},
		{0x829D, [][2]uint32{{178, 100}}}, {0x829A, [][2]uint32{{1, 250}}}, {0x8827, uint16(64)}, {0x920A, [][2]uint32{{686, 100}}}},
	[]tag{{1, "N"}, {2, [][2]uint32{{55, 1}, {45, 1}, {2106, 100}}}, {3, "E"}, {4, [][2]uint32{{37, 1}, {37, 1}, {1080, 100}}},
		{5, []byte{0}}, {6, [][2]uint32{{1505, 10}}}},
)

func TestReadMeta(t *testing.T) {
	m := imagex.ReadMeta(withEXIF(testJPEG(8, 4), photoEXIF))
	want := time.Date(2026, 7, 14, 18, 30, 5, 0, time.FixedZone("", 3*3600))
	if !m.TakenAt.Equal(want) || !m.TakenZone || m.Orientation != 6 || m.Camera() != "Apple iPhone 15 Pro" ||
		m.Lens == "" || m.FNumber != 1.8 || m.ExposureTime != "1/250" || m.ISO != 64 || m.FocalLength != 6.9 || m.Software != "17.2" {
		t.Fatalf("%+v", m)
	}
	if m.GPS == nil || m.GPS.Lat != 55.75585 || m.GPS.Lon != 37.6196667 || *m.GPS.Altitude != 150.5 {
		t.Fatalf("gps %+v", m.GPS)
	}
	// south and west, no offset, broken and missing blocks
	m = imagex.ReadMeta(withEXIF(testJPEG(2, 2), tiff(nil, []tag{{0x9003, "2020:01:02 03:04:05"}},
		[]tag{{1, "S"}, {2, [][2]uint32{{33, 1}, {52, 1}, {0, 1}}}, {3, "W"}, {4, [][2]uint32{{70, 1}, {30, 1}, {0, 1}}}})))
	if m.TakenZone || !m.TakenAt.Equal(time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)) || m.GPS == nil || m.GPS.Lat != -33.8666667 || m.GPS.Lon != -70.5 {
		t.Fatalf("%+v %+v", m, m.GPS)
	}
	for _, bad := range [][]byte{nil, testJPEG(2, 2), withEXIF(testJPEG(2, 2), []byte("II*\x00\xff\xff\xff\x7f")),
		withEXIF(testJPEG(2, 2), photoEXIF[:40]), []byte("\xFF\xD8\xFF\xE1\x00")} {
		m := imagex.ReadMeta(bad)
		if m.GPS != nil || !m.TakenAt.IsZero() {
			t.Fatalf("meta from a broken block: %+v", m)
		}
	}
	// PNG eXIf
	var p bytes.Buffer
	png.Encode(&p, image.NewGray(image.Rect(0, 0, 2, 2)))
	b := p.Bytes()
	chunk := binary.BigEndian.AppendUint32(nil, uint32(len(photoEXIF)))
	chunk = append(append(chunk, "eXIf"...), photoEXIF...)
	chunk = append(chunk, 0, 0, 0, 0)
	withChunk := append(append(append([]byte{}, b[:33]...), chunk...), b[33:]...)
	if m := imagex.ReadMeta(withChunk); m.Model != "iPhone 15 Pro" {
		t.Fatalf("png: %+v", m)
	}
}

func TestDecode(t *testing.T) {
	ctx := context.Background()
	img, err := imagex.Decode(ctx, withEXIF(testJPEG(80, 40), photoEXIF), imagex.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	// orientation 6: turned clockwise, the red corner at the top right
	if img.Width != 40 || img.Height != 80 || img.Format != "jpeg" || img.Meta.Orientation != 6 {
		t.Fatalf("%dx%d %s", img.Width, img.Height, img.Format)
	}
	if r, g, _, _ := img.At(37, 2).RGBA(); r>>8 < 200 || g>>8 > 80 {
		t.Fatalf("corner not red: %d %d", r>>8, g>>8)
	}
	ps, err := img.Previews([]int{10, 100, 30}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if ps[0].Width != 5 || ps[0].Height != 10 || ps[1].Width != 40 || ps[1].Height != 80 || ps[2].Width != 15 || ps[2].Height != 30 {
		t.Fatalf("previews %+v %+v %+v", ps[0].Width, ps[1], ps[2].Width)
	}
	// the previews carry no EXIF
	if m := imagex.ReadMeta(ps[1].Data); m.Model != "" || m.GPS != nil {
		t.Fatalf("preview kept the metadata: %+v", m)
	}
	if p, _ := imagex.Probe(ps[0].Data); p.Format != "jpeg" || p.Width != 5 {
		t.Fatalf("probe %+v", p)
	}
	one, _ := img.JPEG(20, 70)
	if one.Width != 10 || one.Height != 20 {
		t.Fatalf("jpeg %+v", one)
	}

	if _, err := imagex.Decode(ctx, testJPEG(4, 4), imagex.Limits{Formats: []string{"png"}}); !errors.Is(err, imagex.ErrType) {
		t.Fatalf("format not allowed: %v", err)
	}
	if _, err := imagex.Decode(ctx, []byte("<svg/>"), imagex.Limits{}); !errors.Is(err, imagex.ErrType) {
		t.Fatalf("svg: %v", err)
	}
	if _, err := imagex.Decode(ctx, testJPEG(10, 10)[:200], imagex.Limits{}); !errors.Is(err, imagex.ErrInvalid) {
		t.Fatalf("truncated: %v", err)
	}
	if _, err := imagex.Decode(ctx, testJPEG(100, 100), imagex.Limits{MaxPixels: 9999}); !errors.Is(err, imagex.ErrTooLarge) {
		t.Fatalf("pixels: %v", err)
	}
	if _, err := imagex.Decode(ctx, testJPEG(10, 10), imagex.Limits{MaxBytes: 10}); !errors.Is(err, imagex.ErrTooLarge) {
		t.Fatalf("bytes: %v", err)
	}
	// a header claiming 100000×100000 is refused before decoding
	var p bytes.Buffer
	png.Encode(&p, image.NewGray(image.Rect(0, 0, 1, 1)))
	bomb := p.Bytes()
	binary.BigEndian.PutUint32(bomb[16:], 100000)
	binary.BigEndian.PutUint32(bomb[20:], 100000)
	binary.BigEndian.PutUint32(bomb[29:], crc32.ChecksumIEEE(bomb[12:29]))
	if _, err := imagex.Decode(ctx, bomb, imagex.Limits{}); !errors.Is(err, imagex.ErrTooLarge) {
		t.Fatalf("bomb: %v", err)
	}
	// transparency is flattened on white
	rgba := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	p.Reset()
	png.Encode(&p, rgba)
	img, _ = imagex.Decode(ctx, p.Bytes(), imagex.Limits{})
	j, _ := img.JPEG(0, 90)
	back, _ := jpeg.Decode(bytes.NewReader(j.Data))
	if r, _, _, _ := back.At(1, 1).RGBA(); r>>8 < 250 {
		t.Fatalf("not white: %d", r>>8)
	}
}

func TestFit(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 3000, 1000))
	if b := imagex.Fit(src, 600).Bounds(); b.Dx() != 600 || b.Dy() != 200 {
		t.Fatal(b)
	}
	if imagex.Fit(src, 4000) != image.Image(src) || imagex.Fit(src, 0) != image.Image(src) {
		t.Fatal("scaled up")
	}
}
