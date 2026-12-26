package http

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// rootBlock is a block that declares tokens.
var rootBlock = regexp.MustCompile(`(?s):root(\[[^]]*\])?\s*\{[^}]*\}`)

// ownValues are the values a rule may not write itself: the tokens of the
// design system hold them.
var ownValues = map[string]*regexp.Regexp{
	"a color":  regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|\b(?:rgba?|hsla?|light-dark)\(`),
	"a radius": regexp.MustCompile(`border-(?:[a-z]+-)*radius:\s*[^;}]*\d+(?:px|r?em|%)`),
	"a shadow": regexp.MustCompile(`box-shadow:\s*[^;}]*\d+px`),
}

// designedSheets are the sheets that follow the design system, the shipped
// extensions included.
func designedSheets(t *testing.T) []string {
	t.Helper()

	extensions, err := filepath.Glob("../../extensions/*/*.css")
	if err != nil || len(extensions) == 0 {
		t.Fatalf("no sheet of an extension: %v", err)
	}

	examples, err := filepath.Glob("../../extensions/examples/*/*.css")
	if err != nil || len(examples) == 0 {
		t.Fatalf("no sheet of an example: %v", err)
	}

	sheets := append([]string{"assets/app.css", "../../web/src/styles/workspace.css"}, extensions...)

	return append(sheets, examples...)
}

// TestDesignTokens checks that every color, radius and shadow comes from a
// token: one written in a rule is how the interface lost its unity.
func TestDesignTokens(t *testing.T) {
	comment := regexp.MustCompile(`(?s)/\*.*?\*/`)

	for _, name := range designedSheets(t) {
		sheet, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}

		rules := rootBlock.ReplaceAllString(comment.ReplaceAllString(string(sheet), ""), "")

		for what, pattern := range ownValues {
			for _, found := range pattern.FindAllStringIndex(rules, -1) {
				start := strings.LastIndexAny(rules[:found[0]], "\n") + 1
				t.Errorf("%s: %s outside of the tokens: %s", name, what, rules[start:found[1]])
			}
		}
	}
}

// TestSheetFiles checks that the files a sheet names are in the binary: a
// font or an icon that is missing shows only as a page that looks odd.
func TestSheetFiles(t *testing.T) {
	sheet, err := fs.ReadFile(assetsFS, "assets/app.css")
	if err != nil {
		t.Fatal(err)
	}

	files := regexp.MustCompile(`url\("([^"]+)"\)`).FindAllStringSubmatch(string(sheet), -1)
	if len(files) == 0 {
		t.Fatal("the sheet names no file")
	}

	for _, file := range files {
		if _, err := fs.Stat(assetsFS, "assets/"+file[1]); err != nil {
			t.Errorf("app.css: %v", err)
		}
	}
}
