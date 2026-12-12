// Package schema validates JSON values against JSON Schemas that come from
// outside the kernel: the manifest of an extension, the arguments of a
// model. A schema never makes the server fetch anything.
package schema

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/pkg/errors"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// ErrInvalid is returned when a value does not match its schema, or when
// the schema itself is not one.
var ErrInvalid = errors.New("schema: invalid")

const resource = "mem:///schema.json"

// refuse is the loader of every schema: a reference to another document is
// an error, not a request.
type refuse struct{}

func (refuse) Load(url string) (any, error) {
	return nil, errors.Errorf("schema: external reference %q", url)
}

func compile(raw []byte) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.Wrap(ErrInvalid, "the schema is not JSON")
	}

	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(refuse{})

	if err := compiler.AddResource(resource, doc); err != nil {
		return nil, errors.Wrap(ErrInvalid, err.Error())
	}

	compiled, err := compiler.Compile(resource)
	if err != nil {
		return nil, errors.Wrap(ErrInvalid, firstLine(err))
	}

	return compiled, nil
}

// Check tells whether raw is a usable schema.
func Check(raw []byte) error {
	_, err := compile(raw)

	return err
}

// Validate checks a JSON value against a schema. The error says what is
// wrong in a form that can be shown to a model or a user.
func Validate(rawSchema, value []byte) error {
	compiled, err := compile(rawSchema)
	if err != nil {
		return err
	}

	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(value))
	if err != nil {
		return errors.Wrap(ErrInvalid, "the value is not JSON")
	}

	if err := compiled.Validate(instance); err != nil {
		return errors.Wrap(ErrInvalid, describe(err))
	}

	return nil
}

// ValidateMap is Validate for a schema held as a decoded value.
func ValidateMap(schema map[string]any, value []byte) error {
	raw, err := json.Marshal(schema)
	if err != nil {
		return errors.Wrap(ErrInvalid, err.Error())
	}

	return Validate(raw, value)
}

func describe(err error) string {
	var failure *jsonschema.ValidationError
	if !errors.As(err, &failure) {
		return firstLine(err)
	}

	leaf := failure
	for len(leaf.Causes) > 0 {
		leaf = leaf.Causes[0]
	}

	where := "/" + strings.Join(leaf.InstanceLocation, "/")

	lines := strings.Split(leaf.Error(), "\n")
	what := strings.TrimSpace(lines[len(lines)-1])
	what = strings.TrimPrefix(what, "- ")

	if i := strings.Index(what, ": "); i >= 0 && strings.HasPrefix(what, "at ") {
		what = what[i+2:]
	}

	return where + ": " + what
}

func firstLine(err error) string {
	line, _, _ := strings.Cut(err.Error(), "\n")

	return line
}
