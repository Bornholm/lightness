package service

import (
	"fmt"
	"strings"
	"testing"
)

// The description of a tool names 30 objects at most, and counts the others.
func TestDescribeObjectsIsBounded(t *testing.T) {
	var objects []PluginRunObject
	for i := range 33 {
		objects = append(objects, PluginRunObject{Name: fmt.Sprintf("n%d", i), Values: []byte(`{"about":"` + strings.Repeat("é", 400) + `"}`)})
	}

	got := describeObjects("Searches.", "about", objects)
	if !strings.Contains(got, `- "n29": `) || strings.Contains(got, `"n30"`) || !strings.HasSuffix(got, "- and 3 more") {
		t.Errorf("description = %s", got)
	}
	if line := strings.Split(got, "\n")[3]; len([]rune(line)) > maxAgentText+10 || !strings.HasSuffix(line, "…") {
		t.Errorf("line = %s", line)
	}
	if got := describeObjects("Searches.", "about", nil); got != "Searches." {
		t.Errorf("without objects = %s", got)
	}
}
