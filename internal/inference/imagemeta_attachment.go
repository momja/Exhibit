package inference

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"

	"golang.org/x/image/webp"
)

// Private conversation attachment image validation (Exh-b81t).
//
// A new attachment is checked more strictly than an inline prompt image: the
// format must be a static PNG, JPEG or WebP, the structure must walk cleanly,
// the dimensions must be bounded, standard-library decoders must accept the
// pixels where Go has a decoder, and phone-photo orientation is applied before
// metadata removal so the stored representation draws the right way up.
//
// This reuses stripImageMetadata's format walk and refusal rules rather than
// introducing a second parser. A normal-orientation file keeps the exact
// stripped bytes; only a file with EXIF orientation other than 1 is decoded and
// re-encoded (JPEG or PNG) after the transform. WebP has no encoder here, so a
// WebP that relies on an orientation tag is refused rather than stored rotated.

var (
	// ErrImageMalformed marks bytes that do not walk as a valid image of the
	// declared type.
	ErrImageMalformed = errMalformedImage
	// ErrImageAnimated marks APNG or animated WebP input.
	ErrImageAnimated = errAnimatedImage
	// ErrImageUnsupported means the declared type is not a static PNG, JPEG or
	// WebP attachment image.
	ErrImageUnsupported = errors.New("unsupported attachment image type")
	// ErrImageMismatch means the bytes are not the declared image type.
	ErrImageMismatch = errors.New("attachment image does not match its MIME type")
	// ErrImageOrientation means the format cannot be re-encoded to apply the
	// photo's EXIF orientation.
	ErrImageOrientation = errors.New("unsupported image orientation")
	// ErrImageDimensions means the image is empty or larger than the bounded
	// attachment image dimensions.
	ErrImageDimensions = errors.New("image dimensions are out of bounds")
)

const (
	// MaxAttachmentImageSide bounds either side of an attached image. A large
	// phone photo still fits; a decompression bomb does not.
	MaxAttachmentImageSide = 12000
	// MaxAttachmentImagePixels bounds decoded pixels so a small compressed file
	// cannot force an unbounded allocation in the decoder.
	MaxAttachmentImagePixels = 50_000_000
)

// AttachmentImage is the validated representation of one uploaded image.
type AttachmentImage struct {
	Data   []byte
	Width  int
	Height int
}

// PrepareAttachmentImage validates raw as one of the static attachment image
// types, strips metadata, applies any EXIF orientation when it can, and returns
// the bytes to store. Animation and malformed files are refused.
func PrepareAttachmentImage(mimeType string, raw []byte) (AttachmentImage, error) {
	switch mimeType {
	case "image/png", "image/jpeg", "image/webp":
	default:
		return AttachmentImage{}, ErrImageUnsupported
	}
	if len(raw) == 0 {
		return AttachmentImage{}, ErrImageMalformed
	}
	if http.DetectContentType(raw) != mimeType {
		return AttachmentImage{}, ErrImageMismatch
	}
	stripped, err := stripImageMetadata(mimeType, raw)
	if err != nil {
		return AttachmentImage{}, err
	}
	orientation, err := imageOrientation(mimeType, raw)
	if err != nil {
		return AttachmentImage{}, err
	}
	if orientation != 1 && mimeType == "image/webp" {
		return AttachmentImage{}, ErrImageOrientation
	}
	if mimeType == "image/webp" {
		width, height, err := validateWebPImage(stripped)
		if err != nil {
			return AttachmentImage{}, err
		}
		return AttachmentImage{Data: stripped, Width: width, Height: height}, nil
	}

	stored := stripped
	width, height, img, err := decodeAttachmentImage(mimeType, stripped)
	if err != nil {
		return AttachmentImage{}, err
	}
	if orientation != 1 {
		oriented := orientImage(img, orientation)
		var buf bytes.Buffer
		switch mimeType {
		case "image/jpeg":
			if err := jpeg.Encode(&buf, oriented, &jpeg.Options{Quality: 90}); err != nil {
				return AttachmentImage{}, ErrImageMalformed
			}
		case "image/png":
			if err := png.Encode(&buf, oriented); err != nil {
				return AttachmentImage{}, ErrImageMalformed
			}
		}
		stored = buf.Bytes()
		width, height = oriented.Bounds().Dx(), oriented.Bounds().Dy()
	}
	if err := checkAttachmentImageDimensions(width, height); err != nil {
		return AttachmentImage{}, err
	}
	if http.DetectContentType(stored) != mimeType {
		return AttachmentImage{}, ErrImageMalformed
	}
	return AttachmentImage{Data: stored, Width: width, Height: height}, nil
}

func checkAttachmentImageDimensions(width, height int) error {
	if width <= 0 || height <= 0 || width > MaxAttachmentImageSide || height > MaxAttachmentImageSide {
		return ErrImageDimensions
	}
	if int64(width) > MaxAttachmentImagePixels/int64(height) {
		return ErrImageDimensions
	}
	return nil
}

func decodeAttachmentImage(mimeType string, data []byte) (int, int, image.Image, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0, nil, ErrImageMalformed
	}
	wantFormat := map[string]string{"image/jpeg": "jpeg", "image/png": "png"}[mimeType]
	if format != wantFormat {
		return 0, 0, nil, ErrImageMalformed
	}
	if err := checkAttachmentImageDimensions(config.Width, config.Height); err != nil {
		return 0, 0, nil, err
	}
	img, decodedFormat, err := image.Decode(bytes.NewReader(data))
	if err != nil || decodedFormat != wantFormat {
		return 0, 0, nil, ErrImageMalformed
	}
	bounds := img.Bounds()
	if bounds.Dx() != config.Width || bounds.Dy() != config.Height {
		return 0, 0, nil, ErrImageMalformed
	}
	return config.Width, config.Height, img, nil
}

// validateWebPImage checks that a stripped WebP has one consistent canvas and
// image geometry within the attachment limits, then decodes its pixels with a
// bounded decoder so a plausible header with missing or invalid compressed
// data cannot pass. The standard library has no WebP decoder, so it uses
// golang.org/x/image/webp after the dimensions are already bounded here.
func validateWebPImage(raw []byte) (int, int, error) {
	width, height, err := webpImageDimensions(raw)
	if err != nil {
		return 0, 0, err
	}
	if err := checkAttachmentImageDimensions(width, height); err != nil {
		return 0, 0, err
	}
	config, err := webp.DecodeConfig(bytes.NewReader(raw))
	if err != nil || config.Width != width || config.Height != height {
		return 0, 0, ErrImageMalformed
	}
	img, err := webp.Decode(bytes.NewReader(raw))
	if err != nil {
		return 0, 0, ErrImageMalformed
	}
	bounds := img.Bounds()
	if bounds.Dx() != width || bounds.Dy() != height {
		return 0, 0, ErrImageMalformed
	}
	return width, height, nil
}

// webpImageDimensions walks the already stripped RIFF chunks and returns the
// single consistent still-image size. A VP8X canvas must match the image
// chunk's own dimensions, there must be exactly one VP8/VP8L image chunk, and
// unknown chunks are refused rather than silently ignored by the decoder.
func webpImageDimensions(raw []byte) (int, int, error) {
	if len(raw) < 12 || string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WEBP" {
		return 0, 0, ErrImageMalformed
	}
	riffSize := binary.LittleEndian.Uint32(raw[4:])
	if riffSize < 4 || uint64(riffSize) != uint64(len(raw)-8) {
		return 0, 0, ErrImageMalformed
	}
	end := 8 + int(riffSize)
	canvasW, canvasH := 0, 0
	hasCanvas := false
	imageW, imageH := 0, 0
	imageChunks := 0
	for i := 12; i < end; {
		if i+8 > end {
			return 0, 0, ErrImageMalformed
		}
		kind := string(raw[i : i+4])
		size := uint64(binary.LittleEndian.Uint32(raw[i+4 : i+8]))
		next := uint64(i) + 8 + size + size&1
		if next > uint64(end) {
			return 0, 0, ErrImageMalformed
		}
		payload := raw[i+8 : i+8+int(size)]
		switch kind {
		case "VP8X":
			if hasCanvas || i != 12 || size != 10 {
				return 0, 0, ErrImageMalformed
			}
			hasCanvas = true
			canvasW = (int(payload[4]) | int(payload[5])<<8 | int(payload[6])<<16) + 1
			canvasH = (int(payload[7]) | int(payload[8])<<8 | int(payload[9])<<16) + 1
		case "VP8L":
			imageChunks++
			if imageChunks > 1 || len(payload) < 5 || payload[0] != 0x2f {
				return 0, 0, ErrImageMalformed
			}
			bits := binary.LittleEndian.Uint32(payload[1:5])
			if bits>>29 != 0 {
				return 0, 0, ErrImageMalformed
			}
			imageW = int(bits&0x3fff) + 1
			imageH = int((bits>>14)&0x3fff) + 1
		case "VP8 ":
			imageChunks++
			if imageChunks > 1 || len(payload) < 10 {
				return 0, 0, ErrImageMalformed
			}
			if payload[3] != 0x9d || payload[4] != 0x01 || payload[5] != 0x2a {
				return 0, 0, ErrImageMalformed
			}
			imageW = int(binary.LittleEndian.Uint16(payload[6:8]) & 0x3fff)
			imageH = int(binary.LittleEndian.Uint16(payload[8:10]) & 0x3fff)
		case "ALPH":
			if size == 0 {
				return 0, 0, ErrImageMalformed
			}
		default:
			return 0, 0, ErrImageMalformed
		}
		i = int(next)
	}
	if imageChunks != 1 || imageW <= 0 || imageH <= 0 {
		return 0, 0, ErrImageMalformed
	}
	if hasCanvas {
		if canvasW <= 0 || canvasH <= 0 || canvasW != imageW || canvasH != imageH {
			return 0, 0, ErrImageMalformed
		}
		return canvasW, canvasH, nil
	}
	return imageW, imageH, nil
}

// imageOrientation returns the EXIF orientation (1..8) from a JPEG APP1, PNG
// eXIf or WebP EXIF chunk, defaulting to 1 when no orientation tag exists.
func imageOrientation(mimeType string, raw []byte) (int, error) {
	switch mimeType {
	case "image/jpeg":
		return jpegOrientation(raw)
	case "image/png":
		return pngOrientation(raw)
	case "image/webp":
		return webpOrientation(raw)
	}
	return 1, nil
}

func jpegOrientation(raw []byte) (int, error) {
	if len(raw) < 4 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return 1, nil
	}
	for i := 2; i+1 < len(raw); {
		if raw[i] != 0xFF {
			return 1, nil
		}
		for i < len(raw) && raw[i] == 0xFF {
			i++
		}
		if i >= len(raw) {
			return 1, nil
		}
		marker := raw[i]
		i++
		if marker == 0xD9 || marker == 0xDA {
			return 1, nil
		}
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			continue
		}
		if i+2 > len(raw) {
			return 1, nil
		}
		length := int(binary.BigEndian.Uint16(raw[i:]))
		if length < 2 || i+length > len(raw) {
			return 1, nil
		}
		payload := raw[i+2 : i+length]
		if marker == 0xE1 && len(payload) >= 6 && string(payload[:6]) == "Exif\x00\x00" {
			if o, ok := tiffOrientation(payload[6:]); ok {
				return o, nil
			}
		}
		i += length
	}
	return 1, nil
}

func pngOrientation(raw []byte) (int, error) {
	if len(raw) < 8 || string(raw[:8]) != pngSignature {
		return 1, nil
	}
	for i := 8; i+12 <= len(raw); {
		length := int(binary.BigEndian.Uint32(raw[i:]))
		if length < 0 || i+12+length > len(raw) {
			return 1, nil
		}
		kind := string(raw[i+4 : i+8])
		payload := raw[i+8 : i+8+length]
		if kind == "eXIf" {
			if len(payload) >= 6 && string(payload[:6]) == "Exif\x00\x00" {
				payload = payload[6:]
			}
			if o, ok := tiffOrientation(payload); ok {
				return o, nil
			}
		}
		if kind == "IEND" {
			break
		}
		i += 12 + length
	}
	return 1, nil
}

func webpOrientation(raw []byte) (int, error) {
	if len(raw) < 12 || string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WEBP" {
		return 1, nil
	}
	riffSize := binary.LittleEndian.Uint32(raw[4:])
	if riffSize < 4 || uint64(riffSize) > uint64(len(raw)-8) {
		return 1, nil
	}
	end := 8 + int(riffSize)
	for i := 12; i+8 <= end; {
		kind := string(raw[i : i+4])
		size := uint64(binary.LittleEndian.Uint32(raw[i+4 : i+8]))
		next := uint64(i) + 8 + size + size&1
		if next > uint64(end) {
			return 1, nil
		}
		if kind == "EXIF" {
			payload := raw[i+8 : i+8+int(size)]
			if len(payload) >= 6 && string(payload[:6]) == "Exif\x00\x00" {
				payload = payload[6:]
			}
			if o, ok := tiffOrientation(payload); ok {
				return o, nil
			}
		}
		i = int(next)
	}
	return 1, nil
}

func tiffOrientation(data []byte) (int, bool) {
	if len(data) < 8 {
		return 0, false
	}
	var order binary.ByteOrder
	switch string(data[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0, false
	}
	if order.Uint16(data[2:4]) != 42 {
		return 0, false
	}
	ifd := int(order.Uint32(data[4:8]))
	if ifd < 0 || ifd+2 > len(data) {
		return 0, false
	}
	count := int(order.Uint16(data[ifd : ifd+2]))
	if count > 4096 || ifd+2+count*12 > len(data) {
		return 0, false
	}
	for i := 0; i < count; i++ {
		entry := data[ifd+2+i*12 : ifd+2+(i+1)*12]
		if order.Uint16(entry[0:2]) != 0x0112 {
			continue
		}
		if order.Uint16(entry[2:4]) != 3 {
			return 0, false
		}
		value := order.Uint16(entry[8:10])
		if value < 1 || value > 8 {
			return 0, false
		}
		return int(value), true
	}
	return 0, false
}

func orientImage(src image.Image, orientation int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	newW, newH := w, h
	if orientation >= 5 && orientation <= 8 {
		newW, newH = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, newW, newH))
	for dy := 0; dy < newH; dy++ {
		for dx := 0; dx < newW; dx++ {
			var sx, sy int
			switch orientation {
			case 2:
				sx, sy = w-1-dx, dy
			case 3:
				sx, sy = w-1-dx, h-1-dy
			case 4:
				sx, sy = dx, h-1-dy
			case 5:
				sx, sy = dy, dx
			case 6:
				sx, sy = dy, h-1-dx
			case 7:
				sx, sy = w-1-dy, h-1-dx
			case 8:
				sx, sy = w-1-dy, dx
			default:
				sx, sy = dx, dy
			}
			dst.Set(dx, dy, src.At(b.Min.X+sx, b.Min.Y+sy))
		}
	}
	return dst
}
