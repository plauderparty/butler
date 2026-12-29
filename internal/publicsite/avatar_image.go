// SPDX-License-Identifier: GPL-3.0-or-later

package publicsite

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/png"

	"github.com/disintegration/imaging"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	avatarSize           = 128
	maxAvatarSourceBytes = 5 << 20
	maxAvatarDimension   = 2048
	maxAvatarPixels      = 4_194_304
)

var (
	errAvatarInvalid = errors.New("invalid avatar image")
	errAvatarTooBig  = errors.New("avatar image exceeds limits")
)

// prepareAvatar decodes an untrusted room avatar and produces a small,
// metadata-free PNG. Format is determined from the bytes rather than the
// homeserver's Content-Type. SVG and animated formats are deliberately not
// supported.
func prepareAvatar(data []byte) ([]byte, string, error) {
	if len(data) == 0 || len(data) > maxAvatarSourceBytes {
		return nil, "", errAvatarTooBig
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, "", fmt.Errorf("%w: decode header", errAvatarInvalid)
	}
	switch format {
	case "jpeg", "png", "webp":
	default:
		return nil, "", fmt.Errorf("%w: unsupported format %q", errAvatarInvalid, format)
	}
	if config.Width <= 0 || config.Height <= 0 ||
		config.Width > maxAvatarDimension || config.Height > maxAvatarDimension ||
		int64(config.Width)*int64(config.Height) > maxAvatarPixels {
		return nil, "", errAvatarTooBig
	}
	decoded, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
	if err != nil {
		return nil, "", fmt.Errorf("%w: decode pixels", errAvatarInvalid)
	}
	bounds := decoded.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 {
		return nil, "", fmt.Errorf("%w: empty bounds", errAvatarInvalid)
	}
	side := bounds.Dx()
	if bounds.Dy() < side {
		side = bounds.Dy()
	}
	source := image.Rect(
		bounds.Min.X+(bounds.Dx()-side)/2,
		bounds.Min.Y+(bounds.Dy()-side)/2,
		bounds.Min.X+(bounds.Dx()-side)/2+side,
		bounds.Min.Y+(bounds.Dy()-side)/2+side,
	)
	output := image.NewRGBA(image.Rect(0, 0, avatarSize, avatarSize))
	xdraw.CatmullRom.Scale(output, output.Bounds(), decoded, source, xdraw.Src, nil)

	var encoded bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestCompression}
	if err := encoder.Encode(&encoded, output); err != nil {
		return nil, "", fmt.Errorf("encode avatar: %w", err)
	}
	sum := sha256.Sum256(encoded.Bytes())
	return encoded.Bytes(), hex.EncodeToString(sum[:]), nil
}
