package knowledge

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/core/port"
	"github.com/pkg/errors"
)

func openEngine(t *testing.T) *Engine {
	t.Helper()

	engine, err := Open(context.Background(), Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })

	return engine
}

func TestEngine_SearchIsBoundToTheCollections(t *testing.T) {
	ctx := context.Background()
	engine := openEngine(t)

	first, err := engine.CreateCollection(ctx, "first")
	if err != nil {
		t.Fatal(err)
	}

	second, err := engine.CreateCollection(ctx, "second")
	if err != nil {
		t.Fatal(err)
	}

	doc := "# Guide\n\n## Installation\n\nLe serveur démarre avec la commande zanzibar.\n\n## Usage\n\nRien à voir.\n"
	if err := engine.Index(ctx, first, "kb://first/a", "guide.md", strings.NewReader(doc)); err != nil {
		t.Fatal(err)
	}

	hits, _, err := engine.Search(ctx, "zanzibar", []string{first}, 10, "")
	if err != nil {
		t.Fatal(err)
	}

	if len(hits) != 1 || hits[0].Source != "kb://first/a" || len(hits[0].Sections) == 0 {
		t.Fatalf("hits = %+v", hits)
	}

	best := hits[0].Sections[0]
	if best.Title != "Installation" || !strings.Contains(best.Excerpt, "zanzibar") {
		t.Fatalf("section = %+v", best)
	}

	// The only document holding the term is out of reach: nothing comes back.
	hits, _, err = engine.Search(ctx, "zanzibar", []string{second}, 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("hits outside the collection = %+v", hits)
	}

	if _, _, err := engine.Search(ctx, "zanzibar", nil, 10, ""); err == nil {
		t.Fatal("a search without collections must fail")
	}

	sections, err := engine.Sections(ctx, []string{best.ID, "unknown"})
	if err != nil {
		t.Fatal(err)
	}
	if len(sections) != 1 || sections[0].Source != "kb://first/a" || !strings.Contains(sections[0].Content, "zanzibar") {
		t.Fatalf("sections = %+v", sections)
	}

	if err := engine.Delete(ctx, "kb://first/a"); err != nil {
		t.Fatal(err)
	}

	hits, _, err = engine.Search(ctx, "zanzibar", []string{first}, 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("hits after deletion = %+v", hits)
	}

	if err := engine.Delete(ctx, "kb://first/unknown"); err != nil {
		t.Fatalf("deleting an unknown source: %v", err)
	}
}

func TestEngine_DeleteCollection(t *testing.T) {
	ctx := context.Background()
	engine := openEngine(t)

	collection, err := engine.CreateCollection(ctx, "gone")
	if err != nil {
		t.Fatal(err)
	}

	other, err := engine.CreateCollection(ctx, "kept")
	if err != nil {
		t.Fatal(err)
	}

	for i, name := range []string{"a.md", "b.md", "c.md"} {
		source := "kb://gone/" + name
		if err := engine.Index(ctx, collection, source, name, strings.NewReader("# T\n\nmot pélican "+name)); err != nil {
			t.Fatal(i, err)
		}
	}

	if err := engine.Index(ctx, other, "kb://kept/k", "k.md", strings.NewReader("# K\n\npélican aussi")); err != nil {
		t.Fatal(err)
	}

	if err := engine.DeleteCollection(ctx, collection); err != nil {
		t.Fatal(err)
	}

	if err := engine.DeleteCollection(ctx, collection); err != nil {
		t.Fatalf("deleting twice: %v", err)
	}

	// Nothing of the deleted collection is left, even searched from the
	// other one's side.
	hits, _, err := engine.Search(ctx, "pélican", []string{collection, other}, 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Source != "kb://kept/k" {
		t.Fatalf("hits = %+v", hits)
	}
}

func TestEngine_PlainText(t *testing.T) {
	ctx := context.Background()
	engine := openEngine(t)

	collection, err := engine.CreateCollection(ctx, "notes")
	if err != nil {
		t.Fatal(err)
	}

	text := "# pas un titre\nLa clé du coffre est sous le paillasson ocre.\n"
	if err := engine.Index(ctx, collection, "kb://notes/n", "Notes.TXT", strings.NewReader(text)); err != nil {
		t.Fatal(err)
	}

	hits, _, err := engine.Search(ctx, "paillasson", []string{collection}, 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || len(hits[0].Sections) == 0 {
		t.Fatalf("hits = %+v", hits)
	}

	// The file name is the title; a line of the text never is.
	if got := hits[0].Sections[0].Title; got != "Notes" {
		t.Fatalf("title = %q", got)
	}
}

func TestEngine_Unsupported(t *testing.T) {
	ctx := context.Background()
	engine := openEngine(t)

	collection, err := engine.CreateCollection(ctx, "c")
	if err != nil {
		t.Fatal(err)
	}

	err = engine.Index(ctx, collection, "kb://c/x", "photo.png", strings.NewReader("x"))
	if !errors.Is(err, port.ErrKnowledgeUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func TestEngine_PDF(t *testing.T) {
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("pdftotext is not installed")
	}

	ctx := context.Background()
	engine := openEngine(t)

	collection, err := engine.CreateCollection(ctx, "pdf")
	if err != nil {
		t.Fatal(err)
	}

	file, err := os.Open(filepath.Join("testdata", "two-pages.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	if err := engine.Index(ctx, collection, "kb://pdf/p", "two-pages.pdf", file); err != nil {
		t.Fatal(err)
	}

	hits, _, err := engine.Search(ctx, "quetzal", []string{collection}, 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || len(hits[0].Sections) == 0 || hits[0].Sections[0].Title != "Page 2" {
		t.Fatalf("hits = %+v", hits)
	}
}

func TestEngine_PDFWithoutText(t *testing.T) {
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("pdftotext is not installed")
	}

	ctx := context.Background()
	engine := openEngine(t)

	collection, err := engine.CreateCollection(ctx, "pdf")
	if err != nil {
		t.Fatal(err)
	}

	file, err := os.Open(filepath.Join("testdata", "blank.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	err = engine.Index(ctx, collection, "kb://pdf/b", "blank.pdf", file)
	if !errors.Is(err, port.ErrKnowledgeNoText) {
		t.Fatalf("err = %v", err)
	}
}
