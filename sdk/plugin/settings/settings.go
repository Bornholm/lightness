// Package settings holds the families of settings of the plugins: their
// declaration, the check of a value, and how the values of the instance and
// of a role combine. It depends on nothing of the server nor of go-plugin, so
// that both the SDK and the kernel of the server use it.
package settings

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/pkg/errors"
)

// Settings is the family a plugin adds to the policies: fields an
// administrator sets for the instance and for each role, from the
// administration pages. Each call receives the effective values of its
// caller, see Call.BindSettings. A published change applies from the next
// call on.
type Settings struct {
	// Label names the family in the administration pages.
	Label string `json:"label"`
	// Description says what the family governs, for the administrator.
	Description string  `json:"description,omitempty"`
	Fields      []Field `json:"fields"`
}

// FieldType is the kind of value of a field, and the control that edits it.
type FieldType string

const (
	// FieldBoolean is true or false.
	FieldBoolean FieldType = "boolean"
	// FieldInteger is a whole number, between Min and Max when they are set.
	FieldInteger FieldType = "integer"
	// FieldString is one line of text.
	FieldString FieldType = "string"
	// FieldChoice is one of Choices, by its value. Choices go from the
	// most open to the most strict: min keeps the first, max the last.
	FieldChoice FieldType = "choice"
	// FieldStrings is a list of lines of text.
	FieldStrings FieldType = "strings"
	// FieldListRule allows and denies values by pattern, as the families of
	// the policies do. "*" matches any sequence of characters.
	FieldListRule FieldType = "list_rule"
)

// Unit tells how the administration shows an integer.
type Unit string

const (
	UnitNone         Unit = ""
	UnitBytes        Unit = "bytes"
	UnitMilliseconds Unit = "milliseconds"
)

// Combine says how the value of the instance and the value of a role make
// the effective value of a field.
type Combine string

const (
	// CombineOverride: the role replaces the value of the instance, which
	// stands for the roles that set none. The default.
	CombineOverride Combine = "override"
	// CombineMin: the smaller value wins. The value of the instance is a
	// ceiling: a role may set less, never more. For a boolean, false is the
	// smaller; for a choice, the first of Choices.
	CombineMin Combine = "min"
	// CombineMax: the larger value wins. The value of the instance is a
	// floor.
	CombineMax Combine = "max"
	// CombineUnion: the lists of the instance and of the role add up, for
	// denials both must hold.
	CombineUnion Combine = "union"
)

// Choice is one value of a FieldChoice.
type Choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Field is one setting of the family.
type Field struct {
	// Name is the key of the value: lower case letters, digits and _,
	// starting with a letter.
	Name string `json:"name"`
	// Label names the field in the administration pages.
	Label string `json:"label"`
	// Help says what the field changes, for the administrator.
	Help string    `json:"help,omitempty"`
	Type FieldType `json:"type"`
	// Default is the value of a field neither the instance nor the role
	// sets. Its type is the type of the field: bool, an integer, string,
	// []string, or ListRule.
	Default any `json:"default,omitempty"`
	// Min and Max bound an integer.
	Min *int64 `json:"min,omitempty"`
	Max *int64 `json:"max,omitempty"`
	// Unit tells how the administration shows an integer.
	Unit Unit `json:"unit,omitempty"`
	// Choices are the values of a FieldChoice, from the most open to the
	// most strict.
	Choices []Choice `json:"choices,omitempty"`
	// Combine says how the instance and a role combine. Empty means
	// CombineOverride. A FieldListRule always combines as a list rule: see
	// ListRule.
	Combine Combine `json:"combine,omitempty"`
}

// ListRule is the value of a FieldListRule. A value is allowed when it
// matches Allow, or Allow is empty, and it matches no pattern of Deny.
//
// In an effective value, Bound holds the patterns the instance allows: a
// value outside them is denied whatever the role allows. The denials of the
// instance and of the role add up in Deny.
type ListRule struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
	Bound []string `json:"bound,omitempty"`
}

// Allows tells whether the rule allows value. Patterns and values compare
// without case.
// A trailing dot, the root of a fully qualified name, is not part of the
// comparison: "a.fr." is "a.fr".
func (r ListRule) Allows(value string) bool {
	value = strings.TrimSuffix(value, ".")

	if matchAny(r.Deny, value) {
		return false
	}

	if len(r.Bound) > 0 && !matchAny(r.Bound, value) {
		return false
	}

	return len(r.Allow) == 0 || matchAny(r.Allow, value)
}

func matchAny(patterns []string, value string) bool {
	for _, pattern := range patterns {
		if Match(pattern, value) {
			return true
		}
	}

	return false
}

// Match tells whether value matches pattern, without case. "*" matches any
// sequence of characters, the empty one included: "*.gouv.fr" matches
// "www.service-public.gouv.fr" but not "gouv.fr".
func Match(pattern, value string) bool {
	pattern = strings.ToLower(strings.TrimSuffix(pattern, "."))
	value = strings.ToLower(strings.TrimSuffix(value, "."))

	// Iterative wildcard matching, with backtracking to the last star.
	p, v, star, mark := 0, 0, -1, 0
	for v < len(value) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, v
			p++
		case p < len(pattern) && pattern[p] == value[v]:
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

	for p < len(pattern) && pattern[p] == '*' {
		p++
	}

	return p == len(pattern)
}

// Bounds of a declaration and of a value.
const (
	maxFields        = 64
	maxChoices       = 64
	maxLabelRunes    = 120
	maxHelpRunes     = 1000
	maxTextRunes     = 2000
	maxListItems     = 1000
	maxSettingsBytes = 256 << 10
)

var fieldName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// Check tells what is wrong with a family of settings, if anything.
// The server applies the same check, and refuses a plugin whose family is
// not valid.
func Check(settings Settings) error {
	if strings.TrimSpace(settings.Label) == "" || utf8.RuneCountInString(settings.Label) > maxLabelRunes {
		return errors.Errorf("settings: the label is required, %d characters at most", maxLabelRunes)
	}

	if utf8.RuneCountInString(settings.Description) > maxHelpRunes {
		return errors.Errorf("settings: the description holds %d characters at most", maxHelpRunes)
	}

	if len(settings.Fields) == 0 || len(settings.Fields) > maxFields {
		return errors.Errorf("settings: between 1 and %d fields", maxFields)
	}

	seen := make(map[string]bool, len(settings.Fields))
	for _, field := range settings.Fields {
		if err := checkField(field); err != nil {
			return errors.Errorf("settings: field %q: %v", field.Name, err)
		}

		if seen[field.Name] {
			return errors.Errorf("settings: field %q: declared twice", field.Name)
		}
		seen[field.Name] = true
	}

	return nil
}

func checkField(field Field) error {
	switch {
	case !fieldName.MatchString(field.Name):
		return errors.New("the name is lower case letters, digits and _, starting with a letter")
	case strings.TrimSpace(field.Label) == "" || utf8.RuneCountInString(field.Label) > maxLabelRunes:
		return errors.Errorf("the label is required, %d characters at most", maxLabelRunes)
	case utf8.RuneCountInString(field.Help) > maxHelpRunes:
		return errors.Errorf("the help holds %d characters at most", maxHelpRunes)
	}

	combine := field.Combine
	if combine == "" {
		combine = CombineOverride
	}

	allowed := map[FieldType][]Combine{
		FieldBoolean:  {CombineOverride, CombineMin, CombineMax},
		FieldInteger:  {CombineOverride, CombineMin, CombineMax},
		FieldString:   {CombineOverride},
		FieldChoice:   {CombineOverride, CombineMin, CombineMax},
		FieldStrings:  {CombineOverride, CombineUnion},
		FieldListRule: {CombineOverride},
	}

	combines, known := allowed[field.Type]
	if !known {
		return errors.Errorf("unknown type %q", field.Type)
	}

	ok := false
	for _, c := range combines {
		ok = ok || c == combine
	}
	if !ok {
		return errors.Errorf("a field of type %s cannot combine by %q", field.Type, field.Combine)
	}

	if field.Type != FieldInteger && (field.Min != nil || field.Max != nil || field.Unit != UnitNone) {
		return errors.New("only an integer has bounds and a unit")
	}

	switch field.Unit {
	case UnitNone, UnitBytes, UnitMilliseconds:
	default:
		return errors.Errorf("unknown unit %q", field.Unit)
	}

	if field.Min != nil && field.Max != nil && *field.Min > *field.Max {
		return errors.New("the minimum is above the maximum")
	}

	if field.Type == FieldChoice {
		if len(field.Choices) == 0 || len(field.Choices) > maxChoices {
			return errors.Errorf("between 1 and %d choices", maxChoices)
		}

		values := map[string]bool{}
		for _, choice := range field.Choices {
			if choice.Value == "" || strings.TrimSpace(choice.Label) == "" || values[choice.Value] {
				return errors.New("each choice has a value of its own and a label")
			}
			values[choice.Value] = true
		}
	} else if len(field.Choices) > 0 {
		return errors.New("only a choice has choices")
	}

	if field.Default == nil {
		return errors.New("the default is required")
	}

	raw, err := json.Marshal(field.Default)
	if err != nil {
		return errors.Wrap(err, "the default does not encode")
	}

	if err := ValidateValue(field, raw); err != nil {
		return errors.Wrap(err, "the default")
	}

	return nil
}

// ValidateValue tells what is wrong with a value of a field, as JSON, if
// anything. The server checks each value an administrator saves.
func ValidateValue(field Field, raw json.RawMessage) error {
	if len(raw) > maxSettingsBytes {
		return errors.New("the value is too large")
	}

	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()

	switch field.Type {
	case FieldBoolean:
		var v bool
		if err := decoder.Decode(&v); err != nil {
			return errors.New("a boolean is expected")
		}

	case FieldInteger:
		// A json.Number decodes from a string too: "4096" is not an integer.
		var n json.Number
		if bytes.HasPrefix(bytes.TrimSpace(raw), []byte(`"`)) || decoder.Decode(&n) != nil {
			return errors.New("an integer is expected")
		}

		v, err := n.Int64()
		if err != nil {
			return errors.New("an integer is expected")
		}

		if field.Min != nil && v < *field.Min {
			return errors.Errorf("%d at least", *field.Min)
		}
		if field.Max != nil && v > *field.Max {
			return errors.Errorf("%d at most", *field.Max)
		}

	case FieldString:
		var v string
		if err := decoder.Decode(&v); err != nil {
			return errors.New("a text is expected")
		}

		if err := checkText(v); err != nil {
			return err
		}

	case FieldChoice:
		var v string
		if err := decoder.Decode(&v); err != nil {
			return errors.New("a text is expected")
		}

		if choiceIndex(field, v) < 0 {
			return errors.Errorf("%q is not one of the choices", v)
		}

	case FieldStrings:
		var v []string
		if err := decoder.Decode(&v); err != nil {
			return errors.New("a list of texts is expected")
		}

		if err := checkList(v); err != nil {
			return err
		}

	case FieldListRule:
		var v ListRule
		if err := decoder.Decode(&v); err != nil {
			return errors.New("a rule with allow and deny is expected")
		}

		if len(v.Bound) > 0 {
			return errors.New("bound is computed, never set")
		}

		if err := checkList(v.Allow); err != nil {
			return errors.Wrap(err, "allow")
		}
		if err := checkList(v.Deny); err != nil {
			return errors.Wrap(err, "deny")
		}

	default:
		return errors.Errorf("unknown type %q", field.Type)
	}

	if decoder.More() {
		return errors.New("one value is expected")
	}

	return nil
}

func checkText(v string) error {
	if !utf8.ValidString(v) || strings.ContainsAny(v, "\x00\n\r") || utf8.RuneCountInString(v) > maxTextRunes {
		return errors.Errorf("one line of %d characters at most is expected", maxTextRunes)
	}

	return nil
}

func checkList(items []string) error {
	if len(items) > maxListItems {
		return errors.Errorf("%d items at most", maxListItems)
	}

	for _, item := range items {
		if strings.TrimSpace(item) == "" {
			return errors.New("an item is empty")
		}

		if err := checkText(item); err != nil {
			return err
		}
	}

	return nil
}

func choiceIndex(field Field, value string) int {
	for i, choice := range field.Choices {
		if choice.Value == value {
			return i
		}
	}

	return -1
}

// Effective combines the values of the instance and of a role into the
// effective values of every field, as one JSON object. A value missing from
// both takes the default of the field. A value that does not validate, left
// by an earlier version of the family, is ignored and named in ignored, as
// is a key that names no field. A caller that finds an instance value in
// ignored should refuse to go on: that value may have been a ceiling.
//
// For CombineMin and CombineMax, the value of the role, or the default, is
// bounded by the value of the instance, as the limits of the policies are.
func Effective(settings Settings, instance, role map[string]json.RawMessage) (json.RawMessage, []string, error) {
	out := make(map[string]json.RawMessage, len(settings.Fields))

	var ignored []string

	value := func(scope string, values map[string]json.RawMessage, field Field) json.RawMessage {
		raw, ok := values[field.Name]
		if !ok || len(raw) == 0 || string(raw) == "null" {
			return nil
		}

		if err := ValidateValue(field, raw); err != nil {
			ignored = append(ignored, scope+"."+field.Name)

			return nil
		}

		return raw
	}

	for _, field := range settings.Fields {
		fallback, err := json.Marshal(field.Default)
		if err != nil {
			return nil, nil, errors.Wrapf(err, "field %q: default", field.Name)
		}

		ofInstance := value("instance", instance, field)
		ofRole := value("role", role, field)

		combined, err := combine(field, fallback, ofInstance, ofRole)
		if err != nil {
			return nil, nil, errors.Wrapf(err, "field %q", field.Name)
		}

		out[field.Name] = combined
	}

	// A key of no field is a field this version removed or renamed: it may
	// have been a ceiling, so it is named too, in a stable order.
	for _, scope := range []struct {
		name   string
		values map[string]json.RawMessage
	}{{"instance", instance}, {"role", role}} {
		var stale []string
		for name, raw := range scope.values {
			if _, known := out[name]; !known && len(raw) > 0 && string(raw) != "null" {
				stale = append(stale, scope.name+"."+name)
			}
		}
		sort.Strings(stale)
		ignored = append(ignored, stale...)
	}

	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	return encoded, ignored, nil
}

func combine(field Field, fallback, instance, role json.RawMessage) (json.RawMessage, error) {
	if field.Type == FieldListRule {
		return combineRule(fallback, instance, role)
	}

	mode := field.Combine
	if mode == "" {
		mode = CombineOverride
	}

	switch mode {
	case CombineOverride:
		return first(role, instance, fallback), nil

	case CombineUnion:
		var merged []string

		lists := [][]byte{instance, role}
		if instance == nil && role == nil {
			lists = [][]byte{fallback}
		}

		seen := map[string]bool{}
		for _, raw := range lists {
			if raw == nil {
				continue
			}

			var items []string
			if err := json.Unmarshal(raw, &items); err != nil {
				return nil, errors.WithStack(err)
			}

			for _, item := range items {
				if !seen[item] {
					seen[item] = true
					merged = append(merged, item)
				}
			}
		}

		if merged == nil {
			merged = []string{}
		}

		encoded, err := json.Marshal(merged)

		return encoded, errors.WithStack(err)

	case CombineMin, CombineMax:
		base := first(role, fallback)
		if instance == nil {
			return base, nil
		}

		less, err := lessThan(field, base, instance)
		if err != nil {
			return nil, err
		}

		// min keeps the smaller of the two, max the larger.
		if (mode == CombineMin) == less {
			return base, nil
		}

		return instance, nil

	default:
		return nil, errors.Errorf("unknown combination %q", mode)
	}
}

// lessThan tells whether a is strictly smaller than b, in the order of the
// field: false before true, the order of Choices, the integers.
func lessThan(field Field, a, b json.RawMessage) (bool, error) {
	switch field.Type {
	case FieldBoolean:
		var x, y bool
		if err := json.Unmarshal(a, &x); err != nil {
			return false, errors.WithStack(err)
		}
		if err := json.Unmarshal(b, &y); err != nil {
			return false, errors.WithStack(err)
		}

		return !x && y, nil

	case FieldInteger:
		var x, y int64
		if err := json.Unmarshal(a, &x); err != nil {
			return false, errors.WithStack(err)
		}
		if err := json.Unmarshal(b, &y); err != nil {
			return false, errors.WithStack(err)
		}

		return x < y, nil

	case FieldChoice:
		var x, y string
		if err := json.Unmarshal(a, &x); err != nil {
			return false, errors.WithStack(err)
		}
		if err := json.Unmarshal(b, &y); err != nil {
			return false, errors.WithStack(err)
		}

		return choiceIndex(field, x) < choiceIndex(field, y), nil

	default:
		return false, errors.Errorf("a field of type %s has no order", field.Type)
	}
}

// combineRule makes the effective rule of a FieldListRule: the role's allow,
// or the instance's when the role sets none, bounded by the instance's
// allow, with the denials of both.
func combineRule(fallback, instance, role json.RawMessage) (json.RawMessage, error) {
	decode := func(raw json.RawMessage) (ListRule, error) {
		var rule ListRule
		if raw == nil {
			return rule, nil
		}

		err := json.Unmarshal(raw, &rule)

		return rule, errors.WithStack(err)
	}

	if instance == nil && role == nil {
		return fallback, nil
	}

	ofInstance, err := decode(instance)
	if err != nil {
		return nil, err
	}

	ofRole, err := decode(role)
	if err != nil {
		return nil, err
	}

	rule := ListRule{Allow: ofInstance.Allow, Deny: append(append([]string{}, ofInstance.Deny...), ofRole.Deny...)}

	if role != nil && len(ofRole.Allow) > 0 {
		rule.Allow = ofRole.Allow
		rule.Bound = ofInstance.Allow
	}

	encoded, err := json.Marshal(rule)

	return encoded, errors.WithStack(err)
}

func first(values ...json.RawMessage) json.RawMessage {
	for _, v := range values {
		if v != nil {
			return v
		}
	}

	return nil
}
