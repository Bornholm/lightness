package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestShare(t *testing.T) {
	for documents := range maxResults + 1 {
		excerpts, size := share(documents)
		if excerpts < 1 || excerpts > maxExcerpts || size > maxExcerptBytes || documents*excerpts*size > maxSearchBytes {
			t.Errorf("%d documents: %d excerpts of %d bytes", documents, excerpts, size)
		}
	}
	if excerpts, size := share(1); excerpts != 3 || size != maxExcerptBytes {
		t.Errorf("one document: %d of %d", excerpts, size)
	}
}

func TestPassage(t *testing.T) {
	filler := strings.Repeat("Un texte sans rapport, été comme hiver.\n", 60)
	text := "## Marché\n\n" + filler + "La réponse à l'appel d'offres de Dijon part en 2026.\n" + filler

	got := passage(text, "appel d'offres Dijon 2026", 500)
	if !strings.Contains(got, "Dijon part en 2026") || !strings.HasPrefix(got, "… ") || len(got) > 500 || !utf8.ValidString(got) {
		t.Errorf("the passage misses the words: %d bytes, %q", len(got), got)
	}

	// No word, or none better placed: the start, with its heading.
	for _, query := range []string{"", "à", "introuvable", "marché"} {
		if got := passage(text, query, 500); !strings.HasPrefix(got, "## Marché") || len(got) > 500 || !utf8.ValidString(got) {
			t.Errorf("%q: %q", query, got)
		}
	}

	if got := passage("court", "autre", 500); got != "court" {
		t.Errorf("a short text became %q", got)
	}

	// A limit too small for anything gives nothing, and does not fail.
	if got := passage("un texte "+strings.Repeat("a", 50)+" zinc", "zinc", 2); len(got) > 4 {
		t.Errorf("a tiny limit gave %q", got)
	}
	if words := queryWords(strings.Repeat("mot1 mot2 ", 50) + "a de " + "abc"); len(words) != 3 {
		t.Errorf("words = %v", words)
	}

	// No space to stop at, and letters that change size with their case.
	for _, long := range []string{strings.Repeat("é", 2000), strings.Repeat("İ", 2000)} {
		if got := passage(long+"zinc", "zinc", 301); len(got) > 301 || !utf8.ValidString(got) {
			t.Errorf("%d bytes, valid %v", len(got), utf8.ValidString(got))
		}
	}
}

// A search for many long documents stays small: the model reads it again at
// every step.
func TestSearchStaysSmall(t *testing.T) {
	e := newEnv(t)
	files := map[string]string{}
	for i := range maxResults {
		files[fmt.Sprintf("marche-%02d.md", i)] = fmt.Sprintf("# Lot %d\n\n%s\n\nardoise\n", i, strings.Repeat("texte courant ", 300))
	}
	e.server.files["l1"] = files
	c := object("c", all("l1"))
	e.sync(c)

	encoded, err := json.Marshal(e.search("ardoise", c))
	if err != nil {
		t.Fatal(err)
	}
	raw := string(encoded)
	if count := strings.Count(raw, `"path"`); count != maxResults || len(raw) > 15<<10 {
		t.Errorf("%d documents in %d bytes", count, len(raw))
	}
	if strings.Count(raw, "ardoise") < maxResults {
		t.Errorf("excerpts miss the word asked for")
	}
}
