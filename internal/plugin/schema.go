package plugin

import (
	"bytes"
	"encoding/json"

	"github.com/pkg/errors"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// compileSchema compiles a JSON Schema a plugin declared. The compiler loads
// nothing from outside: a $ref to a file or a URL fails, so a plugin cannot
// make the server read a local file or reach the network through its schema.
func compileSchema(name string, doc []byte) (*jsonschema.Schema, map[string]any, error) {
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(doc))
	if err != nil {
		return nil, nil, errors.Wrap(err, "decode schema")
	}

	if _, ok := value.(map[string]any); !ok {
		return nil, nil, errors.New("schema is not a JSON object")
	}

	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.UseLoader(jsonschema.SchemeURLLoader{})

	url := "mem:///" + name + ".json"
	if err := c.AddResource(url, value); err != nil {
		return nil, nil, errors.Wrap(err, "add schema")
	}

	schema, err := c.Compile(url)
	if err != nil {
		return nil, nil, errors.Wrap(err, "compile schema")
	}

	// The map handed to callers is a decoding of its own, with plain
	// float64 numbers, so that it encodes back as the plugin wrote it.
	var plain map[string]any
	if err := json.Unmarshal(doc, &plain); err != nil {
		return nil, nil, errors.Wrap(err, "decode schema")
	}

	return schema, plain, nil
}

// validateJSON checks that data is one JSON document matching schema.
func validateJSON(schema *jsonschema.Schema, data []byte) error {
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return errors.New("not a single JSON document")
	}

	if err := schema.Validate(value); err != nil {
		return errors.New(err.Error())
	}

	return nil
}
