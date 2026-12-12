package main

import (
	"bytes"
	"os"
	"testing"
)

const sample = "# Rapport d'activité\n\n" +
	"Les élèves ont étudié la **fonction affine** et l'*équation* du second degré. Ça a été très efficace, à l'évidence : « œuvre », naïve, Noël.\n\n" +
	"## Points clés\n\n" +
	"- premier point avec du `code`\n" +
	"- second point\n" +
	"  1. sous-point numéroté\n" +
	"  2. autre sous-point\n\n" +
	"| Élève | Note | Commentaire |\n|---|---|---|\n| Zoé | 15 | Très bien, travail régulier et soigné tout au long du trimestre. |\n| Loïc | 12 | Peut mieux faire. |\n\n" +
	"```go\nfunc main() {\n\tfmt.Println(\"été\")\n}\n```\n\n" +
	"> Une citation en retrait.\n\n---\n\nFin ~~barré~~ et [un lien](https://example.org).\n"

func TestRender(t *testing.T) {
	pdf, pages, err := Render(sample, "Bilan du trimestre", "A4")
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		t.Fatalf("not a PDF: %q", pdf[:min(16, len(pdf))])
	}
	if pages != 1 {
		t.Errorf("pages = %d, want 1", pages)
	}
	if len(pdf) < 5000 {
		t.Errorf("PDF of %d bytes, expected embedded fonts and content", len(pdf))
	}

	if out := os.Getenv("RENDER_PDF_OUT"); out != "" {
		if err := os.WriteFile(out, pdf, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRenderPageSizes(t *testing.T) {
	for _, size := range PageSizes {
		if _, _, err := Render("Bonjour", "", size); err != nil {
			t.Errorf("%s: %v", size, err)
		}
	}
}

func TestRenderLong(t *testing.T) {
	var b bytes.Buffer
	for range 400 {
		b.WriteString("Un paragraphe assez long pour remplir plusieurs pages, répété.\n\n")
	}

	_, pages, err := Render(b.String(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if pages < 2 {
		t.Errorf("pages = %d, want several", pages)
	}
}

func TestFileName(t *testing.T) {
	cases := map[string]string{
		"":                       "document.pdf",
		"Bilan du trimestre":     "Bilan-du-trimestre.pdf",
		"../../etc/passwd":       "etc-passwd.pdf",
		"Élève : résultats 2026": "Élève-résultats-2026.pdf",
	}
	for title, want := range cases {
		if got := fileName(title); got != want {
			t.Errorf("fileName(%q) = %q, want %q", title, got, want)
		}
	}
}
