// Package imageprocessing provides bounded PNG input, device compatibility and
// deterministic encoding independently of renderer transports and persistence.
// Runtime integration is owned by the renderer and delivery adapters.
package imageprocessing

import (
	"errors"
	"image/color"
)

type Palette string

const (
	Gray4    Palette = "gray4"
	Gray16   Palette = "gray16"
	Spectra6 Palette = "spectra6"

	MaxInputBytes   = 32 << 20
	MaxInputAxis    = 16384
	MaxInputPixels  = 16777216
	MaxOutputAxis   = 4096
	MaxOutputPixels = 4194304
)

// Colors returns a private copy in canonical encoding and quantization order.
// Spectra values are the EPF reference/transmission colors, not pure RGB primaries:
// https://github.com/jwchen119/EPF/blob/65a5f83f21be15ef4525f7ae3069a58b7187e4d2/epf/imaging.py#L21-L30
func (p Palette) Colors() []color.NRGBA {
	switch p {
	case Gray4:
		return []color.NRGBA{{0, 0, 0, 255}, {85, 85, 85, 255}, {170, 170, 170, 255}, {255, 255, 255, 255}}
	case Gray16:
		colors := make([]color.NRGBA, 16)
		for i := range colors {
			v := byte(i * 17)
			colors[i] = color.NRGBA{v, v, v, 255}
		}
		return colors
	case Spectra6:
		return []color.NRGBA{{0, 0, 0, 255}, {255, 255, 255, 255}, {255, 243, 56, 255}, {191, 0, 0, 255}, {100, 64, 255, 255}, {67, 138, 28, 255}}
	default:
		return nil
	}
}

// CIELAB measurements in canonical ink order, from OpenDisplay's Waveshare
// Spectra 6 v2 palette. See notes/third-party/OpenDisplay-LICENSE.txt.
// https://github.com/OpenDisplay/epaper-dithering/blob/d7eaca35673cfe65b8ad7245456741ae1943c7d7/examples/palettes/spectra_7_3_6color_v2.json
var spectra6WaveshareV2 = [...]lab{
	{17.887430721252116, 11.441585460763099, -12.32031495261008},
	{100, 0, 0},
	{95.83885928437606, -10.662354857510381, 95.27784521810392},
	{37.327848055256304, 51.67796475307476, 37.127430068213826},
	{45.33861337459962, 17.64909667924208, -52.915853964251205},
	{47.65445591906768, -20.734738683338417, 14.82496624785281},
}

// Target contains effective output constraints, with an exclusive byte limit.
// It deliberately carries no model, firmware, provenance or render rotation.
type Target struct {
	Width, Height int
	Palette       Palette
	PNGByteLimit  int
}

func (t Target) Validate() error {
	_, err := t.pixelCount()
	return err
}

// pixelCount validates the target before multiplying dimensions for allocation.
func (t Target) pixelCount() (int, error) {
	w, h := t.Width, t.Height
	if w < 1 || h < 1 || w > MaxOutputAxis || h > MaxOutputAxis || w > MaxOutputPixels/h || len(t.Palette.Colors()) == 0 || t.PNGByteLimit <= 0 {
		return 0, errors.New("invalid image output target")
	}
	return w * h, nil
}

func dimensionsValid(w, h, axis, pixels int) bool {
	return w > 0 && h > 0 && w <= axis && h <= axis && int64(w)*int64(h) <= int64(pixels)
}
