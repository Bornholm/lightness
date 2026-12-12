package schema

import (
	"errors"
	"testing"
)

func TestValidate(t *testing.T) {
	object := []byte(`{"type":"object","properties":{"selected":{"type":"array","items":{"enum":["a","b"]},"minItems":1}},"required":["selected"],"additionalProperties":false}`)

	if err := Validate(object, []byte(`{"selected":["a"]}`)); err != nil {
		t.Errorf("a valid value was refused: %v", err)
	}

	for _, value := range []string{`{"selected":["c"]}`, `{"selected":[]}`, `{}`, `{"selected":["a"],"more":1}`, `not json`} {
		err := Validate(object, []byte(value))
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: expected ErrInvalid, got %v", value, err)
		}
	}

	// A schema never makes the server fetch a document.
	remote := []byte(`{"$ref":"https://example.com/schema.json"}`)
	if err := Validate(remote, []byte(`1`)); !errors.Is(err, ErrInvalid) {
		t.Errorf("an external reference: expected ErrInvalid, got %v", err)
	}

	if err := Check([]byte(`{"type":"nothing"}`)); !errors.Is(err, ErrInvalid) {
		t.Errorf("a wrong schema: expected ErrInvalid, got %v", err)
	}
}
