package inference

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func tinyPattern(width, height int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{R: uint8(20 + x*100), G: uint8(40 + y*100), B: 80, A: 255})
		}
	}
	return img
}

func encodeTinyPNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func encodeTinyJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 100}))
	return buf.Bytes()
}

func tiffOrientationPayload(orientation uint16) []byte {
	out := []byte{'I', 'I', 42, 0, 8, 0, 0, 0}
	out = binary.LittleEndian.AppendUint16(out, 1)
	out = binary.LittleEndian.AppendUint16(out, 0x0112)
	out = binary.LittleEndian.AppendUint16(out, 3)
	out = binary.LittleEndian.AppendUint32(out, 1)
	out = binary.LittleEndian.AppendUint16(out, orientation)
	out = append(out, 0, 0)
	out = binary.LittleEndian.AppendUint32(out, 0)
	return out
}

func insertPNGChunkAfterIHDR(t *testing.T, raw []byte, kind string, payload []byte) []byte {
	t.Helper()
	// Signature (8) + IHDR length/type/payload/crc (4+4+13+4).
	const afterIHDR = 8 + 25
	require.GreaterOrEqual(t, len(raw), afterIHDR)
	var out []byte
	out = append(out, raw[:afterIHDR]...)
	out = appendPNGChunk(out, kind, payload)
	out = append(out, raw[afterIHDR:]...)
	return out
}

func TestPrepareAttachmentImageStripsAndValidatesStandardFormats(t *testing.T) {
	img := tinyPattern(2, 1)
	pngIn := encodeTinyPNG(t, img)
	prepared, err := PrepareAttachmentImage("image/png", pngIn)
	require.NoError(t, err)
	require.Equal(t, 2, prepared.Width)
	require.Equal(t, 1, prepared.Height)
	assert.Equal(t, pngIn, prepared.Data, "a normal image keeps the exact stripped bytes")

	jpgIn := encodeTinyJPEG(t, img)
	jpgOut, err := PrepareAttachmentImage("image/jpeg", jpgIn)
	require.NoError(t, err)
	require.Equal(t, 2, jpgOut.Width)
	require.Equal(t, 1, jpgOut.Height)

	webp := readCorpusFile(t, "webp-simple-lossless.out.webp")
	webpOut, err := PrepareAttachmentImage("image/webp", webp)
	require.NoError(t, err)
	assert.Equal(t, 1, webpOut.Width)
	assert.Equal(t, 1, webpOut.Height)
	assert.Equal(t, webp, webpOut.Data)
}

func TestPrepareAttachmentImageRefusesMismatchAnimationAndMalformed(t *testing.T) {
	pngIn := encodeTinyPNG(t, tinyPattern(1, 1))
	_, err := PrepareAttachmentImage("image/jpeg", pngIn)
	assert.ErrorIs(t, err, ErrImageMismatch)
	_, err = PrepareAttachmentImage("image/gif", pngIn)
	assert.ErrorIs(t, err, ErrImageUnsupported)
	_, err = PrepareAttachmentImage("image/png", []byte("not an image"))
	assert.ErrorIs(t, err, ErrImageMismatch)
	truncated := append([]byte(nil), pngIn[:len(pngIn)-5]...)
	_, err = PrepareAttachmentImage("image/png", truncated)
	assert.ErrorIs(t, err, ErrImageMalformed)

	animated := readCorpusFile(t, "png-apng.in.png")
	_, err = PrepareAttachmentImage("image/png", animated)
	assert.ErrorIs(t, err, ErrImageAnimated)
	animatedWebP := readCorpusFile(t, "webp-anim.in.webp")
	_, err = PrepareAttachmentImage("image/webp", animatedWebP)
	assert.ErrorIs(t, err, ErrImageAnimated)
}

func TestPrepareAttachmentImageAppliesPhoneOrientation(t *testing.T) {
	t.Run("PNG mirror", func(t *testing.T) {
		img := tinyPattern(2, 1)
		img.Set(0, 0, color.RGBA{R: 250, G: 0, B: 0, A: 255})
		img.Set(1, 0, color.RGBA{R: 0, G: 0, B: 250, A: 255})
		raw := insertPNGChunkAfterIHDR(t, encodeTinyPNG(t, img), "eXIf", tiffOrientationPayload(2))
		prepared, err := PrepareAttachmentImage("image/png", raw)
		require.NoError(t, err)
		require.Equal(t, 2, prepared.Width)
		require.Equal(t, 1, prepared.Height)
		decoded, err := png.Decode(bytes.NewReader(prepared.Data))
		require.NoError(t, err)
		r0, _, b0, _ := decoded.At(0, 0).RGBA()
		r1, _, b1, _ := decoded.At(1, 0).RGBA()
		assert.Greater(t, b0, r0, "left pixel is the original right blue pixel")
		assert.Greater(t, r1, b1, "right pixel is the original left red pixel")
		assert.NotContains(t, prepared.Data, []byte("eXIf"))
	})

	t.Run("JPEG rotate 90 clockwise swaps dimensions", func(t *testing.T) {
		img := tinyPattern(2, 1)
		raw := encodeTinyJPEG(t, img)
		oriented := append([]byte{0xFF, 0xD8}, jpegSegment(0xE1, "Exif\x00\x00"+string(tiffOrientationPayload(6)))...)
		oriented = append(oriented, raw[2:]...)
		prepared, err := PrepareAttachmentImage("image/jpeg", oriented)
		require.NoError(t, err)
		assert.Equal(t, 1, prepared.Width, "orientation 6 rotates the 2x1 image upright")
		assert.Equal(t, 2, prepared.Height)
		assert.NotContains(t, prepared.Data, []byte(metaMarker))
		_, err = jpeg.Decode(bytes.NewReader(prepared.Data))
		require.NoError(t, err)
	})

	t.Run("WebP orientation cannot be re-encoded", func(t *testing.T) {
		// Rebuild the simple WebP with an EXIF orientation chunk.
		withExif := riff(webpChunk("VP8L", []byte{0x2F, 0, 0, 0, 0x10, 0x07, 0x10, 0x11, 0x11, 0x88, 0x88, 0xFE, 0x07}),
			webpChunk("EXIF", tiffOrientationPayload(6)))
		_, err := PrepareAttachmentImage("image/webp", withExif)
		assert.ErrorIs(t, err, ErrImageOrientation)
	})
}

func TestPrepareAttachmentImageRefusesOversizedDimensions(t *testing.T) {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], MaxAttachmentImageSide+1)
	binary.BigEndian.PutUint32(ihdr[4:8], 1)
	ihdr[8], ihdr[9] = 8, 0
	var raw []byte
	raw = append(raw, pngSignature...)
	raw = appendPNGChunk(raw, "IHDR", ihdr)
	raw = appendPNGChunk(raw, "IDAT", nil)
	raw = appendPNGChunk(raw, "IEND", nil)
	_, err := PrepareAttachmentImage("image/png", raw)
	assert.ErrorIs(t, err, ErrImageDimensions)
}
