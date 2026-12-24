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

	ObjectType  = settings.ObjectType
	ObjectField = settings.ObjectField
	ObjectScope = settings.ObjectScope
)

const (
	FieldBoolean  = settings.FieldBoolean
	FieldInteger  = settings.FieldInteger
	FieldString   = settings.FieldString
	FieldChoice   = settings.FieldChoice
	FieldStrings  = settings.FieldStrings
	FieldListRule = settings.FieldListRule

	// For the fields of an ObjectType only.
	FieldLocation = settings.FieldLocation
	FieldPatterns = settings.FieldPatterns
	FieldGroup    = settings.FieldGroup

	ScopeInstance = settings.ScopeInstance
	ScopePersonal = settings.ScopePersonal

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

// CheckObjectTypes tells what is wrong with the types of objects, if anything.
func CheckObjectTypes(types []ObjectType) error { return settings.CheckObjectTypes(types) }

// MatchPath tells whether the path of a file matches a pattern of a
// FieldPatterns, see settings.MatchPath.
func MatchPath(pattern, path string) bool { return settings.MatchPath(pattern, path) }

// MatchUnder tells whether a file under a directory may match a pattern, see
// settings.MatchUnder.
func MatchUnder(pattern, dir string) bool { return settings.MatchUnder(pattern, dir) }

// Match tells whether value matches pattern, see settings.Match.
func Match(pattern, value string) bool { return settings.Match(pattern, value) }
