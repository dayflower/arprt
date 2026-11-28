package overlay

// Original monochrome icons authored for arprt, under the repository license.
// Native 18-pixel cells share Home Video's height, 14-pixel ink span and
// bold battery strokes and three-pixel signal bars; padding alone would leave icons small.
const iconSize = 18

var batteries = [3][iconSize]uint32{
	{0, 0, 0x3fffc, 0x3fffc, 0x3000c, 0x3600c, 0x3600f, 0x3600f, 0x3600f, 0x3600f, 0x3600f, 0x3600f, 0x3600c, 0x3000c, 0x3fffc, 0x3fffc, 0, 0},
	{0, 0, 0x3fffc, 0x3fffc, 0x3000c, 0x3660c, 0x3660f, 0x3660f, 0x3660f, 0x3660f, 0x3660f, 0x3660f, 0x3660c, 0x3000c, 0x3fffc, 0x3fffc, 0, 0},
	{0, 0, 0x3fffc, 0x3fffc, 0x3000c, 0x3666c, 0x3666f, 0x3666f, 0x3666f, 0x3666f, 0x3666f, 0x3666f, 0x3666c, 0x3000c, 0x3fffc, 0x3fffc, 0, 0},
}

// Four rising, bottom-aligned reception bars. The level counts filled bars;
// inactive bars retain an outline so zero remains visible on a monochrome panel.
var wifi = [5][iconSize]uint32{
	{0, 0, 0x00007, 0x00005, 0x00005, 0x000e5, 0x000a5, 0x000a5, 0x01ca5, 0x014a5, 0x014a5, 0x394a5, 0x294a5, 0x294a5, 0x294a5, 0x39ce7, 0, 0},
	{0, 0, 0x00007, 0x00005, 0x00005, 0x000e5, 0x000a5, 0x000a5, 0x01ca5, 0x014a5, 0x014a5, 0x394a5, 0x394a5, 0x394a5, 0x394a5, 0x39ce7, 0, 0},
	{0, 0, 0x00007, 0x00005, 0x00005, 0x000e5, 0x000a5, 0x000a5, 0x01ca5, 0x01ca5, 0x01ca5, 0x39ca5, 0x39ca5, 0x39ca5, 0x39ca5, 0x39ce7, 0, 0},
	{0, 0, 0x00007, 0x00005, 0x00005, 0x000e5, 0x000e5, 0x000e5, 0x01ce5, 0x01ce5, 0x01ce5, 0x39ce5, 0x39ce5, 0x39ce5, 0x39ce5, 0x39ce7, 0, 0},
	{0, 0, 0x00007, 0x00007, 0x00007, 0x000e7, 0x000e7, 0x000e7, 0x01ce7, 0x01ce7, 0x01ce7, 0x39ce7, 0x39ce7, 0x39ce7, 0x39ce7, 0x39ce7, 0, 0},
}

// A lightning bolt replaces the level fill while indicating charging.
var charging = [iconSize]uint32{0, 0, 0x3fffc, 0x3fffc, 0x3030c, 0x3070c, 0x30e0f, 0x31e0f, 0x33fcf, 0x33fcf, 0x3078f, 0x3070f, 0x30e0c, 0x30c0c, 0x3fffc, 0x3fffc, 0, 0}

// Clockwise arrow prefixes the image render timestamp, distinguishing it from
// a live clock without adding a glyph to the vendored numeric font. The solid
// nine-pixel-high arrowhead and two-row break above the trailing arc keep its
// direction distinct at native size on a monochrome panel.
var update = [iconSize]uint32{0x0, 0x0, 0x60, 0xc70, 0x3ff8, 0x7ffc, 0xe07f, 0xc07e, 0xc07c, 0xc070, 0xc060, 0xc000, 0xe000, 0x7038, 0x3ff0, 0xfc0, 0x0, 0x0}

// Draw SLEEP in the same cell spacing and 14-pixel ink height as the time.
var sleepLetters = [...][7]uint8{
	{0b01111, 0b10000, 0b10000, 0b01110, 0b00001, 0b00001, 0b11110}, // S
	{0b10000, 0b10000, 0b10000, 0b10000, 0b10000, 0b10000, 0b11111}, // L
	{0b11111, 0b10000, 0b10000, 0b11110, 0b10000, 0b10000, 0b11111}, // E
	{0b11111, 0b10000, 0b10000, 0b11110, 0b10000, 0b10000, 0b11111}, // E
	{0b11110, 0b10001, 0b10001, 0b11110, 0b10000, 0b10000, 0b10000}, // P
}

const sleepLabelWidth = len(sleepLetters)*12 + 6

func sleepLabelPixel(x, y int) bool {
	letter, column := x/12, x%12
	if letter >= len(sleepLetters) || column >= 10 || y < 2 || y >= 16 {
		return false
	}
	return sleepLetters[letter][(y-2)/2]&(1<<uint(4-column/2)) != 0
}
