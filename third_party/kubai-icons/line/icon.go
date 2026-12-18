// Package line provides animated Kubai line icons for mygo.
package line

import "github.com/kubai087/kubai-icons/packages/mygo/internal/flat"

// Icon is shared by every call to an icon function.
type Icon = flat.Icon

// Options controls the appearance and hover state of one view.
type Options = flat.Options

// Variant is how a line icon is drawn.
type Variant = flat.Variant

// Trigger drives one-shot click/press animations across View rebuilds.
type Trigger = flat.Trigger

const (
	// Outline draws lines in one color.
	Outline = flat.Outline
	// LineDuo draws the inner and key parts in the light tone, under the dark lines.
	LineDuo = flat.LineDuo
	// Fill fills closed shapes and knocks out their details.
	Fill = flat.Fill
	// SolidTint draws the dark lines over areas filled in a light tone.
	SolidTint = flat.SolidTint
)
