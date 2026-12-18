package kubai

import "github.com/egoist/mygo/style"

// DefaultColor is the accent icons take when Options.Color is unset.
var DefaultColor = style.Hex(defaultHex)

func colorRGB(c style.Color) rgb { return rgb{float64(c.R), float64(c.G), float64(c.B)} }
