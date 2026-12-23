package view

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/sdk/plugin/settings"
)

// ObjectInput is one control of the form of an object, or one group.
type ObjectInput struct {
	Field settings.ObjectField
	// Path is the place of the value: "description", "rules.0.location".
	Path string
	// Text is the value of every control but a checkbox: one item per line
	// for a list.
	Text    string
	Checked bool
	// Items are the items of a group.
	Items [][]ObjectInput
	// Fault says what is wrong, empty when nothing is.
	Fault string
}

// ID is the identifier of the control in the page.
func (i ObjectInput) ID() string { return "f-" + strings.ReplaceAll(i.Path, ".", "-") }

// ObjectInputs builds the form of an object from its values, a JSON object
// that may be incomplete or wrong. fault is the refused value, if any.
func ObjectInputs(fields []settings.ObjectField, values json.RawMessage, fault *service.PluginObjectError) []ObjectInput {
	return objectInputs(fields, values, "", fault)
}

func objectInputs(fields []settings.ObjectField, raw json.RawMessage, prefix string, fault *service.PluginObjectError) []ObjectInput {
	var values map[string]json.RawMessage
	_ = json.Unmarshal(raw, &values)

	inputs := make([]ObjectInput, 0, len(fields))
	for _, field := range fields {
		value, given := values[field.Name]
		if !given && field.Default != nil {
			value, _ = json.Marshal(field.Default)
		}

		input := ObjectInput{Field: field, Path: prefix + field.Name}
		if fault != nil && fault.Path == input.Path {
			input.Fault = ObjectFault(fault, field)
		}

		switch field.Type {
		case settings.FieldGroup:
			var items []json.RawMessage
			_ = json.Unmarshal(value, &items)
			// A group that needs an item shows its first one.
			if len(items) == 0 && field.Required {
				items = append(items, json.RawMessage(`{}`))
			}
			for i, item := range items {
				input.Items = append(input.Items, objectInputs(field.Fields, item, input.Path+"."+strconv.Itoa(i)+".", fault))
			}

		case settings.FieldBoolean:
			_ = json.Unmarshal(value, &input.Checked)

		case settings.FieldStrings, settings.FieldPatterns:
			var lines []string
			_ = json.Unmarshal(value, &lines)
			input.Text = strings.Join(lines, "\n")

		default:
			// A number, or a text a former form could not read as one.
			if json.Unmarshal(value, &input.Text) != nil {
				input.Text = string(value)
			}
		}

		inputs = append(inputs, input)
	}

	return inputs
}

// ObjectFault says in French what is wrong with a value.
func ObjectFault(fault *service.PluginObjectError, field settings.ObjectField) string {
	switch fault.Code {
	case settings.FaultRequired:
		return "Ce champ est obligatoire."
	case settings.FaultTooMany:
		return "Cette liste est trop longue."
	case settings.FaultPattern:
		return "Un motif est refusé. Écrivez un chemin relatif, sans « .. ». « ** » remplace des dossiers entiers et s'écrit seul entre deux « / »."
	case settings.FaultUnknown:
		return "Le plugin ne connaît plus ce champ."
	case service.FaultName:
		return "Donnez un nom de 120 caractères au plus."
	case service.FaultTooMany:
		return "Vous avez atteint le nombre maximal d'objets. Supprimez-en un pour en créer un autre."
	case service.FaultLocation:
		return "Un emplacement de cet objet n'existe plus."
	}

	if field.Type == settings.FieldInteger {
		switch {
		case field.Min != nil && field.Max != nil:
			return "Donnez un nombre entier entre " + strconv.FormatInt(*field.Min, 10) + " et " + strconv.FormatInt(*field.Max, 10) + "."
		case field.Min != nil:
			return "Donnez un nombre entier, " + strconv.FormatInt(*field.Min, 10) + " au moins."
		case field.Max != nil:
			return "Donnez un nombre entier, " + strconv.FormatInt(*field.Max, 10) + " au plus."
		}

		return "Donnez un nombre entier."
	}

	return "Cette valeur est refusée."
}

func objectState(state string) (string, string) {
	switch state {
	case "ready":
		return "À jour", "yes"
	case "working":
		return "En cours", "muted"
	case "warning":
		return "À vérifier", "warn-text"
	case "error":
		return "En erreur", "no"
	default:
		return "Jamais traité", "muted"
	}
}

func counterText(counter model.PluginCounter) string {
	if counter.Bytes {
		return counter.Label + " : " + Bytes(counter.Value)
	}

	return counter.Label + " : " + strconv.FormatInt(counter.Value, 10)
}

func shortDate(at time.Time) string { return at.Local().Format("02/01/2006 15:04") }

// interval says how often a job runs.
func interval(d time.Duration) string {
	switch {
	case d == time.Hour:
		return "toutes les heures"
	case d == 24*time.Hour:
		return "tous les jours"
	case d%(24*time.Hour) == 0:
		return "tous les " + strconv.Itoa(int(d/(24*time.Hour))) + " jours"
	case d%time.Hour == 0:
		return "toutes les " + strconv.Itoa(int(d/time.Hour)) + " heures"
	case d == time.Minute:
		return "toutes les minutes"
	case d%time.Minute == 0:
		return "toutes les " + strconv.Itoa(int(d/time.Minute)) + " minutes"
	default:
		return "toutes les " + strconv.Itoa(int(d/time.Second)) + " secondes"
	}
}
