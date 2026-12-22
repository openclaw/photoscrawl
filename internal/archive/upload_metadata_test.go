package archive

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const planted = "PRIVATE-LOCATION"

func syntheticUploadImage() image.Image {
	im := image.NewRGBA(image.Rect(0, 0, 24, 16))
	for y := range im.Bounds().Dy() {
		for x := range im.Bounds().Dx() {
			im.SetRGBA(x, y, color.RGBA{uint8(x * 8), uint8(y * 15), uint8(255 - x*y), 255})
		}
	}
	return im
}

func syntheticGPS(orientation uint16, order binary.ByteOrder) []byte {
	label := []byte("ASCII\x00\x00\x00" + planted + "-GPS")
	tiff := make([]byte, 56)
	if order == binary.LittleEndian {
		copy(tiff, "II")
	} else {
		copy(tiff, "MM")
	}
	order.PutUint16(tiff[2:], 42)
	order.PutUint32(tiff[4:], 8)
	order.PutUint16(tiff[8:], 2)
	order.PutUint16(tiff[10:], 0x0112)
	order.PutUint16(tiff[12:], 3)
	order.PutUint32(tiff[14:], 1)
	order.PutUint16(tiff[18:], orientation)
	order.PutUint16(tiff[22:], 0x8825)
	order.PutUint16(tiff[24:], 4)
	order.PutUint32(tiff[26:], 1)
	order.PutUint32(tiff[30:], 38)
	order.PutUint16(tiff[38:], 1)
	order.PutUint16(tiff[40:], 0x001b)
	order.PutUint16(tiff[42:], 7)
	order.PutUint32(tiff[44:], uint32(len(label)))
	order.PutUint32(tiff[48:], 56)
	return append(tiff, label...)
}

func syntheticICC() []byte {
	profile := make([]byte, 164)
	binary.BigEndian.PutUint32(profile, uint32(len(profile)))
	copy(profile[36:], "acsp")
	binary.BigEndian.PutUint32(profile[128:], 1)
	copy(profile[132:], "wtpt")
	binary.BigEndian.PutUint32(profile[136:], 144)
	binary.BigEndian.PutUint32(profile[140:], 20)
	copy(profile[144:], "XYZ ")
	return profile
}

func testSegment(marker byte, payload []byte) []byte {
	return append(binary.BigEndian.AppendUint16([]byte{0xff, marker}, uint16(len(payload)+2)), payload...)
}

func uploadJPEGFixture(t testing.TB, orientation uint16) (source, clean []byte) {
	t.Helper()
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, syntheticUploadImage(), nil); err != nil {
		t.Fatal(err)
	}
	raw := encoded.Bytes()
	var order binary.ByteOrder = binary.LittleEndian
	if orientation%2 == 0 {
		order = binary.BigEndian
	}
	exif := testSegment(0xe1, append([]byte("Exif\x00\x00"), syntheticGPS(orientation, order)...))
	jfif := []byte("JFIF\x00\x01\x02\x00\x00\x01\x00\x01")
	source = append(source, raw[:2]...)
	source = append(source, testSegment(0xe0, append(append(bytes.Clone(jfif), 6, 1), planted+"xx"...))...)
	source = append(source, exif...)
	source = append(source, testSegment(0xe1, []byte("http://ns.adobe.com/xap/1.0/\x00"+planted+"-XMP"))...)
	source = append(source, testSegment(0xed, []byte("Photoshop 3.0\x008BIM"+planted+"-IPTC"))...)
	source = append(source, testSegment(0xfe, []byte("comment\xff\xd9"+planted))...)
	source = append(source, testSegment(0xe2, []byte("MPF\x00"+planted))...)
	source = append(source, testSegment(0xe9, []byte("vendor"+planted))...)
	clean = append(clean, raw[:2]...)
	clean = append(clean, testSegment(0xe0, append(jfif, 0, 0))...)
	if orientation > 1 {
		payload := []byte("Exif\x00\x00MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00")
		payload[25] = byte(orientation)
		clean = append(clean, testSegment(0xe1, payload)...)
	}
	profile := syntheticICC()
	colour := testSegment(0xee, []byte("Adobe\x00d\x00\x00\x00\x00\x01"))
	colour = append(colour, testSegment(0xe2, append([]byte("ICC_PROFILE\x00\x01\x02"), profile[:72]...))...)
	colour = append(colour, testSegment(0xe2, append([]byte("ICC_PROFILE\x00\x02\x02"), profile[72:]...))...)
	source = append(source, colour...)
	clean = append(clean, colour...)
	clean = append(clean, raw[2:]...)
	source = append(source, raw[2:len(raw)-2]...)
	source = append(source, testSegment(0xfe, []byte(planted+"-after-scan"))...)
	source = append(source, 0xff, 0xd9, 0xff, 0xd8)
	source = append(source, exif...)
	source = append(source, raw[2:]...)
	return source, clean
}

func testPNGChunk(name string, data []byte) []byte {
	chunk := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	chunk = append(chunk, name...)
	chunk = append(chunk, data...)
	return binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(chunk[4:]))
}

func testDeflate(t testing.TB, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zlib.NewWriter(&buf)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func uploadPNGFixture(t testing.TB) (source, clean []byte) {
	t.Helper()
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, syntheticUploadImage()); err != nil {
		t.Fatal(err)
	}
	raw := encoded.Bytes()
	source = append(source, raw[:33]...)
	source = append(source, testPNGChunk("tEXt", []byte("Comment\x00"+planted))...)
	source = append(source, testPNGChunk("iTXt", []byte("XMP\x00\x00\x00\x00\x00"+planted))...)
	source = append(source, testPNGChunk("zTXt", append([]byte("Place\x00\x00"), testDeflate(t, []byte(planted))...))...)
	source = append(source, testPNGChunk("eXIf", syntheticGPS(1, binary.LittleEndian))...)
	source = append(source, testPNGChunk("tIME", []byte{7, 230, 5, 1, 5, 1, 1})...)
	gamma := testPNGChunk("gAMA", []byte{0, 0, 177, 143})
	source = append(source, gamma...)
	clean = append(clean, raw[:33]...)
	clean = append(clean, gamma...)
	profile := testDeflate(t, syntheticICC())
	source = append(source, testPNGChunk("iCCP", append([]byte(planted+"\x00\x00"), profile...))...)
	clean = append(clean, testPNGChunk("iCCP", append([]byte("ICC\x00\x00"), profile...))...)
	source = append(source, raw[33:len(raw)-12]...)
	source = append(source, testPNGChunk("vpAg", []byte(planted+"-vendor"))...)
	source = append(source, raw[len(raw)-12:]...)
	clean = append(clean, raw[33:]...)
	return source, clean
}

func compareUploadPixels(t *testing.T, source, received []byte) {
	t.Helper()
	a, _, err := image.Decode(bytes.NewReader(source))
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := image.Decode(bytes.NewReader(received))
	if err != nil {
		t.Fatal(err)
	}
	if a.Bounds() != b.Bounds() {
		t.Fatal("dimensions changed")
	}
	for y := range a.Bounds().Dy() {
		for x := range a.Bounds().Dx() {
			if color.RGBA64Model.Convert(a.At(x, y)) != color.RGBA64Model.Convert(b.At(x, y)) {
				t.Fatalf("pixel changed at %d,%d", x, y)
			}
		}
	}
}

func TestUploadMetadataOverTLS(t *testing.T) {
	for orientation := 0; orientation <= 8; orientation++ {
		name := fmt.Sprintf("jpeg-orientation-%d", orientation)
		if orientation == 0 {
			name = "png"
		}
		t.Run(name, func(t *testing.T) {
			paths := remoteFixture(t)
			var source, want []byte
			if orientation == 0 {
				source, want = uploadPNGFixture(t)
			} else {
				source, want = uploadJPEGFixture(t, uint16(orientation))
			}
			path := filepath.Join(paths.DataDir, "private-a.png")
			if err := os.WriteFile(path, source, 0600); err != nil {
				t.Fatal(err)
			}
			bodies := make(chan []byte, 1)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				bodies <- body
				io.WriteString(w, remoteReply(remoteContent))
			}))
			defer server.Close()
			opts := remotePlan(t, paths, server.URL, "private-a")
			plan, err := loadUploadPlan(paths.Database, opts)
			if err != nil {
				t.Fatal(err)
			}
			asset := plan.Assets[0]
			if plan.Version != 2 || asset.Disposition != "upload" || asset.ImageSHA256 != uploadDigest(source) || asset.ImageBytes != int64(len(source)) || asset.UploadSHA256 != uploadDigest(want) || asset.UploadBytes != int64(len(want)) {
				t.Fatalf("preview did not bind both images: %+v", asset)
			}
			result, err := executeModelUpload(t.Context(), paths, opts, trustedFixture(t, server))
			if err != nil || result.Classified != 1 || !strings.Contains(opts.Notice.(*bytes.Buffer).String(), "street signs") {
				t.Fatalf("upload: %v %v", result, err)
			}
			body := <-bodies
			var req openAIChatCompletionRequest
			if bytes.Contains(body, []byte(planted)) || json.Unmarshal(body, &req) != nil {
				t.Fatal("unsafe request")
			}
			prefix, encoded, ok := strings.Cut(req.Messages[0].Content[1].ImageURL.URL, ",")
			received, err := base64.StdEncoding.DecodeString(encoded)
			if !ok || prefix != "data:"+http.DetectContentType(source)+";base64" || err != nil || bytes.Contains(received, []byte(planted)) || !bytes.Equal(received, want) {
				t.Fatal("unexpected image received by TLS gateway")
			}
			compareUploadPixels(t, source, received)
			if orientation != 0 && readJPEGOrientation(bytes.NewReader(received)) != orientation {
				t.Fatal("orientation changed")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(source, after) {
				t.Fatal("source changed")
			}
			db := identityFixtureDB(t, paths)
			var records int
			err = db.QueryRow(`select count(*) from (
				select metadata_json as data from model_run union all
				select value_json from evidence_ref where source like 'remote_multimodal:%'
			) where json_extract(data,'$.image_sha256')=? and json_extract(data,'$.image_bytes')=?
			and json_extract(data,'$.transmitted_image_sha256')=? and json_extract(data,'$.transmitted_image_bytes')=?`,
				uploadDigest(source), len(source), uploadDigest(received), len(received)).Scan(&records)
			if err != nil || records != 2 {
				t.Fatalf("source and wire provenance: %d %v", records, err)
			}
		})
	}
}

func TestUploadMetadataRejectsMalformedImages(t *testing.T) {
	paths := remoteFixture(t)
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer server.Close()
	transport := trustedFixture(t, server)
	jpg, _ := uploadJPEGFixture(t, 6)
	_, pngData := uploadPNGFixture(t)
	corrupt := bytes.Clone(pngData)
	corrupt[40] ^= 1
	addPNG := func(chunk []byte) []byte { return bytes.Join([][]byte{pngData[:33], chunk, pngData[33:]}, nil) }
	addJPEG := func(segment []byte) []byte { return bytes.Join([][]byte{jpg[:2], segment, jpg[2:]}, nil) }
	for name, data := range map[string][]byte{
		"unused scan bytes":  bytes.Replace(jpg, testSegment(0xfe, []byte(planted+"-after-scan")), []byte(planted), 1),
		"truncated JPEG":     jpg[:len(jpg)/4],
		"invalid length":     addJPEG([]byte{0xff, 0xe9, 0, 1}),
		"broken marker":      addJPEG([]byte{0, 1, 2}),
		"missing EOI":        jpg[:bytes.Index(jpg, []byte(planted+"-after-scan"))-4],
		"invalid EXIF":       addJPEG(testSegment(0xe1, []byte("Exif\x00\x00MM"))),
		"bad orientation":    addJPEG(testSegment(0xe1, append([]byte("Exif\x00\x00"), syntheticGPS(9, binary.BigEndian)...))),
		"truncated PNG":      pngData[:len(pngData)-1],
		"bad CRC":            corrupt,
		"unknown critical":   addPNG(testPNGChunk("ABCD", []byte(planted))),
		"bogus chunk length": addPNG([]byte{255, 255, 255, 255}),
		"trailing PNG":       append(bytes.Clone(pngData), planted...),
		"webp":               []byte("RIFF\x04\x00\x00\x00WEBPVP8 "),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(paths.DataDir, "private-a.png"), data, 0600); err != nil {
				t.Fatal(err)
			}
			opts := remotePlan(t, paths, server.URL, "private-a")
			result, err := executeModelUpload(t.Context(), paths, opts, transport)
			if err != nil || result.Unavailable != 1 || calls.Load() != 0 {
				t.Fatalf("malformed upload: %v %v", result, err)
			}
		})
	}
}

func FuzzUploadMetadata(f *testing.F) {
	jpg, _ := uploadJPEGFixture(f, 8)
	pngData, _ := uploadPNGFixture(f)
	f.Add(jpg)
	_, clean := uploadJPEGFixture(f, 1)
	f.Add(clean)
	f.Add(pngData)
	f.Add(append([]byte("Exif\x00\x00"), syntheticGPS(6, binary.LittleEndian)...))
	f.Add([]byte{0xff, 0xd8, 0xff, 0xe1, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			t.Skip()
		}
		if uploadOrientation(data) > 8 {
			t.Fatal("invalid orientation")
		}
		for _, strip := range []func([]byte) []byte{stripUploadJPEG, stripUploadPNG} {
			if cleaned := strip(data); cleaned != nil && !bytes.Equal(cleaned, strip(cleaned)) {
				t.Fatal("non-idempotent stripping")
			}
		}
	})
}

func TestUploadProgressiveJPEGWithRestarts(t *testing.T) {
	header := []byte{0xff, 0xd8}
	header = append(header, testSegment(0xdb, append([]byte{0}, bytes.Repeat([]byte{1}, 64)...))...)
	header = append(header, testSegment(0xc2, []byte{8, 0, 8, 0, 16, 1, 1, 0x11, 0})...)
	for _, table := range []byte{0, 0x10} {
		header = append(header, testSegment(0xc4, append([]byte{table, 1}, make([]byte, 16)...))...)
	}
	header = append(header, testSegment(0xdd, []byte{0, 1})...)
	header = append(header, testSegment(0xda, []byte{1, 1, 0, 0, 0, 0})...)
	header = append(header, 0x7f, 0xff, 0xd0, 0x7f)
	tail := testSegment(0xda, []byte{1, 1, 0, 1, 63, 0})
	tail = append(tail, 0x7f, 0xff, 0xd0, 0x7f, 0xff, 0xd9)
	src := bytes.Join([][]byte{header, testSegment(0xe1, []byte(planted)), tail}, nil)
	got := stripUploadJPEG(src)
	if !bytes.Equal(got, append(header, tail...)) {
		t.Fatal("incorrect inter-scan stripping")
	}
	compareUploadPixels(t, src, got)
}

func TestUploadPNGPaletteAndTransparency(t *testing.T) {
	src := image.NewPaletted(image.Rect(0, 0, 2, 1), color.Palette{color.White, color.Transparent})
	src.SetColorIndex(1, 0, 1)
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stripUploadPNG(buf.Bytes()), buf.Bytes()) {
		t.Fatal("changed palette or transparency")
	}
}

func TestUploadICCRejectsUnreferencedData(t *testing.T) {
	valid := syntheticICC()
	if !validUploadICC(valid) {
		t.Fatal("rejected colour profile")
	}
	extra := append(bytes.Clone(valid), planted...)
	binary.BigEndian.PutUint32(extra, uint32(len(extra)))
	noTags := bytes.Clone(valid)
	binary.BigEndian.PutUint32(noTags[128:], 0)
	padded := bytes.Clone(valid)
	binary.BigEndian.PutUint32(padded[140:], 19)
	padded[len(padded)-1] = 1
	for _, profile := range [][]byte{extra, noTags, padded} {
		if validUploadICC(profile) || pngUploadProfile(append([]byte("ICC\x00\x00"), testDeflate(t, profile)...)) != nil {
			t.Fatal("unreferenced profile data accepted")
		}
	}
}

func TestUploadPNGOnlyDefaultImage(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, syntheticUploadImage()); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	control := make([]byte, 26)
	copy(control[4:12], raw[16:24])
	source := bytes.Clone(raw[:33])
	source = append(source, testPNGChunk("acTL", []byte{0, 0, 0, 2, 0, 0, 0, 0})...)
	source = append(source, testPNGChunk("fcTL", control)...)
	source = append(source, raw[33:len(raw)-12]...)
	binary.BigEndian.PutUint32(control, 1)
	source = append(source, testPNGChunk("fcTL", control)...)
	source = append(source, testPNGChunk("fdAT", append([]byte{0, 0, 0, 2}, raw[41:len(raw)-16]...))...)
	source = append(source, raw[len(raw)-12:]...)
	if !bytes.Equal(stripUploadPNG(source), raw) {
		t.Fatal("expected only the default image")
	}
}

func TestUploadUndefinedOrientation(t *testing.T) {
	src, want := uploadJPEGFixture(t, 0)
	if got := stripUploadJPEG(src); !bytes.Equal(got, want) || bytes.Contains(got, []byte("Exif")) {
		t.Fatal("undefined orientation should leave no EXIF")
	}
}

func TestUploadPNGPrefersICCOverSRGB(t *testing.T) {
	_, raw := uploadPNGFixture(t)
	srgb := testPNGChunk("sRGB", []byte{0})
	for _, index := range []int{33, bytes.Index(raw, []byte("IDAT")) - 4} {
		src := bytes.Join([][]byte{raw[:index], srgb, raw[index:]}, nil)
		if got := stripUploadPNG(src); !bytes.Equal(got, raw) {
			t.Fatal("ICC profile not preserved")
		}
	}
}

func TestUploadICCSharedTagData(t *testing.T) {
	profile := append(syntheticICC(), make([]byte, 12)...)
	profile[8] = 2
	binary.BigEndian.PutUint32(profile, uint32(len(profile)))
	binary.BigEndian.PutUint32(profile[128:], 2)
	binary.BigEndian.PutUint32(profile[136:], 156)
	copy(profile[144:], "desc")
	binary.BigEndian.PutUint32(profile[148:], 160)
	binary.BigEndian.PutUint32(profile[152:], 12)
	if !validUploadICC(profile) {
		t.Fatal("rejected overlapping profile tags")
	}
	binary.BigEndian.PutUint32(profile[136:], 160)
	binary.BigEndian.PutUint32(profile[140:], 16)
	if validUploadICC(profile) {
		t.Fatal("allowed a gap before shared tag data")
	}
}
