package view

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/sdk/plugin/settings"
)

// PluginFamily is the family of settings of one plugin, laid out for the
// form of a policy.
type PluginFamily struct {
	Plugin      string
	Label       string
	Description string
	Fields      []PluginSetting
	// Removed are the keys saved for fields the plugin no longer declares,
	// in order: the next save drops them.
	Removed []string
	// Blocks tells that a stale or removed value of the instance refuses
	// every call of the plugin until the policy is saved again.
	Blocks bool
}

// PluginSetting is one field of a family, in the control that edits it.
type PluginSetting struct {
	// Name is the name of the control in the form; a rule has two,
	// Name+".allow" and Name+".deny".
	Name  string
	Label string
	Help  string
	// Rule tells how the instance and the roles combine, for this scope.
	Rule string
	// Control is select, number, text, lines or rule.
	Control     string
	Value       string
	Allow       string
	Deny        string
	Placeholder string
	Unit        string
	Step        string
	Min         string
	Max         string
	Options     []PluginOption
	// Changed tells the draft differs from the published version, which
	// said Was.
	Changed bool
	Was     string
	// Now is the value of the draft as the page says it.
	Now string
	// Stale is a value saved for the field that the plugin no longer
	// accepts, as JSON: it is ignored, and the next save drops it.
	Stale string
}

// PluginOption is one option of a select.
type PluginOption struct {
	Value    string
	Label    string
	Selected bool
}

// SettingName is the name of the control of a field in the form of a policy.
func SettingName(plugin, field string) string {
	return "plugin." + plugin + "." + field
}

// FamilyMarker is the name of the hidden field that says the form showed
// the family of plugin. A form posted without it keeps the stored values:
// the family was not known yet when the form was drawn.
func FamilyMarker(plugin string) string {
	return "plugin." + plugin
}

// IntegerScale returns the unit an integer field is typed in, and how many
// of its base unit one of it holds.
func IntegerScale(field settings.Field) (string, float64) {
	switch field.Unit {
	case settings.UnitMilliseconds:
		return "s", 1000
	case settings.UnitBytes:
		reference := defaultInt(field)
		if field.Max != nil && reference == 0 {
			reference = *field.Max
		}

		switch {
		case reference >= 1<<20:
			return "Mio", 1 << 20
		case reference >= 1<<10:
			return "Kio", 1 << 10
		default:
			return "octets", 1
		}
	default:
		return "", 1
	}
}

func defaultInt(field settings.Field) int64 {
	raw, err := json.Marshal(field.Default)
	if err != nil {
		return 0
	}

	var v int64
	_ = json.Unmarshal(raw, &v)

	return v
}

// PluginFamilies lays the families of the plugins out for the form: now is
// the document being edited, base the published one.
func PluginFamilies(scope model.PolicyScope, families map[string]settings.Settings, order []string, now, base model.PolicyDocument, hasBase bool) []PluginFamily {
	out := make([]PluginFamily, 0, len(order))

	for _, id := range order {
		family := families[id]
		f := PluginFamily{Plugin: id, Label: family.Label, Description: family.Description}

		for _, field := range family.Fields {
			setting := newPluginSetting(scope, id, field, now.Plugins[id][field.Name])
			setting.Now = shownValue(field, now.Plugins[id][field.Name])

			if hasBase {
				was := base.Plugins[id][field.Name]
				if shownValue(field, now.Plugins[id][field.Name]) != shownValue(field, was) {
					setting.Changed = true
					setting.Was = shownValue(field, was)
				}
			}

			f.Fields = append(f.Fields, setting)
			if setting.Stale != "" && scope == model.ScopeInstance {
				f.Blocks = true
			}
		}

		declared := map[string]bool{}
		for _, field := range family.Fields {
			declared[field.Name] = true
		}
		for name, raw := range now.Plugins[id] {
			if !declared[name] && len(raw) > 0 && string(raw) != "null" {
				f.Removed = append(f.Removed, name)
			}
		}
		sort.Strings(f.Removed)
		if len(f.Removed) > 0 && scope == model.ScopeInstance {
			f.Blocks = true
		}

		out = append(out, f)
	}

	return out
}

func newPluginSetting(scope model.PolicyScope, plugin string, field settings.Field, raw json.RawMessage) PluginSetting {
	s := PluginSetting{
		Name: SettingName(plugin, field.Name), Label: field.Label, Help: field.Help,
		Rule: combineRule(scope, field),
	}

	// A value an earlier family accepted and this one does not shows as
	// not set: saving the form drops it.
	if len(raw) > 0 && settings.ValidateValue(field, raw) != nil {
		s.Stale = string(raw)
		if len(s.Stale) > 80 {
			s.Stale = s.Stale[:80] + "…"
		}

		raw = nil
	}

	fallback, _ := json.Marshal(field.Default)

	switch field.Type {
	case settings.FieldBoolean:
		s.Control = "select"
		s.Options = []PluginOption{
			{Value: "", Label: "Défaut : " + shownValue(field, fallback)},
			{Value: "true", Label: "Oui"},
			{Value: "false", Label: "Non"},
		}
		markSelected(s.Options, string(raw))

	case settings.FieldChoice:
		s.Control = "select"
		s.Options = []PluginOption{{Value: "", Label: "Défaut : " + shownValue(field, fallback)}}
		for _, choice := range field.Choices {
			s.Options = append(s.Options, PluginOption{Value: choice.Value, Label: choice.Label})
		}

		var v string
		if raw != nil && json.Unmarshal(raw, &v) == nil {
			markSelected(s.Options, v)
		} else {
			markSelected(s.Options, "")
		}

	case settings.FieldInteger:
		unit, scale := IntegerScale(field)
		s.Control, s.Unit = "number", unit
		s.Step = "1"
		if scale != 1 {
			s.Step = "any"
		}
		s.Placeholder = inUnit(defaultInt(field), scale)
		if s.Placeholder == "" {
			s.Placeholder = "0"
		}
		if field.Min != nil {
			s.Min = strconv.FormatFloat(float64(*field.Min)/scale, 'f', -1, 64)
		}
		if field.Max != nil {
			s.Max = strconv.FormatFloat(float64(*field.Max)/scale, 'f', -1, 64)
		}

		var v int64
		if raw != nil && json.Unmarshal(raw, &v) == nil {
			s.Value = strconv.FormatFloat(float64(v)/scale, 'f', -1, 64)
		}

	case settings.FieldString:
		s.Control = "text"
		_ = json.Unmarshal(fallback, &s.Placeholder)
		if raw != nil {
			_ = json.Unmarshal(raw, &s.Value)
		}

	case settings.FieldStrings:
		s.Control = "lines"
		var def, v []string
		_ = json.Unmarshal(fallback, &def)
		s.Placeholder = strings.Join(def, "\n")
		if raw != nil {
			_ = json.Unmarshal(raw, &v)
		}
		s.Value = strings.Join(v, "\n")

	case settings.FieldListRule:
		s.Control = "rule"
		var rule settings.ListRule
		if raw != nil {
			_ = json.Unmarshal(raw, &rule)
		}
		s.Allow, s.Deny = strings.Join(rule.Allow, "\n"), strings.Join(rule.Deny, "\n")
	}

	return s
}

func markSelected(options []PluginOption, value string) {
	for i := range options {
		options[i].Selected = options[i].Value == value
	}
}

// shownValue is a value of a field as the page says it, "défaut" when it is
// not set.
func shownValue(field settings.Field, raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" || settings.ValidateValue(field, raw) != nil {
		return "défaut"
	}

	switch field.Type {
	case settings.FieldBoolean:
		if string(raw) == "true" {
			return "oui"
		}

		return "non"

	case settings.FieldChoice:
		var v string
		_ = json.Unmarshal(raw, &v)
		for _, choice := range field.Choices {
			if choice.Value == v {
				return choice.Label
			}
		}

		return v

	case settings.FieldInteger:
		var v int64
		_ = json.Unmarshal(raw, &v)
		unit, scale := IntegerScale(field)
		shown := strconv.FormatFloat(float64(v)/scale, 'f', -1, 64)
		if unit != "" {
			shown += " " + unit
		}

		return shown

	case settings.FieldString:
		var v string
		_ = json.Unmarshal(raw, &v)

		return strconv.Quote(v)

	case settings.FieldStrings:
		var v []string
		_ = json.Unmarshal(raw, &v)
		if len(v) == 0 {
			return "aucun"
		}

		return strings.Join(v, ", ")

	case settings.FieldListRule:
		var rule settings.ListRule
		_ = json.Unmarshal(raw, &rule)

		var parts []string
		if len(rule.Allow) > 0 {
			parts = append(parts, "autorise "+strings.Join(rule.Allow, ", "))
		}
		if len(rule.Deny) > 0 {
			parts = append(parts, "interdit "+strings.Join(rule.Deny, ", "))
		}
		if len(parts) == 0 {
			return "tout"
		}

		return strings.Join(parts, " ; ")
	}

	return string(raw)
}

// combineRule says how the value typed here combines with the other level.
func combineRule(scope model.PolicyScope, field settings.Field) string {
	instance := scope == model.ScopeInstance

	if field.Type == settings.FieldListRule {
		if instance {
			return "Aucun rôle ne sort de ce qui est autorisé ici. Interdire l'emporte toujours."
		}

		return "Restreint ce que l'instance autorise. Vide : la liste de l'instance. Interdire l'emporte toujours."
	}

	mode := field.Combine
	if mode == "" {
		mode = settings.CombineOverride
	}

	switch {
	case mode == settings.CombineOverride && instance:
		return "Vaut pour les rôles qui n'en fixent pas."
	case mode == settings.CombineOverride:
		return "Remplace la valeur de l'instance."
	case mode == settings.CombineUnion && instance:
		return "S'ajoute aux valeurs de chaque rôle."
	case mode == settings.CombineUnion:
		return "S'ajoute aux valeurs de l'instance."
	}

	ceiling := mode == settings.CombineMin

	switch field.Type {
	case settings.FieldBoolean:
		switch {
		case ceiling && instance:
			return "Non ici l'interdit à tous les rôles."
		case ceiling:
			return "Sans effet si l'instance dit non."
		case instance:
			return "Oui ici l'impose à tous les rôles."
		default:
			return "Sans effet si l'instance dit oui."
		}

	case settings.FieldChoice:
		switch {
		case ceiling && instance:
			return "Aucun rôle ne va plus bas dans la liste que ce choix."
		case ceiling:
			return "Jamais plus bas dans la liste que le choix de l'instance."
		case instance:
			return "Aucun rôle ne reste plus haut dans la liste que ce choix."
		default:
			return "Jamais plus haut dans la liste que le choix de l'instance."
		}

	default:
		switch {
		case ceiling && instance:
			return "Plafond de tous les rôles."
		case ceiling:
			return "Jamais au-dessus de la valeur de l'instance."
		case instance:
			return "Plancher de tous les rôles."
		default:
			return "Jamais sous la valeur de l'instance."
		}
	}
}

// ParseSetting reads the value of a field from the strings of the form. It
// returns nil when the field is left empty: not set at this level.
func ParseSetting(field settings.Field, value, allow, deny string) (json.RawMessage, error) {
	value = strings.TrimSpace(value)

	var v any

	switch field.Type {
	case settings.FieldBoolean, settings.FieldChoice, settings.FieldString:
		if value == "" {
			return nil, nil
		}

		switch field.Type {
		case settings.FieldBoolean:
			v = value == "true"
		default:
			v = value
		}

	case settings.FieldInteger:
		if value == "" {
			return nil, nil
		}

		unit, scale := IntegerScale(field)

		number, err := strconv.ParseFloat(strings.ReplaceAll(value, ",", "."), 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) || math.Abs(number*scale) > 1<<62 {
			return nil, settingError("un nombre est attendu")
		}

		// A decimal makes sense in a larger unit, 0.5 Mio, not in the base
		// one: 1.5 results is refused, not rounded.
		if scale == 1 && number != math.Trunc(number) {
			return nil, settingError("un nombre entier est attendu")
		}

		n := int64(math.Round(number * scale))

		bound := func(b int64) string {
			shown := strconv.FormatFloat(float64(b)/scale, 'f', -1, 64)
			if unit != "" {
				shown += " " + unit
			}

			return shown
		}

		if field.Min != nil && n < *field.Min {
			return nil, settingError("au moins " + bound(*field.Min))
		}
		if field.Max != nil && n > *field.Max {
			return nil, settingError("au plus " + bound(*field.Max))
		}

		v = n

	case settings.FieldStrings:
		lines := splitSettingLines(value)
		if len(lines) == 0 {
			return nil, nil
		}

		v = lines

	case settings.FieldListRule:
		rule := settings.ListRule{Allow: splitSettingLines(allow), Deny: splitSettingLines(deny)}
		if len(rule.Allow) == 0 && len(rule.Deny) == 0 {
			return nil, nil
		}

		v = rule
	}

	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}

	if err := settings.ValidateValue(field, raw); err != nil {
		switch field.Type {
		case settings.FieldChoice:
			return nil, settingError("ce choix n'existe pas")
		case settings.FieldString:
			return nil, settingError("une ligne de 2000 caractères au plus est attendue")
		default:
			return nil, settingError("1000 lignes au plus, de 2000 caractères chacune")
		}
	}

	return raw, nil
}

type settingError string

func (e settingError) Error() string { return string(e) }

// splitSettingLines keeps the non-empty lines, each once, in order.
func splitSettingLines(s string) []string {
	var out []string

	seen := map[string]bool{}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}

	return out
}
