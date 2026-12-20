// Command settings is a test plugin with a family of settings: test.settings
// answers the effective settings it received, the turn and the settings of
// its descriptor, so a test can follow a value from the administration pages
// to the plugin.
package main

import (
	"context"
	"encoding/json"

	"github.com/bornholm/lightness/sdk/plugin"
)

func bound(v int64) *int64 { return &v }

func main() {
	plugin.ServePlugin(plugin.Plugin{
		Settings: &plugin.Settings{
			Label:       "Réglages d'essai",
			Description: "Un plugin d'essai, qui rend les réglages qu'il reçoit.",
			Fields: []plugin.Field{
				{Name: "enabled", Label: "Activé", Help: "Un interrupteur.", Type: plugin.FieldBoolean, Default: true, Combine: plugin.CombineMin},
				{Name: "max_bytes", Label: "Taille maximale", Help: "Un plafond.", Type: plugin.FieldInteger, Default: 1 << 20, Min: bound(1), Max: bound(1 << 30), Unit: plugin.UnitBytes, Combine: plugin.CombineMin},
				{Name: "level", Label: "Niveau", Type: plugin.FieldChoice, Default: "moderate", Combine: plugin.CombineMax, Choices: []plugin.Choice{
					{Value: "off", Label: "Aucun"}, {Value: "moderate", Label: "Modéré"}, {Value: "strict", Label: "Strict"},
				}},
				{Name: "greeting", Label: "Salutation", Type: plugin.FieldString, Default: "bonjour"},
				{Name: "words", Label: "Mots interdits", Type: plugin.FieldStrings, Default: []string{}, Combine: plugin.CombineUnion},
				{Name: "domains", Label: "Domaines", Help: "Domaines admis, avec jokers.", Type: plugin.FieldListRule, Default: plugin.ListRule{}},
			},
		},
		Tools: []plugin.Tool{{
			Name:        "test.settings",
			Description: "Answers the settings the plugin received.",
			Input:       map[string]any{"type": "object"},
			Handler: func(_ context.Context, call plugin.Call) (plugin.Result, error) {
				return plugin.JSON(map[string]any{
					"settings":   json.RawMessage(orEmpty(call.Settings)),
					"turn":       call.TurnID,
					"deployment": json.RawMessage(orEmpty(call.Deployment)),
				})
			},
		}},
	})
}

func orEmpty(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`null`)
	}

	return raw
}
