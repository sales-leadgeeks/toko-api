package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/testutil/mediafixture"
)

// withExif puts an APP1 segment with an orientation and a made-up GPS note into
// a JPEG.
func withExif(jpeg []byte, order binary.ByteOrder, orientation uint16) []byte {
	mark := "MM"
	if order == binary.LittleEndian {
		mark = "II"
	}
	tiff := append([]byte(mark), make([]byte, 6)...)
	order.PutUint16(tiff[2:], 42)
	order.PutUint32(tiff[4:], 8)
	entry := make([]byte, 2+12+4)
	order.PutUint16(entry, 1)
	order.PutUint16(entry[2:], 0x0112)
	order.PutUint16(entry[4:], 3)
	order.PutUint32(entry[6:], 1)
	order.PutUint16(entry[10:], orientation)
	body := append([]byte("Exif\x00\x00"), append(append(tiff, entry...), "GPS -7.8, 112.0"...)...)
	segment := binary.BigEndian.AppendUint16([]byte{0xFF, 0xE1}, uint16(len(body)+2))
	return append(append(append([]byte{}, jpeg[:2]...), append(segment, body...)...), jpeg[2:]...)
}

func decode(t *testing.T, r rendition) image.Image {
	t.Helper()
	img, _, err := image.Decode(bytes.NewReader(r.body))
	require.NoError(t, err)
	require.Equal(t, image.Pt(r.width, r.height), img.Bounds().Size())
	return img
}

func red(img image.Image, x, y int) bool {
	r, _, b, _ := img.At(x, y).RGBA()
	return r > b
}

func TestRenderSizes(t *testing.T) {
	for name, tc := range map[string]struct {
		file      []byte
		want      [][2]int // large, medium, thumb
		extension string
	}{
		"large photo":     {mediafixture.JPEG(2400, 1800), [][2]int{{1600, 1200}, {800, 600}, {320, 240}}, "jpg"},
		"portrait":        {mediafixture.JPEG(900, 1800), [][2]int{{800, 1600}, {400, 800}, {160, 320}}, "jpg"},
		"small":           {mediafixture.JPEG(200, 100), [][2]int{{200, 100}, {200, 100}, {200, 100}}, "jpg"},
		"very wide":       {mediafixture.JPEG(5000, 2), [][2]int{{1600, 1}, {800, 1}, {320, 1}}, "jpg"},
		"transparent PNG": {mediafixture.PNG(400, 400), [][2]int{{400, 400}, {400, 400}, {320, 320}}, "png"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(context.Background(), tc.file)
			require.NoError(t, err)
			require.Equal(t, tc.extension, out.extension)
			require.Len(t, out.renditions, 3)
			for i, r := range out.renditions {
				require.Equal(t, tc.want[i], [2]int{r.width, r.height}, r.name)
				decode(t, r)
			}
		})
	}
}

func TestRenderTurnsPhotos(t *testing.T) {
	// Where the red quarter of a 400x200 picture is afterwards.
	for orientation, want := range map[uint16]struct{ right, bottom, turned bool }{
		0: {}, 1: {}, 9: {},
		2: {right: true}, 3: {right: true, bottom: true}, 4: {bottom: true},
		5: {turned: true}, 6: {right: true, turned: true}, 7: {right: true, bottom: true, turned: true}, 8: {bottom: true, turned: true},
	} {
		for _, order := range []binary.ByteOrder{binary.BigEndian, binary.LittleEndian} {
			out, err := render(context.Background(), withExif(mediafixture.JPEG(400, 200), order, orientation))
			require.NoError(t, err)
			img := decode(t, out.renditions[0])
			size := img.Bounds().Size()
			require.Equal(t, want.turned, size.X < size.Y, "orientation %d", orientation)
			x, y := size.X/4, size.Y/4
			if want.right {
				x += size.X / 2
			}
			if want.bottom {
				y += size.Y / 2
			}
			require.True(t, red(img, x, y), "orientation %d: red is not at %d,%d", orientation, x, y)
			require.False(t, red(img, size.X-1-x, size.Y-1-y), "orientation %d", orientation)
			for _, r := range out.renditions {
				require.NotContains(t, string(r.body), "GPS", "metadata is not published")
			}
		}
	}
}

func TestRenderRefuses(t *testing.T) {
	for name, file := range map[string][]byte{
		"nothing":        nil,
		"text":           []byte("<svg onload=alert(1)>"),
		"cut off JPEG":   mediafixture.JPEG(300, 300)[:600],
		"header only":    []byte("\x89PNG\r\n\x1a\n"),
		"damaged header": append([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0xFF, 0xFF}, "Exif"...),
	} {
		_, err := render(context.Background(), file)
		require.ErrorIs(t, err, errUnsupported, name)
	}
	_, err := render(context.Background(), mediafixture.JPEG(MaxSide+1, 1))
	require.ErrorIs(t, err, errTooLarge)
	// 36 megapixels with 16 bits per colour fit into a small file and 288 MB of memory.
	_, err = render(context.Background(), pngHeader(6000, 6000, 16))
	require.ErrorIs(t, err, errTooLarge)
	_, err = render(context.Background(), pngHeader(6000, 6000, 8))
	require.ErrorIs(t, err, errTooLarge)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	decoding <- struct{}{} // another image is being decoded
	defer func() { <-decoding }()
	_, err = render(ctx, mediafixture.JPEG(10, 10))
	require.ErrorIs(t, err, context.Canceled)
}

// pngHeader is the beginning of a PNG with alpha, enough to read its size.
func pngHeader(width, height uint32, depth byte) []byte {
	chunk := []byte("IHDR")
	chunk = binary.BigEndian.AppendUint32(chunk, width)
	chunk = binary.BigEndian.AppendUint32(chunk, height)
	chunk = append(chunk, depth, 6, 0, 0, 0)
	file := append([]byte("\x89PNG\r\n\x1a\n"), 0, 0, 0, 13)
	return binary.BigEndian.AppendUint32(append(file, chunk...), crc32.ChecksumIEEE(chunk))
}

func FuzzExifOrientation(f *testing.F) {
	f.Add(withExif(mediafixture.JPEG(8, 8), binary.LittleEndian, 6))
	f.Add([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x02})
	f.Fuzz(func(t *testing.T, file []byte) {
		if o := exifOrientation(file); o < 1 || o > 8 {
			t.Fatalf("orientation %d", o)
		}
	})
}
