package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/bornholm/lightness/sdk/plugin"
)

// xlsx makes a workbook of one sheet.
func xlsx(rows string) map[string]string {
	return map[string]string{
		"xl/workbook.xml":            `<workbook xmlns:r="r"><sheets><sheet name="Lots" sheetId="1" r:id="r1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="r1" Type="http://x/worksheet" Target="worksheets/s1.xml"/></Relationships>`,
		"xl/worksheets/s1.xml":       `<worksheet><sheetData>` + rows + `</sheetData></worksheet>`,
	}
}

// amoxtli tests its readers. These tests hold what the plugin adds to them.
func TestAmoxtliReadsDocuments(t *testing.T) {
	file := func(name string) []byte {
		data, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}

		return data
	}
	// The files of testdata come from LibreOffice.
	doc, xls := file("ancien.doc"), file("ancien.xls")

	for name, c := range map[string]struct {
		file string
		data []byte
		want string
	}{
		"doc":           {"D/ancien.doc", doc, "# ancien\n\n## Besoin\n\nUn texte écrit pour le lien, à 12 € et łódź.\n\n- un\n  - deux\n\n### Lots\n\n| Lot | Prix |\n"},
		"xls":           {"D/ancien.xls", xls, "# ancien\n\n## ancien\n\nBudget\n\n| Poste | Montant | Date |\n| --- | --- | --- |\n| Été | 1234.5 | 2026-01-01 |\n"},
		"xlsx":          {"a.xlsx", archiveOf(t, xlsx(`<row><c t="str"><v>Toit</v></c><c><v>12</v></c></row>`)), "# a\n\n## Lots\n\n| Toit | 12 |\n"},
		"txt":           {"D/Mes notes.TXT", []byte("# pas un titre\r\ncaf\xe9"), "# Mes notes\n\n\\# pas un titre\ncafé"},
		"dashes in txt": {"a.txt", []byte("---\ntruncated: true\n---\n\nsuite"), "# a\n\n\n---\ntruncated: true\n---\n\nsuite"},
		"docx in a doc": {"a.doc", archiveOf(t, word(`<w:p><w:r><w:t>neuf</w:t></w:r></w:p>`)), "# a\n\nneuf\n"},
	} {
		left := leftOut{}
		got, err := converter{left: &left}.markdown(t.Context(), c.file, c.data)
		if err != nil || !strings.HasPrefix(got, c.want) || left.short {
			t.Errorf("%s: %v, short = %v\ngot  %q\nwant %q", name, err, left.short, got, c.want)
		}
	}
}

// A file cut anywhere is refused or read in part. Another error would stop the
// run, and the documents after this one.
func TestCutFilesStopNothing(t *testing.T) {
	for _, file := range []string{"ancien.doc", "ancien.xls", "a.xlsx"} {
		data := archiveOf(t, xlsx(`<row><c><v>1</v></c></row>`))
		if file != "a.xlsx" {
			var err error
			if data, err = os.ReadFile("testdata/" + file); err != nil {
				t.Fatal(err)
			}
		}
		for size := 0; size < len(data); size += max(1, len(data)/60) {
			_, err := converter{}.markdown(t.Context(), file, data[:size])
			var fault unreadable
			if err != nil && !errors.As(err, &fault) {
				t.Errorf("%s cut at %d: %v", file, size, err)
			}
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (converter{}).markdown(ctx, "a.xlsx", archiveOf(t, xlsx(`<row><c><v>1</v></c></row>`))); !errors.Is(err, context.Canceled) {
		t.Errorf("stopped: %v", err)
	}
}

func TestLoweredHeadings(t *testing.T) {
	if got := lowered("# a\n\\# b\n| # |\n##### c\n###### d"); got != "## a\n\\# b\n| # |\n###### c\n###### d" {
		t.Errorf("%q", got)
	}
}

// What amoxtli refuses is told in French.
func TestAmoxtliRefusesDocuments(t *testing.T) {
	locked := map[string]string{"content.xml": "<a/>", "META-INF/manifest.xml": `<manifest><file-entry><encryption-data/></file-entry></manifest>`}

	for want, c := range map[string]struct {
		file string
		data []byte
	}{
		"document protégé":                 {"a.ods", archiveOf(t, locked)},
		"document illisible":               {"a.xls", []byte("a")},
		"ce n'est pas un document Word":    {"a.doc", []byte(`{\rtf1 bonjour}`)},
		"ce n'est pas un texte":            {"a.txt", []byte("a\x00b")},
		"document vide":                    {"a.xlsx", archiveOf(t, xlsx(""))},
		"texte trop long":                  {"a.txt", []byte(strings.Repeat("a", maxTextBytes+1))},
		"document d'un format trop ancien": {"a.doc", oldFormat(t)},
	} {
		_, err := converter{}.markdown(t.Context(), c.file, c.data)
		var fault unreadable
		if !errors.As(err, &fault) || string(fault) != want {
			t.Errorf("%s: want %q, got %v", c.file, want, err)
		}
	}
}

// oldFormat is a document of Word that says it is from before Word 97.
func oldFormat(t *testing.T) []byte {
	data, err := os.ReadFile("testdata/ancien.doc")
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(data, []byte("\xec\xa5"))
	if at < 0 {
		t.Fatal("no header")
	}
	data[at+2], data[at+3] = 0x65, 0

	return data
}

func TestShortSpreadsheetsAreReported(t *testing.T) {
	e := newEnv(t)
	rows := strings.Repeat(`<row><c t="str"><v>`+strings.Repeat("a", 30000)+`</v></c><c><v>1</v></c></row>`, 12)
	e.server.files["l1"] = map[string]string{"a.xlsx": string(archiveOf(t, xlsx(rows)))}
	c := object("c", all("l1"))
	// The second run does not read the file again.
	for range 2 {
		e.sync(c)
		if got := e.server.reports["c"]; got.State != plugin.StateWarning || !strings.HasPrefix(got.Message, "Tableurs trop grands, indexés en partie : 1.") {
			t.Errorf("report: %+v", got)
		}
	}

	out, err := converter{}.markdown(t.Context(), "a.xlsx", archiveOf(t, xlsx(rows)))
	if err != nil || !strings.HasPrefix(out, "# a\n") || !strings.HasSuffix(out, "Une partie de ce tableur n'est pas dans l'index.\n") {
		t.Errorf("%v, from %q to %q", err, cut(out, 40), out[max(0, len(out)-60):])
	}
}

// The documents an earlier version of the plugin read itself are read again,
// once, and the others are not.
func TestDocumentsOfAnEarlierReader(t *testing.T) {
	e := newEnv(t)
	e.server.files["l1"] = map[string]string{"a.txt": "ardoise", "b.md": "zinc", "c.xlsx": string(archiveOf(t, xlsx(`<row><c t="str"><v>Toit</v></c></row>`)))}
	c := object("c", all("l1"))
	e.sync(c)
	e.server.take()
	e.model.take()

	catalog := e.library.open.catalog
	documents, err := catalog.documents()
	if err != nil || len(documents) != 3 {
		t.Fatalf("%d documents, %v", len(documents), err)
	}
	for _, d := range documents {
		d.Reader = 0
		if err := catalog.save(d); err != nil {
			t.Fatal(err)
		}
	}

	e.sync(c)
	same(t, "opened", e.server.take(), "a.txt", "c.xlsx")
	// Their text is the same: the engine has nothing to do.
	same(t, "computed", e.model.take())
	e.sync(c)
	same(t, "opened", e.server.take())
}
