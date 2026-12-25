package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bornholm/lightness/sdk/plugin"
)

func archiveOf(t *testing.T, parts map[string]string) []byte {
	t.Helper()

	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for name, content := range parts {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	return out.Bytes()
}

const (
	wordSpace = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:mc="mc" xmlns:wps="wps"`
	odtSpace  = `xmlns:office="o" xmlns:text="t" xmlns:table="ta" xmlns:style="s" xmlns:draw="d" xmlns:svg="v"`
)

func word(body string) map[string]string {
	return map[string]string{
		"word/document.xml": `<?xml version="1.0"?><w:document ` + wordSpace + `><w:body>` + body + `</w:body></w:document>`,
		"word/styles.xml": `<w:styles ` + wordSpace + `>
			<w:style w:styleId="Titre"><w:name w:val="Title"/></w:style>
			<w:style w:styleId="Titre1"><w:name w:val="heading 1"/><w:pPr><w:outlineLvl w:val="0"/></w:pPr></w:style>
			<w:style w:styleId="Maison"><w:name w:val="Maison"/><w:basedOn w:val="Titre1"/></w:style>
			<w:style w:styleId="Vieux2"><w:name w:val="Heading 2"/></w:style>
			<w:style w:styleId="MonSommaire"><w:name w:val="Mon sommaire"/><w:basedOn w:val="TM1"/></w:style>
			<w:style w:styleId="TM1"><w:name w:val="toc 1"/></w:style></w:styles>`,
	}
}

func odt(body string) map[string]string {
	return map[string]string{"content.xml": `<?xml version="1.0"?><office:document-content ` + odtSpace + `>
		<office:automatic-styles><style:style style:name="P1" style:parent-style-name="Title"/></office:automatic-styles>
		<office:body><office:text>` + body + `</office:text></office:body></office:document-content>`}
}

func TestOfficeReadsDocuments(t *testing.T) {
	notes := word(`<w:p><w:r><w:t>Texte.</w:t></w:r></w:p>`)
	notes["word/footnotes.xml"] = `<w:footnotes ` + wordSpace + `><w:footnote w:type="separator"><w:p><w:r><w:t>trait</w:t></w:r></w:p></w:footnote>` +
		`<w:footnote w:id="1"><w:p><w:r><w:t>Une note.</w:t></w:r></w:p></w:footnote></w:footnotes>`

	moved := map[string]string{
		"_rels/.rels": `<Relationships><Relationship Type="http://x/officeDocument" Target="/doc/principal.xml"/></Relationships>`,
	}
	elsewhere := word(`<w:p><w:pPr><w:pStyle w:val="Titre1"/></w:pPr><w:r><w:t>Ailleurs</w:t></w:r></w:p>`)
	moved["doc/principal.xml"], moved["doc/styles.xml"] = elsewhere["word/document.xml"], elsewhere["word/styles.xml"]

	wide := func(n int, text string) string {
		return `<w:tr>` + strings.Repeat(`<w:tc><w:p><w:r><w:t>`+text+`</w:t></w:r></w:p></w:tc>`, n) + `</w:tr>`
	}
	cell := func(properties, text string) string {
		return `<w:tc><w:tcPr>` + properties + `</w:tcPr><w:p><w:r><w:t>` + text + `</w:t></w:r></w:p></w:tc>`
	}

	long := strings.TrimSpace(strings.Repeat("mot ", 200))

	for name, c := range map[string]struct {
		file  string
		parts map[string]string
		want  string
	}{
		"word headings and lists": {"offre.docx", word(
			`<w:p><w:pPr><w:pStyle w:val="Titre"/></w:pPr><w:r><w:t>Mémoire</w:t></w:r></w:p>` +
				`<w:p><w:pPr><w:pStyle w:val="TM1"/></w:pPr><w:r><w:t>Sommaire 1</w:t></w:r></w:p>` +
				`<w:p><w:pPr><w:pStyle w:val="Maison"/><w:numPr><w:numId w:val="1"/></w:numPr></w:pPr><w:r><w:t>Besoin</w:t></w:r></w:p>` +
				`<w:p><w:r><w:t xml:space="preserve">Un </w:t></w:r><w:r><w:t>texte</w:t><w:tab/><w:t>coupé</w:t></w:r></w:p>` +
				`<w:p><w:pPr><w:numPr><w:ilvl w:val="0"/><w:numId w:val="1"/></w:numPr></w:pPr><w:r><w:t>un</w:t></w:r></w:p>` +
				`<w:p><w:pPr><w:numPr><w:ilvl w:val="1"/><w:numId w:val="1"/></w:numPr></w:pPr><w:r><w:t>deux</w:t></w:r></w:p>` +
				`<w:p><w:pPr><w:pStyle w:val="Vieux2"/></w:pPr><w:r><w:t>Vieux</w:t></w:r></w:p>` +
				`<w:p><w:r><w:t># fin</w:t></w:r></w:p>`),
			"# offre\n\n## Mémoire\n\n## Besoin\n\nUn texte coupé\n\n- un\n  - deux\n\n### Vieux\n\n\\# fin\n"},
		"word tables": {"t.docx", word(
			`<w:tbl><w:tr><w:tc><w:p><w:r><w:t>Profil</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>a|b</w:t></w:r></w:p></w:tc></w:tr>` +
				`<w:tr><w:tc><w:p><w:r><w:t>Chef</w:t></w:r></w:p><w:p><w:r><w:t>de projet</w:t></w:r></w:p></w:tc><w:tc><w:p/></w:tc></w:tr></w:tbl>`),
			"# t\n\n| Profil | a\\|b |\n| --- | --- |\n| Chef de projet |  |\n"},
		"a table for the layout": {"t.docx", word(
			`<w:tbl><w:tr><w:tc><w:p><w:r><w:t>` + long + `</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>droite</w:t></w:r></w:p></w:tc></w:tr></w:tbl>`),
			"# t\n\n" + long + "\n\ndroite\n"},
		"word changes and text boxes": {"t.docx", word(
			`<w:p><w:del><w:r><w:delText>retiré</w:delText></w:r></w:del><w:ins><w:r><w:t>ajouté</w:t></w:r></w:ins>` +
				`<w:r><mc:AlternateContent><mc:Choice><wps:txbx><w:p><w:r><w:t>encadré</w:t></w:r></w:p></wps:txbx></mc:Choice>` +
				`<mc:Fallback><w:p><w:r><w:t>encadré</w:t></w:r></w:p></mc:Fallback></mc:AlternateContent></w:r><w:r><w:t> ici</w:t></w:r></w:p>`),
			"# t\n\najouté ici\n\nencadré\n"},
		"word notes":            {"t.docm", notes, "# t\n\nTexte.\n\nUne note.\n"},
		"a word part elsewhere": {"t.docx", moved, "# t\n\n## Ailleurs\n"},
		"word merged cells": {"t.docx", word(`<w:tbl><w:tr>` + cell(`<w:gridSpan w:val="2"/>`, "large") + cell("", "c") + `</w:tr>` + wide(3, "x") + `</w:tbl>`),
			"# t\n\n| large |  | c |\n| --- | --- | --- |\n| x | x | x |\n"},
		"a table too wide": {"t.docx", word(`<w:tbl>` + wide(maxColumns+1, "") + wide(1, "x") + wide(maxColumns+1, "y") + `</w:tbl>`),
			"# t\n\nx" + strings.Repeat("\n\ny", maxColumns+1) + "\n"},
		"word contents of one's own": {"t.docx", word(`<w:p><w:pPr><w:pStyle w:val="MonSommaire"/></w:pPr><w:r><w:t>Besoin 3</w:t></w:r></w:p><w:p><w:r><w:t>x</w:t></w:r></w:p>`),
			"# t\n\nx\n"},
		"odt merged cells": {"t.odt", odt(`<table:table><table:table-row><table:table-cell><text:p>large</text:p></table:table-cell><table:covered-table-cell/>` +
			`<table:table-cell><text:p>c</text:p></table:table-cell></table:table-row></table:table>`),
			"# t\n\n| large |  | c |\n| --- | --- | --- |\n"},
		"odt": {"t.ODT", odt(
			`<text:tracked-changes><text:p>retiré</text:p></text:tracked-changes><text:p text:style-name="P1">Mémoire</text:p>` +
				`<text:table-of-content><text:p>Besoin 3</text:p></text:table-of-content>` +
				`<text:list><text:list-item><text:h text:outline-level="2">Besoin</text:h></text:list-item></text:list>` +
				`<text:p>Un<text:s text:c="3"/>texte<text:note><text:note-citation>1</text:note-citation><text:note-body><text:p>Une note.</text:p></text:note-body></text:note> annoté.</text:p>` +
				`<text:list><text:list-item><text:p>un</text:p><text:list><text:list-item><text:p>deux</text:p></text:list-item></text:list></text:list-item></text:list>` +
				`<table:table><table:table-row><table:table-cell><text:p>a</text:p></table:table-cell><table:table-cell><text:p>b</text:p></table:table-cell></table:table-row></table:table>`),
			"# t\n\n## Mémoire\n\n### Besoin\n\nUn texte annoté.\n\nUne note.\n\n- un\n  - deux\n\n| a | b |\n| --- | --- |\n"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := converter{}.markdown(t.Context(), "Dossier/"+c.file, archiveOf(t, c.parts))
			if err != nil || got != c.want {
				t.Errorf("%v\ngot  %q\nwant %q", err, got, c.want)
			}
		})
	}
}

func TestOfficeRefusesWhatItCannotRead(t *testing.T) {
	bomb := word(`<w:p><w:r><w:t>` + strings.Repeat("a", maxPartBytes+1) + `</w:t></w:r></w:p>`)
	locked := odt(`<text:p>x</text:p>`)
	locked["META-INF/manifest.xml"] = `<manifest><file-entry><encryption-data/></file-entry></manifest>`

	for name, c := range map[string]struct {
		file, want string
		data       []byte
	}{
		"not an archive":     {"a.docx", "document illisible", []byte("bonjour")},
		"a password in word": {"a.docx", "document protégé ou d'un ancien format", []byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1")},
		"a password in odt":  {"a.odt", "document protégé", archiveOf(t, locked)},
		"no document":        {"a.docx", "document illisible", archiveOf(t, map[string]string{"x": "y"})},
		"broken xml":         {"a.odt", "document illisible", archiveOf(t, map[string]string{"content.xml": "<a><b></a>"})},
		"too deep":           {"a.odt", "document illisible", archiveOf(t, odt(strings.Repeat("<text:span>", 5000)))},
		"too deep, left out": {"a.odt", "document illisible", archiveOf(t, odt("<text:tracked-changes>"+strings.Repeat("<text:span>", 5000)))},
		"empty":              {"a.docx", "document vide", archiveOf(t, word(`<w:p/>`))},
		"huge once unpacked": {"a.docx", "texte trop long", archiveOf(t, bomb)},
		"too much text":      {"a.docx", "texte trop long", archiveOf(t, word(strings.Repeat(`<w:p><w:r><w:t>`+strings.Repeat("a", 1000)+`</w:t></w:r></w:p>`, maxTextBytes/1000+1)))},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := converter{}.markdown(t.Context(), c.file, c.data)
			var fault unreadable
			if !errors.As(err, &fault) || string(fault) != c.want {
				t.Errorf("err = %v", err)
			}
		})
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (converter{}).markdown(ctx, "a.docx", archiveOf(t, word(`<w:p/>`))); !errors.Is(err, context.Canceled) {
		t.Errorf("stopped: %v", err)
	}
}

func FuzzOffice(f *testing.F) {
	f.Add(word(`<w:tbl><w:tr><w:tc><w:p><w:r><w:t>a</w:t></w:r></w:p></w:tc></w:tr></w:tbl>`)["word/document.xml"], true)
	f.Add(odt(`<text:list><text:p>a<text:note><text:p>b</text:p></text:note></text:p></text:list>`)["content.xml"], false)
	f.Fuzz(func(t *testing.T, content string, docx bool) {
		name, main := "a.odt", "content.xml"
		if docx {
			name, main = "a.docx", "word/document.xml"
		}
		_, err := office(t.Context(), name, archiveOf(t, map[string]string{main: content}))
		var fault unreadable
		if err != nil && !errors.As(err, &fault) {
			t.Error(err)
		}
	})
}

func TestFormatsAreNamed(t *testing.T) {
	e := newEnv(t)
	e.server.files["l1"] = map[string]string{
		"a.md": "Le toit.", "b.PPTX": "x", "c.pptx": "x", "d.doc": "x", "sans": "x", "~$offre.docx": "x", ".~lock.offre.odt#": "x",
	}
	c := object("c", all("l1"))
	e.sync(c)
	if got := e.server.reports["c"].Message; !strings.HasPrefix(got, "Formats non lus : .pptx (2), .doc (1), autres (1).") {
		t.Errorf("report: %q", got)
	}

	images := object("i", rule{Location: "l1", Include: []string{"*.doc"}})
	e.sync(images)
	if got := e.server.reports["i"].Message; got != "Formats non lus : .doc (1)." {
		t.Errorf("nothing it reads: %q", got)
	}

	table, err := preview(t.Context(), e.server, []plugin.Object{c}, nil, converter{})
	if err != nil || !strings.Contains(table.Message, "4 non lus. Formats non lus : .pptx (2), .doc (1), autres (1).") {
		t.Errorf("preview: %q, %v", table.Message, err)
	}
}
