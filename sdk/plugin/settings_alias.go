package plugin

import "github.com/bornholm/lightness/sdk/plugin/settings"

// The family of settings of a plugin, see package settings. The names stay
// here so that a plugin imports this package alone.
type (
	Settings  = settings.Settings
	Field     = settings.Field
	FieldType = settings.FieldType
	Unit      = settings.Unit
	Combine   = settings.Combine
	Choice    = settings.Choice
	ListRule  = settings.ListRule
)

const (
	FieldBoolean  = settings.FieldBoolean
	FieldInteger  = settings.FieldInteger
	FieldString   = settings.FieldString
	FieldChoice   = settings.FieldChoice
	FieldStrings  = settings.FieldStrings
	FieldListRule = settings.FieldListRule

	UnitNone         = settings.UnitNone
	UnitBytes        = settings.UnitBytes
	UnitMilliseconds = settings.UnitMilliseconds

	CombineOverride = settings.CombineOverride
	CombineMin      = settings.CombineMin
	CombineMax      = settings.CombineMax
	CombineUnion    = settings.CombineUnion
)

// CheckSettings tells what is wrong with a family of settings, if anything.
func CheckSettings(s Settings) error { return settings.Check(s) }

// Match tells whether value matches pattern, see settings.Match.
func Match(pattern, value string) bool { return settings.Match(pattern, value) }
