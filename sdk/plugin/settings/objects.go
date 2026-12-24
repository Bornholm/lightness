package settings

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pkg/errors"
)

// ObjectType is a kind of thing a plugin works on and people create in the
// pages of lightness: a collection of documents, for instance. lightness
// keeps the objects, shows their form, checks their values and decides who
// may use them. Each object also has a name, which the type does not declare.
type ObjectType struct {
	// ID names the type in the plugin: lower case letters, digits and _,
	// starting with a letter. It never changes: the objects refer to it.
	ID string `json:"id"`
	// Label and Plural name one object and several, in the pages.
	Label  string `json:"label"`
	Plural string `json:"plural"`
	// Description says what the objects are for.
	Description string `json:"description,omitempty"`
	// Scopes are where objects of this type may live.
	Scopes []ObjectScope `json:"scopes"`
	// ShareWarning is shown where an administrator gives a role the right to
	// use the objects.
	ShareWarning string `json:"share_warning,omitempty"`
	// AgentField names the text field that tells the agent when to use an
	// object. Its value follows the name of the object in the description of
	// the tools of this type. Optional.
	AgentField string        `json:"agent_field,omitempty"`
	Fields     []ObjectField `json:"fields"`
}

// ObjectScope says who an object belongs to.
type ObjectScope string

const (
	// ScopeInstance objects are created by an administrator, and used by the
	// roles the policies name.
	ScopeInstance ObjectScope = "instance"
	// ScopePersonal objects belong to the user who created them, and serve
	// nobody else.
	ScopePersonal ObjectScope = "personal"
)

// The types a field of an object has on top of the ones of the settings.
const (
	// FieldLocation is the ID of a read-only location, which the job of the
	// plugin may then read.
	FieldLocation FieldType = "location"
	// FieldPatterns is a list of path patterns, see MatchPath.
	FieldPatterns FieldType = "patterns"
	// FieldGroup is a list of items made of the same fields: the rules of a
	// collection, for instance.
	FieldGroup FieldType = "group"
)

// ObjectField is one value of an object. A FieldListRule belongs to the
// policies: an object has none.
type ObjectField struct {
	Name  string    `json:"name"`
	Label string    `json:"label"`
	Help  string    `json:"help,omitempty"`
	Type  FieldType `json:"type"`
	// Required refuses an empty text or list, and a missing location.
	Required bool `json:"required,omitempty"`
	// Default fills the form of a new object. The type of the field gives an
	// empty value without it.
	Default any      `json:"default,omitempty"`
	Min     *int64   `json:"min,omitempty"`
	Max     *int64   `json:"max,omitempty"`
	Unit    Unit     `json:"unit,omitempty"`
	Choices []Choice `json:"choices,omitempty"`
	// Fields are the fields of each item of a FieldGroup. A group holds no
	// group.
	Fields []ObjectField `json:"fields,omitempty"`
}

const (
	maxObjectTypes  = 16
	maxGroupItems   = 100
	maxPatterns     = 200
	maxPatternRunes = 1024
)

var objectTypeID = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)

// CheckObjectTypes tells what is wrong with the types a plugin declares, if
// anything. The server refuses a plugin whose types are not valid.
func CheckObjectTypes(types []ObjectType) error {
	if len(types) > maxObjectTypes {
		return errors.Errorf("objects: %d types at most", maxObjectTypes)
	}

	seen := map[string]bool{}
	for _, t := range types {
		if err := checkObjectType(t); err != nil {
			return errors.Errorf("objects: type %q: %v", t.ID, err)
		}
		if seen[t.ID] {
			return errors.Errorf("objects: type %q: declared twice", t.ID)
		}
		seen[t.ID] = true
	}

	return nil
}

func validLabel(label string) bool {
	return strings.TrimSpace(label) != "" && utf8.RuneCountInString(label) <= maxLabelRunes
}

func checkObjectType(t ObjectType) error {
	switch {
	case !objectTypeID.MatchString(t.ID):
		return errors.New("the ID is lower case letters, digits and _, starting with a letter, 31 characters at most")
	case !validLabel(t.Label) || !validLabel(t.Plural):
		return errors.Errorf("the label and the plural are required, %d characters at most", maxLabelRunes)
	case utf8.RuneCountInString(t.Description) > maxHelpRunes || utf8.RuneCountInString(t.ShareWarning) > maxHelpRunes:
		return errors.Errorf("the description and the warning hold %d characters at most", maxHelpRunes)
	case len(t.Scopes) == 0:
		return errors.New("at least one scope is required")
	}

	scopes := map[ObjectScope]bool{}
	for _, scope := range t.Scopes {
		if (scope != ScopeInstance && scope != ScopePersonal) || scopes[scope] {
			return errors.Errorf("unknown or repeated scope %q", scope)
		}
		scopes[scope] = true
	}

	if t.AgentField != "" && !slices.ContainsFunc(t.Fields, func(f ObjectField) bool { return f.Name == t.AgentField && f.Type == FieldString }) {
		return errors.Errorf("agent_field: no text field %q", t.AgentField)
	}

	return checkObjectFields(t.Fields, false)
}

func checkObjectFields(fields []ObjectField, inGroup bool) error {
	if len(fields) == 0 || len(fields) > maxFields {
		return errors.Errorf("between 1 and %d fields", maxFields)
	}

	seen := map[string]bool{}
	for _, field := range fields {
		if err := checkObjectField(field, inGroup); err != nil {
			return errors.Errorf("field %q: %v", field.Name, err)
		}
		if seen[field.Name] {
			return errors.Errorf("field %q: declared twice", field.Name)
		}
		seen[field.Name] = true
	}

	return nil
}

func checkObjectField(field ObjectField, inGroup bool) error {
	switch field.Type {
	case FieldBoolean, FieldInteger, FieldChoice:
		if field.Required {
			return errors.Errorf("a field of type %s always has a value: it cannot be required", field.Type)
		}
	}

	switch field.Type {
	case FieldBoolean, FieldInteger, FieldString, FieldChoice, FieldStrings:
		// The checks of a setting apply. It needs a default, an object
		// does not.
		setting := field.setting()
		if setting.Default = field.Default; setting.Default == nil {
			if err := json.Unmarshal(field.empty(), &setting.Default); err != nil {
				return errors.WithStack(err)
			}
		}

		return checkField(setting)

	case FieldLocation, FieldPatterns, FieldGroup:
	default:
		return errors.Errorf("unknown type %q", field.Type)
	}

	switch {
	case !fieldName.MatchString(field.Name):
		return errors.New("the name is lower case letters, digits and _, starting with a letter")
	case !validLabel(field.Label):
		return errors.Errorf("the label is required, %d characters at most", maxLabelRunes)
	case utf8.RuneCountInString(field.Help) > maxHelpRunes:
		return errors.Errorf("the help holds %d characters at most", maxHelpRunes)
	case field.Min != nil || field.Max != nil || field.Unit != UnitNone || len(field.Choices) > 0:
		return errors.Errorf("a field of type %s has no bounds, unit nor choices", field.Type)
	case field.Type != FieldGroup && len(field.Fields) > 0:
		return errors.New("only a group has fields")
	case field.Type != FieldPatterns && field.Default != nil:
		return errors.Errorf("a field of type %s has no default", field.Type)
	}

	if field.Type == FieldGroup {
		if inGroup {
			return errors.New("a group holds no group")
		}

		return checkObjectFields(field.Fields, true)
	}

	if field.Default != nil {
		raw, err := json.Marshal(field.Default)
		if err != nil {
			return errors.Wrap(err, "the default does not encode")
		}

		return errors.Wrap(validateObjectValue(field, raw, nil), "the default")
	}

	return nil
}

func (f ObjectField) setting() Field {
	return Field{Name: f.Name, Label: f.Label, Help: f.Help, Type: f.Type, Min: f.Min, Max: f.Max, Unit: f.Unit, Choices: f.Choices}
}

// empty is the value of a field nobody filled.
func (f ObjectField) empty() json.RawMessage {
	switch f.Type {
	case FieldBoolean:
		return json.RawMessage(`false`)
	case FieldInteger:
		// The closest to zero the bounds allow.
		value := int64(0)
		if f.Min != nil {
			value = max(value, *f.Min)
		}
		if f.Max != nil {
			value = min(value, *f.Max)
		}
		raw, _ := json.Marshal(value)

		return raw
	case FieldChoice:
		if len(f.Choices) > 0 {
			raw, _ := json.Marshal(f.Choices[0].Value)

			return raw
		}

		return json.RawMessage(`""`)
	case FieldStrings, FieldPatterns, FieldGroup:
		return json.RawMessage(`[]`)
	default:
		return json.RawMessage(`""`)
	}
}

// FieldError is a value an object may not have. Path names the field, with
// the place of the item in a group: "rules.2.location".
type FieldError struct {
	Path    string
	Code    FaultCode
	Message string
}

// FaultCode says what kind of fault a value has, for a page in another
// language than the messages.
type FaultCode string

const (
	// FaultInvalid is a value of the wrong type or out of its bounds.
	FaultInvalid FaultCode = "invalid"
	// FaultRequired is a missing value.
	FaultRequired FaultCode = "required"
	// FaultTooMany is a list with too many items.
	FaultTooMany FaultCode = "too_many"
	// FaultPattern is a path pattern that is not valid.
	FaultPattern FaultCode = "pattern"
	// FaultUnknown is a value of a field the type does not have.
	FaultUnknown FaultCode = "unknown"
)

type fault struct {
	code    FaultCode
	message string
}

func (f *fault) Error() string { return f.message }

func newFieldError(path string, err error) *FieldError {
	var f *fault
	if errors.As(err, &f) {
		return &FieldError{Path: path, Code: f.code, Message: f.message}
	}

	return &FieldError{Path: path, Code: FaultInvalid, Message: err.Error()}
}

func (e *FieldError) Error() string { return e.Path + ": " + e.Message }

// NormalizeObject checks the values of an object and returns them complete: a
// field without a value takes its default. A field the type does not declare
// is refused. The locations the values name come back in order, each once.
// The error is a *FieldError when a field is at fault.
func NormalizeObject(t ObjectType, values json.RawMessage) (json.RawMessage, []string, error) {
	if len(values) > maxSettingsBytes {
		return nil, nil, errors.New("the values are too large")
	}

	locations := &locationSet{seen: map[string]bool{}}

	out, err := normalizeFields(t.Fields, values, "", locations)
	if err != nil {
		return nil, nil, err
	}

	return out, locations.ids, nil
}

type locationSet struct {
	ids  []string
	seen map[string]bool
}

func (l *locationSet) add(id string) {
	if id != "" && !l.seen[id] {
		l.seen[id] = true
		l.ids = append(l.ids, id)
	}
}

func normalizeFields(fields []ObjectField, raw json.RawMessage, path string, locations *locationSet) (json.RawMessage, error) {
	var values map[string]json.RawMessage
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &values); err != nil {
			return nil, &FieldError{Path: strings.TrimSuffix(path, "."), Code: FaultInvalid, Message: "an object is expected"}
		}
	}

	out := make(map[string]json.RawMessage, len(fields))
	for _, field := range fields {
		value, given := values[field.Name]
		delete(values, field.Name)

		if !given || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			value = field.empty()
			if field.Default != nil {
				encoded, err := json.Marshal(field.Default)
				if err != nil {
					return nil, errors.WithStack(err)
				}
				value = encoded
			}
		}

		if field.Type == FieldGroup {
			items, err := normalizeGroup(field, value, path+field.Name, locations)
			if err != nil {
				return nil, err
			}
			out[field.Name] = items

			continue
		}

		if err := validateObjectValue(field, value, locations); err != nil {
			return nil, newFieldError(path+field.Name, err)
		}
		out[field.Name] = value
	}

	for name := range values {
		return nil, &FieldError{Path: path + name, Code: FaultUnknown, Message: "unknown field"}
	}

	encoded, err := json.Marshal(out)

	return encoded, errors.WithStack(err)
}

func normalizeGroup(field ObjectField, raw json.RawMessage, path string, locations *locationSet) (json.RawMessage, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, &FieldError{Path: path, Code: FaultInvalid, Message: "a list is expected"}
	}

	switch {
	case len(items) == 0 && field.Required:
		return nil, &FieldError{Path: path, Code: FaultRequired, Message: "at least one item is required"}
	case len(items) > maxGroupItems:
		return nil, &FieldError{Path: path, Code: FaultTooMany, Message: errors.Errorf("%d items at most", maxGroupItems).Error()}
	}

	out := make([]json.RawMessage, 0, len(items))
	for i, item := range items {
		normalized, err := normalizeFields(field.Fields, item, path+"."+strconv.Itoa(i)+".", locations)
		if err != nil {
			return nil, err
		}
		out = append(out, normalized)
	}

	encoded, err := json.Marshal(out)

	return encoded, errors.WithStack(err)
}

// validateObjectValue checks a value of a field that is not a group.
func validateObjectValue(field ObjectField, raw json.RawMessage, locations *locationSet) error {
	switch field.Type {
	case FieldLocation:
		var id string
		if err := json.Unmarshal(raw, &id); err != nil {
			return errors.New("the ID of a location is expected")
		}
		if err := checkText(id); err != nil {
			return err
		}
		if id == "" && field.Required {
			return &fault{FaultRequired, "a location is required"}
		}
		if locations != nil {
			locations.add(id)
		}

		return nil

	case FieldPatterns:
		var patterns []string
		if err := json.Unmarshal(raw, &patterns); err != nil {
			return errors.New("a list of patterns is expected")
		}
		if len(patterns) == 0 && field.Required {
			return &fault{FaultRequired, "at least one pattern is required"}
		}
		if len(patterns) > maxPatterns {
			return &fault{FaultTooMany, errors.Errorf("%d patterns at most", maxPatterns).Error()}
		}
		for _, pattern := range patterns {
			if err := CheckPathPattern(pattern); err != nil {
				return &fault{FaultPattern, errors.Errorf("%q: %v", pattern, err).Error()}
			}
		}

		return nil
	}

	if err := ValidateValue(field.setting(), raw); err != nil {
		return err
	}
	if !field.Required {
		return nil
	}

	switch field.Type {
	case FieldString:
		var text string
		if json.Unmarshal(raw, &text) == nil && strings.TrimSpace(text) == "" {
			return &fault{FaultRequired, "a text is required"}
		}
	case FieldStrings:
		var items []string
		if json.Unmarshal(raw, &items) == nil && len(items) == 0 {
			return &fault{FaultRequired, "at least one item is required"}
		}
	}

	return nil
}

// CheckPathPattern tells what is wrong with a path pattern, if anything.
func CheckPathPattern(pattern string) error {
	if pattern == "" || !utf8.ValidString(pattern) || utf8.RuneCountInString(pattern) > maxPatternRunes {
		return errors.Errorf("a pattern of 1 to %d characters is expected", maxPatternRunes)
	}
	for _, c := range pattern {
		if c == '\\' || c < 0x20 || c == 0x7f {
			return errors.New("a pattern holds no backslash nor control character")
		}
	}

	for _, segment := range strings.Split(pattern, "/") {
		switch {
		case segment == "" || segment == "." || segment == "..":
			return errors.New("a pattern is relative, without empty segment, . nor ..")
		case strings.Contains(segment, "**") && segment != "**":
			return errors.New("** stands for whole directories: put it between two /")
		}
	}

	return nil
}

// MatchPath tells whether the path of a file matches a pattern, without case.
// "*" matches any characters of one segment, "?" one of them, and a segment
// "**" any number of directories, none included. "Projets/**" matches every
// file under Projets, at any depth; "**/*.md" every Markdown file, the ones of
// the root included.
func MatchPath(pattern, path string) bool {
	reach := reachSegments(pattern, path)

	return reach[len(reach)-1]
}

// MatchUnder tells whether a file under a directory, at any depth, may match a
// pattern: a listing leaves out the directories where none does.
func MatchUnder(pattern, dir string) bool {
	reach := reachSegments(pattern, dir)

	// Something of the pattern is left for the names under the directory.
	return slices.Contains(reach[:len(reach)-1], true)
}

// reachSegments keeps, for each segment of the path, the parts of the pattern
// that may come next: its time does not explode with several "**". The last
// item tells whether the whole pattern matches the whole path.
func reachSegments(wanted, name string) []bool {
	pattern, path := strings.Split(strings.ToLower(wanted), "/"), strings.Split(strings.ToLower(name), "/")

	// reach[i] tells whether pattern[:i] matches the segments read so far.
	reach := make([]bool, len(pattern)+1)
	reach[0] = true
	open := func() {
		for i, part := range pattern {
			if reach[i] && part == "**" {
				reach[i+1] = true
			}
		}
	}
	open()

	for _, segment := range path {
		next := make([]bool, len(pattern)+1)
		for i, part := range pattern {
			if !reach[i] {
				continue
			}
			if part == "**" {
				next[i] = true
			} else if matchSegment(part, segment) {
				next[i+1] = true
			}
		}
		reach = next
		open()
	}

	return reach
}

func matchSegment(pattern, value string) bool {
	runes, text := []rune(pattern), []rune(value)

	p, v, star, mark := 0, 0, -1, 0
	for v < len(text) {
		switch {
		case p < len(runes) && runes[p] == '*':
			star, mark = p, v
			p++
		case p < len(runes) && (runes[p] == '?' || runes[p] == text[v]):
			p++
			v++
		case star >= 0:
			p = star + 1
			mark++
			v = mark
		default:
			return false
		}
	}

	for p < len(runes) && runes[p] == '*' {
		p++
	}

	return p == len(runes)
}
