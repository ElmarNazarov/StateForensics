package sources

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// SF-FR-03: a CSV file in a declared legacy encoding is decoded to UTF-8 before parsing;
// the same bytes without the declaration stay quarantined as invalid UTF-8.
func TestCSVDeclaredEncodingDecodesToUTF8(t *testing.T) {
	dir := t.TempDir()
	// "id,name\n1,Заказ\n2,Müller\n" in windows-1251 (Cyrillic) and latin1 (umlaut).
	cp1251 := append([]byte("id,name\n1,"), 0xC7, 0xE0, 0xEA, 0xE0, 0xE7, '\n')
	latin1 := append([]byte("id,name\n2,M"), 0xFC, 'l', 'l', 'e', 'r', '\n')
	for _, f := range []struct {
		name string
		b    []byte
	}{{"cp1251.csv", cp1251}, {"latin1.csv", latin1}} {
		if err := os.WriteFile(filepath.Join(dir, f.name), f.b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	open := func(loc, enc string) ([]RawRecord, []Reject, Page) {
		t.Helper()
		c, err := Open(domain.SourceSpec{SourceID: "legacy", Adapter: "csv-v1", Location: loc, Format: domain.FormatSpec{Encoding: enc}}, Env{ImportRoot: dir, Now: fixedNow})
		if err != nil {
			t.Fatal(err)
		}
		recs, rej, _, last := readAll(t, c, 10)
		return recs, rej, last
	}
	recs, rej, last := open("cp1251.csv", "windows-1251")
	if len(rej) != 0 || len(recs) != 1 || *recs[0].Fields["name"] != "Заказ" {
		t.Fatalf("windows-1251 decode: recs=%d rejects=%+v", len(recs), rej)
	}
	if last.Boundary["encoding"] != "windows-1251" {
		t.Fatalf("decoded encoding not kept in the boundary: %v", last.Boundary)
	}
	recs, rej, _ = open("latin1.csv", "latin1")
	if len(rej) != 0 || len(recs) != 1 || *recs[0].Fields["name"] != "Müller" {
		t.Fatalf("latin1 decode: recs=%d rejects=%+v", len(recs), rej)
	}
	recs, rej, _ = open("cp1251.csv", "")
	if len(recs) != 0 || len(rej) != 1 || rej[0].Reason != "invalid_utf8" {
		t.Fatalf("undeclared legacy bytes must stay quarantined: recs=%d rejects=%+v", len(recs), rej)
	}
	if _, err := Open(domain.SourceSpec{SourceID: "legacy", Adapter: "csv-v1", Location: "cp1251.csv", Format: domain.FormatSpec{Encoding: "ebcdic"}}, Env{ImportRoot: dir, Now: fixedNow}); err == nil {
		t.Fatal("unsupported encoding accepted")
	}
}

// SF-FR-03/T-03: the row limit applies to every file format, not only CSV.
func TestRowLimitAppliesToJSONAndXLSX(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "e.jsonl", strings.Repeat(`{"id":"1"}`+"\n", 4))
	writeFile(t, dir, "a.json", `[{"id":"1"},{"id":"2"},{"id":"3"},{"id":"4"}]`)
	f := excelize.NewFile()
	_ = f.SetSheetRow("Sheet1", "A1", &[]any{"id"})
	for i := 2; i <= 5; i++ {
		cell, _ := excelize.CoordinatesToCellName(1, i)
		_ = f.SetCellValue("Sheet1", cell, i)
	}
	if err := f.SaveAs(filepath.Join(dir, "w.xlsx")); err != nil {
		t.Fatal(err)
	}
	for _, s := range []domain.SourceSpec{
		{SourceID: "e", Adapter: "jsonl-v1", Location: "e.jsonl"},
		{SourceID: "a", Adapter: "json-v1", Location: "a.json"},
		{SourceID: "w", Adapter: "xlsx-v1", Location: "w.xlsx"},
	} {
		s.Limits.MaxRows = 3
		if _, err := Open(s, Env{ImportRoot: dir, Now: fixedNow}); err == nil || !strings.Contains(err.Error(), "row limit 3 exceeded") {
			t.Errorf("%s: row limit not enforced: %v", s.Adapter, err)
		}
		s.Limits.MaxRows = 4
		if _, err := Open(s, Env{ImportRoot: dir, Now: fixedNow}); err != nil {
			t.Errorf("%s: rows within the limit refused: %v", s.Adapter, err)
		}
	}
}

// SF-FR-04: an XLSX workbook reads every approved sheet and routes each to its entity type.
func TestXLSXSheetsRouteEntityTypes(t *testing.T) {
	dir := t.TempDir()
	f := excelize.NewFile()
	_ = f.SetSheetRow("Sheet1", "A1", &[]any{"id"})
	_ = f.SetSheetRow("Sheet1", "A2", &[]any{"O-1"})
	_, _ = f.NewSheet("Lines")
	_ = f.SetSheetRow("Lines", "A1", &[]any{"id", "qty"})
	_ = f.SetSheetRow("Lines", "A2", &[]any{"L-1", "2"})
	if err := f.SaveAs(filepath.Join(dir, "w.xlsx")); err != nil {
		t.Fatal(err)
	}
	spec := domain.SourceSpec{SourceID: "w", Adapter: "xlsx-v1", Location: "w.xlsx", Keys: map[string][]string{"order": {"id"}, "order_line": {"id"}},
		Scope: domain.SourceScope{Tables: []string{"Sheet1", "Lines"}, EntityTypeMap: map[string]string{"Sheet1": "order", "Lines": "order_line"}}}
	c, err := Open(spec, Env{ImportRoot: dir, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	recs, rej, _, _ := readAll(t, c, 10)
	if len(rej) != 0 || len(recs) != 2 || recs[0].EntityType != "order" || recs[1].EntityType != "order_line" {
		t.Fatalf("sheet routing: %d recs %+v rejects %+v", len(recs), recs, rej)
	}
}
