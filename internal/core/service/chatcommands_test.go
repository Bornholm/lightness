package service

import "testing"

func TestParseCommand(t *testing.T) {
	spec, err := ParseCommand([]byte("---\ndescription: Relit\nargument-hint: <fichier>\n---\n\nRelis $ARGUMENTS.\n"))
	if err != nil || spec.Description != "Relit" || spec.ArgumentHint != "<fichier>" || spec.Content != "Relis $ARGUMENTS." {
		t.Errorf("with a front matter: %+v %v", spec, err)
	}

	spec, err = ParseCommand([]byte("# Un plan\n\nFais un plan.\r\n"))
	if err != nil || spec.Description != "Un plan" || spec.Content != "# Un plan\n\nFais un plan." {
		t.Errorf("without a front matter: %+v %v", spec, err)
	}

	for name, data := range map[string]string{
		"unknown field": "---\nnom: x\n---\ntexte",
		"unclosed":      "---\ndescription: x\ntexte",
		"empty":         "---\ndescription: x\n---\n\n",
		"not UTF-8":     "\xff\xfe",
	} {
		if _, err := ParseCommand([]byte(data)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	if got := ExpandCommand("Relis $ARGUMENTS, puis $ARGUMENTS.", " a.md "); got != "Relis a.md, puis a.md." {
		t.Errorf("in place: %q", got)
	}

	if got := ExpandCommand("Relis.", ""); got != "Relis." {
		t.Errorf("without arguments: %q", got)
	}
}
